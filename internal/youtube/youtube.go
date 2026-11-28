package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"video-recs/internal/model"
)

const (
	searchURL  = "https://www.googleapis.com/youtube/v3/search"
	videosURL  = "https://www.googleapis.com/youtube/v3/videos"
	MaxResults = 25
	searchCost = 100 // quota units for search.list
	videosCost = 1   // quota units for videos.list
)

// Provider fetches ranked videos for one keyword.
type Provider interface {
	Search(ctx context.Context, keyword string) ([]model.Video, error)
	// Cost is the quota units one Search call uses.
	Cost() int
}

type Client struct {
	apiKey   string
	region   string
	language string
	http     *http.Client
}

func NewClient(apiKey, region, language string) *Client {
	return &Client{
		apiKey:   apiKey,
		region:   region,
		language: language,
		http:     &http.Client{Timeout: 6 * time.Second},
	}
}

func (c *Client) Cost() int { return searchCost + videosCost }

func (c *Client) Search(ctx context.Context, keyword string) ([]model.Video, error) {
	q := url.Values{}
	q.Set("part", "snippet")
	q.Set("type", "video")
	q.Set("maxResults", strconv.Itoa(MaxResults))
	q.Set("q", keyword)
	q.Set("regionCode", c.region)
	q.Set("relevanceLanguage", c.language)
	q.Set("safeSearch", "moderate")

	var sr struct {
		Items []struct {
			ID struct {
				VideoID string `json:"videoId"`
			} `json:"id"`
			Snippet struct {
				Title        string `json:"title"`
				ChannelTitle string `json:"channelTitle"`
				PublishedAt  string `json:"publishedAt"`
				Thumbnails   map[string]struct {
					URL string `json:"url"`
				} `json:"thumbnails"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := c.get(ctx, searchURL, q, &sr); err != nil {
		return nil, err
	}

	videos := make([]model.Video, 0, len(sr.Items))
	ids := make([]string, 0, len(sr.Items))
	for _, it := range sr.Items {
		if it.ID.VideoID == "" {
			continue
		}
		published, _ := time.Parse(time.RFC3339, it.Snippet.PublishedAt)
		thumb := it.Snippet.Thumbnails["high"].URL
		if thumb == "" {
			thumb = it.Snippet.Thumbnails["medium"].URL
		}
		if thumb == "" {
			thumb = it.Snippet.Thumbnails["default"].URL
		}
		videos = append(videos, model.Video{
			VideoID:      it.ID.VideoID,
			Title:        html.UnescapeString(it.Snippet.Title),
			Channel:      html.UnescapeString(it.Snippet.ChannelTitle),
			ThumbnailURL: thumb,
			URL:          model.WatchURL(it.ID.VideoID),
			PublishedAt:  published,
		})
		ids = append(ids, it.ID.VideoID)
	}
	if len(videos) == 0 {
		return nil, nil
	}

	// One batched call for view counts and durations.
	vq := url.Values{}
	vq.Set("part", "contentDetails,statistics")
	vq.Set("id", strings.Join(ids, ","))
	var vr struct {
		Items []struct {
			ID             string `json:"id"`
			ContentDetails struct {
				Duration string `json:"duration"`
			} `json:"contentDetails"`
			Statistics struct {
				ViewCount string `json:"viewCount"`
			} `json:"statistics"`
		} `json:"items"`
	}
	if err := c.get(ctx, videosURL, vq, &vr); err != nil {
		return nil, err
	}
	details := make(map[string]int, len(vr.Items))
	for i, it := range vr.Items {
		details[it.ID] = i
	}
	for i := range videos {
		idx, ok := details[videos[i].VideoID]
		if !ok {
			continue
		}
		it := vr.Items[idx]
		videos[i].ViewCount, _ = strconv.ParseInt(it.Statistics.ViewCount, 10, 64)
		videos[i].DurationSeconds = parseISODuration(it.ContentDetails.Duration)
	}
	return videos, nil
}

func (c *Client) get(ctx context.Context, endpoint string, q url.Values, out any) error {
	q.Set("key", c.apiKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return errors.New("youtube: build request failed")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// url.Error contains the full URL including the API key, so unwrap it.
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("youtube: request failed: %w", ue.Err)
		}
		return errors.New("youtube: request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return errors.New("youtube: read response failed")
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return fmt.Errorf("youtube: status %d: %s", resp.StatusCode, snippet)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("youtube: bad response body")
	}
	return nil
}

var durationRe = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)

// parseISODuration converts values like PT10M12S to seconds.
func parseISODuration(s string) int {
	m := durationRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	num := func(v string) int { n, _ := strconv.Atoi(v); return n }
	return num(m[1])*86400 + num(m[2])*3600 + num(m[3])*60 + num(m[4])
}
