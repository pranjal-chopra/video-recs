package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr          string
	DatabaseURL       string
	RedisAddr         string
	RedisPassword     string
	JWTSecret         string
	AccessTokenTTL    time.Duration
	RefreshTokenTTL   time.Duration
	YouTubeAPIKey     string
	YouTubeMock       bool
	YouTubeDailyQuota int
	Region            string
	Language          string
	AllowedOrigins    []string
	UserRPM           int
	AuthIPRPM         int
}

func Load() (*Config, error) {
	var errs []error
	c := &Config{
		HTTPAddr:          env("HTTP_ADDR", ":8080"),
		DatabaseURL:       os.Getenv("DATABASE_URL"),
		RedisAddr:         env("REDIS_ADDR", "localhost:6379"),
		RedisPassword:     os.Getenv("REDIS_PASSWORD"),
		JWTSecret:         os.Getenv("JWT_SECRET"),
		AccessTokenTTL:    duration("ACCESS_TOKEN_TTL", 15*time.Minute, &errs),
		RefreshTokenTTL:   duration("REFRESH_TOKEN_TTL", 168*time.Hour, &errs),
		YouTubeAPIKey:     os.Getenv("YOUTUBE_API_KEY"),
		YouTubeMock:       boolean("YOUTUBE_MOCK", false, &errs),
		YouTubeDailyQuota: integer("YOUTUBE_DAILY_QUOTA", 10000, &errs),
		Region:            env("YOUTUBE_REGION", "IN"),
		Language:          env("YOUTUBE_LANGUAGE", "en"),
		AllowedOrigins:    list("ALLOWED_ORIGINS"),
		UserRPM:           integer("RATE_LIMIT_USER_RPM", 60, &errs),
		AuthIPRPM:         integer("RATE_LIMIT_AUTH_RPM", 10, &errs),
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if len(c.JWTSecret) < 32 {
		errs = append(errs, errors.New("JWT_SECRET must be at least 32 characters"))
	}
	if !c.YouTubeMock && c.YouTubeAPIKey == "" {
		errs = append(errs, errors.New("YOUTUBE_API_KEY is required unless YOUTUBE_MOCK=true"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return c, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func duration(key string, def time.Duration, errs *[]error) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		*errs = append(*errs, fmt.Errorf("%s must be a positive duration like 15m", key))
		return def
	}
	return d
}

func integer(key string, def int, errs *[]error) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		*errs = append(*errs, fmt.Errorf("%s must be a positive integer", key))
		return def
	}
	return n
}

func boolean(key string, def bool, errs *[]error) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s must be true or false", key))
		return def
	}
	return b
}

func list(key string) []string {
	var out []string
	for _, p := range strings.Split(os.Getenv(key), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
