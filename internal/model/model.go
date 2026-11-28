package model

import "time"

// Video is the shape returned to clients and stored in the Redis cache.
type Video struct {
	VideoID         string    `json:"video_id"`
	Title           string    `json:"title"`
	Channel         string    `json:"channel"`
	ThumbnailURL    string    `json:"thumbnail_url"`
	URL             string    `json:"url"`
	PublishedAt     time.Time `json:"published_at"`
	ViewCount       int64     `json:"view_count"`
	DurationSeconds int       `json:"duration_seconds"`
	MatchedKeywords []string  `json:"matched_keywords"`
}

type User struct {
	ID           string
	Email        string
	PasswordHash string
	IsActive     bool
}

type HistoryItem struct {
	ID        int64     `json:"id"`
	Keywords  []string  `json:"keywords"`
	VideoIDs  []string  `json:"video_ids"`
	CreatedAt time.Time `json:"created_at"`
}

func WatchURL(videoID string) string {
	return "https://www.youtube.com/watch?v=" + videoID
}
