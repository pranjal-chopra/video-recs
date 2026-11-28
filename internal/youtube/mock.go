package youtube

import (
	"context"
	"fmt"
	"time"

	"video-recs/internal/model"
)

// Mock returns deterministic fake videos so the API can run without a
// YouTube key. Every 8th video is shared across keywords to exercise dedupe.
type Mock struct{}

func (Mock) Cost() int { return 0 }

func (Mock) Search(ctx context.Context, keyword string) ([]model.Video, error) {
	now := time.Now()
	out := make([]model.Video, 0, MaxResults)
	for i := 0; i < MaxResults; i++ {
		id := fmt.Sprintf("mock-%s-%02d", keyword, i)
		if i%8 == 0 {
			id = fmt.Sprintf("mock-shared-%02d", i/8)
		}
		out = append(out, model.Video{
			VideoID:         id,
			Title:           fmt.Sprintf("%s video %d", keyword, i+1),
			Channel:         "Mock Channel " + keyword,
			ThumbnailURL:    "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg",
			URL:             model.WatchURL(id),
			PublishedAt:     now.Add(-time.Duration(i*3) * 24 * time.Hour),
			ViewCount:       int64((i*7919 + len(keyword)*104729) % 1000000),
			DurationSeconds: 60 + (i*37)%1200,
		})
	}
	return out, nil
}
