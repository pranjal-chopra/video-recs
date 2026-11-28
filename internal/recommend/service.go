package recommend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"video-recs/internal/model"
	"video-recs/internal/youtube"
)

const (
	cacheTTL    = 6 * time.Hour  // Redis keyword cache
	dbFreshness = 24 * time.Hour // Postgres rows younger than this count as fresh
)

var ErrNoData = errors.New("no data available for the requested keywords")

// Store is the Postgres surface the service needs.
type Store interface {
	KeywordVideos(ctx context.Context, keyword string, maxAge time.Duration) ([]model.Video, error)
	SaveKeywordVideos(ctx context.Context, keyword string, videos []model.Video) error
	InsertHistory(ctx context.Context, userID string, keywords, videoIDs []string) error
}

type Service struct {
	store       Store
	rdb         *redis.Client
	yt          youtube.Provider
	quotaBudget int
	pacific     *time.Location
	log         *slog.Logger
	group       singleflight.Group
}

func NewService(store Store, rdb *redis.Client, yt youtube.Provider, dailyQuota int, log *slog.Logger) (*Service, error) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return nil, err
	}
	return &Service{
		store:       store,
		rdb:         rdb,
		yt:          yt,
		quotaBudget: dailyQuota * 90 / 100,
		pacific:     loc,
		log:         log,
	}, nil
}

type Result struct {
	Keywords []string
	Videos   []model.Video
	// Cached is true when no YouTube call was made for this request.
	Cached bool
}

func (s *Service) Recommend(ctx context.Context, userID string, keywords []string) (*Result, error) {
	type outcome struct {
		videos  []model.Video
		fetched bool
		err     error
	}
	results := make([]outcome, len(keywords))
	var wg sync.WaitGroup
	for i, kw := range keywords {
		wg.Add(1)
		go func(i int, kw string) {
			defer wg.Done()
			v, fetched, err := s.keywordVideos(ctx, kw)
			results[i] = outcome{v, fetched, err}
		}(i, kw)
	}
	wg.Wait()

	lists := make(map[string][]model.Video, len(keywords))
	cached := true
	for i, kw := range keywords {
		r := results[i]
		if r.err != nil {
			s.log.Warn("keyword unavailable", "keyword", kw, "err", r.err)
			continue
		}
		lists[kw] = r.videos
		if r.fetched {
			cached = false
		}
	}

	videos := Select(lists, Total)
	if len(videos) == 0 {
		return nil, ErrNoData
	}

	ids := make([]string, len(videos))
	for i, v := range videos {
		ids[i] = v.VideoID
	}
	if err := s.store.InsertHistory(ctx, userID, keywords, ids); err != nil {
		s.log.Warn("save history failed", "err", err)
	}
	return &Result{Keywords: keywords, Videos: videos, Cached: cached}, nil
}

// keywordVideos returns the ranked candidates for one keyword and whether a
// YouTube call was needed.
func (s *Service) keywordVideos(ctx context.Context, kw string) ([]model.Video, bool, error) {
	if v, ok := s.cacheGet(ctx, kw); ok {
		return v, false, nil
	}
	type loaded struct {
		videos  []model.Video
		fetched bool
	}
	// singleflight: concurrent misses for one keyword share a single upstream call.
	val, err, _ := s.group.Do(kw, func() (any, error) {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		v, fetched, err := s.load(c, kw)
		if err != nil {
			return nil, err
		}
		return loaded{v, fetched}, nil
	})
	if err != nil {
		return nil, false, err
	}
	l := val.(loaded)
	return l.videos, l.fetched, nil
}

func (s *Service) load(ctx context.Context, kw string) ([]model.Video, bool, error) {
	fresh, err := s.store.KeywordVideos(ctx, kw, dbFreshness)
	if err != nil {
		s.log.Warn("postgres read failed", "keyword", kw, "err", err)
	} else if len(fresh) > 0 {
		s.cacheSet(ctx, kw, fresh)
		return fresh, false, nil
	}

	if s.reserve(ctx, s.yt.Cost()) {
		videos, err := s.yt.Search(ctx, kw)
		switch {
		case err != nil:
			s.log.Warn("youtube search failed", "keyword", kw, "err", err)
		case len(videos) > 0:
			if err := s.store.SaveKeywordVideos(ctx, kw, videos); err != nil {
				s.log.Warn("postgres save failed", "keyword", kw, "err", err)
			}
			s.cacheSet(ctx, kw, videos)
			return videos, true, nil
		}
	}

	// Fallback: stored results of any age.
	stale, err := s.store.KeywordVideos(ctx, kw, 0)
	if err != nil {
		return nil, false, err
	}
	if len(stale) == 0 {
		return nil, false, ErrNoData
	}
	return stale, false, nil
}

// ---- Redis cache ----

func cacheKey(kw string) string { return "yt:kw:" + kw }

func (s *Service) cacheGet(ctx context.Context, kw string) ([]model.Video, bool) {
	b, err := s.rdb.Get(ctx, cacheKey(kw)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			s.log.Warn("redis get failed", "err", err)
		}
		return nil, false
	}
	var v []model.Video
	if err := json.Unmarshal(b, &v); err != nil || len(v) == 0 {
		return nil, false
	}
	return v, true
}

func (s *Service) cacheSet(ctx context.Context, kw string, videos []model.Video) {
	b, err := json.Marshal(videos)
	if err != nil {
		return
	}
	if err := s.rdb.Set(ctx, cacheKey(kw), b, cacheTTL).Err(); err != nil {
		s.log.Warn("redis set failed", "err", err)
	}
}

// ---- Quota guard ----

// reserveScript adds cost to the day counter only if the total stays in budget.
var reserveScript = redis.NewScript(`
local used = tonumber(redis.call('GET', KEYS[1]) or '0')
if used + tonumber(ARGV[1]) > tonumber(ARGV[2]) then
  return 0
end
redis.call('INCRBY', KEYS[1], ARGV[1])
redis.call('EXPIRE', KEYS[1], 172800)
return 1
`)

// reserve returns true if the YouTube call may go ahead. It fails closed:
// if Redis is unavailable the call is refused and stored data is used.
func (s *Service) reserve(ctx context.Context, cost int) bool {
	if cost == 0 {
		return true
	}
	// YouTube resets quota at midnight Pacific time.
	key := "yt:quota:" + time.Now().In(s.pacific).Format("2006-01-02")
	ok, err := reserveScript.Run(ctx, s.rdb, []string{key}, cost, s.quotaBudget).Int()
	if err != nil {
		s.log.Warn("quota reserve failed", "err", err)
		return false
	}
	if ok != 1 {
		s.log.Warn("youtube quota budget reached")
	}
	return ok == 1
}
