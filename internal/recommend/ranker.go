package recommend

import (
	"math"
	"sort"
	"time"

	"video-recs/internal/model"
)

const Total = 10

const (
	wRelevance  = 0.5
	wPopularity = 0.2
	wFreshness  = 0.2
	wMulti      = 0.1
)

type candidate struct {
	video    model.Video
	keywords []string
	bestRel  float64
	score    float64
}

// Split divides total slots across n keywords. Earlier keywords (in priority
// order) get the remainder: n=3, total=10 gives 4, 3, 3.
func Split(n, total int) []int {
	if n <= 0 {
		return nil
	}
	base, rem := total/n, total%n
	out := make([]int, n)
	for i := range out {
		out[i] = base
		if i < rem {
			out[i]++
		}
	}
	return out
}

func better(a, b *candidate) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	if !a.video.PublishedAt.Equal(b.video.PublishedAt) {
		return a.video.PublishedAt.After(b.video.PublishedAt)
	}
	return a.video.VideoID < b.video.VideoID
}

// Select picks up to total videos from per-keyword ranked lists:
//  1. pool and dedupe by video ID, keeping all matched keywords
//  2. score every candidate
//  3. quota pass: each keyword (best candidate first) takes its slots
//  4. refill from the best remaining videos
//  5. sort the final list by score
func Select(lists map[string][]model.Video, total int) []model.Video {
	kws := make([]string, 0, len(lists))
	for kw, vs := range lists {
		if len(vs) > 0 {
			kws = append(kws, kw)
		}
	}
	sort.Strings(kws)
	if len(kws) == 0 {
		return nil
	}

	pool := make(map[string]*candidate)
	for _, kw := range kws {
		vs := lists[kw]
		for i, v := range vs {
			rel := 1 - float64(i)/float64(len(vs))
			c, ok := pool[v.VideoID]
			if !ok {
				c = &candidate{video: v}
				pool[v.VideoID] = c
			}
			if n := len(c.keywords); n == 0 || c.keywords[n-1] != kw {
				c.keywords = append(c.keywords, kw)
			}
			if rel > c.bestRel {
				c.bestRel = rel
			}
		}
	}

	maxLog := 0.0
	for _, c := range pool {
		if l := math.Log10(float64(c.video.ViewCount) + 1); l > maxLog {
			maxLog = l
		}
	}
	now := time.Now()
	for _, c := range pool {
		pop := 0.0
		if maxLog > 0 {
			pop = math.Log10(float64(c.video.ViewCount)+1) / maxLog
		}
		ageDays := now.Sub(c.video.PublishedAt).Hours() / 24
		if ageDays < 0 {
			ageDays = 0
		}
		fresh := 1 / (1 + ageDays/180)
		multi := 0.0
		if len(kws) > 1 {
			multi = float64(len(c.keywords)-1) / float64(len(kws)-1)
		}
		c.score = wRelevance*c.bestRel + wPopularity*pop + wFreshness*fresh + wMulti*multi
	}

	byKW := make(map[string][]*candidate)
	for _, c := range pool {
		for _, kw := range c.keywords {
			byKW[kw] = append(byKW[kw], c)
		}
	}
	for _, list := range byKW {
		list := list
		sort.Slice(list, func(i, j int) bool { return better(list[i], list[j]) })
	}

	// Priority: keyword whose best candidate scores highest goes first.
	order := append([]string(nil), kws...)
	sort.SliceStable(order, func(i, j int) bool {
		bi, bj := byKW[order[i]][0].score, byKW[order[j]][0].score
		if bi != bj {
			return bi > bj
		}
		return order[i] < order[j]
	})
	slots := Split(len(order), total)

	picked := make(map[string]bool)
	var out []*candidate
	for idx, kw := range order {
		taken := 0
		for _, c := range byKW[kw] {
			if taken >= slots[idx] {
				break
			}
			if picked[c.video.VideoID] {
				continue
			}
			picked[c.video.VideoID] = true
			out = append(out, c)
			taken++
		}
	}

	if len(out) < total {
		rest := make([]*candidate, 0, len(pool))
		for id, c := range pool {
			if !picked[id] {
				rest = append(rest, c)
			}
		}
		sort.Slice(rest, func(i, j int) bool { return better(rest[i], rest[j]) })
		for _, c := range rest {
			if len(out) >= total {
				break
			}
			out = append(out, c)
		}
	}

	sort.Slice(out, func(i, j int) bool { return better(out[i], out[j]) })
	result := make([]model.Video, 0, len(out))
	for _, c := range out {
		v := c.video
		v.MatchedKeywords = c.keywords
		result = append(result, v)
	}
	return result
}
