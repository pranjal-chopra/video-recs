package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Sliding window counter, atomic in one Lua script. Usage is estimated as
// previous_window * (remaining fraction of window) + current_window.
var slidingScript = redis.NewScript(`
local limit   = tonumber(ARGV[1])
local window  = tonumber(ARGV[2])
local elapsed = tonumber(ARGV[3])
local cur  = tonumber(redis.call('GET', KEYS[1]) or '0')
local prev = tonumber(redis.call('GET', KEYS[2]) or '0')
local est = prev * (window - elapsed) / window + cur
if est >= limit then
  return {0, 0}
end
redis.call('INCR', KEYS[1])
redis.call('PEXPIRE', KEYS[1], window * 2)
return {1, math.max(0, math.floor(limit - est - 1))}
`)

var errLimiterUnavailable = errors.New("rate limiter unavailable")

type decision struct {
	Allowed    bool
	Remaining  int
	RetryAfter time.Duration
}

type Limiter struct {
	rdb *redis.Client
	mem *memLimiter
	log *slog.Logger
}

func NewLimiter(rdb *redis.Client, log *slog.Logger) *Limiter {
	return &Limiter{rdb: rdb, mem: &memLimiter{m: make(map[string]*memEntry)}, log: log}
}

// Allow checks the limit in Redis. If Redis is down it either fails closed
// (error) or falls back to a per-instance in-memory limiter.
func (l *Limiter) Allow(ctx context.Context, key string, limit int, window time.Duration, failClosed bool) (decision, error) {
	nowMs := time.Now().UnixMilli()
	winMs := window.Milliseconds()
	idx := nowMs / winMs
	elapsed := nowMs % winMs
	cur := fmt.Sprintf("rl:%s:%d", key, idx)
	prev := fmt.Sprintf("rl:%s:%d", key, idx-1)

	res, err := slidingScript.Run(ctx, l.rdb, []string{cur, prev}, limit, winMs, elapsed).Int64Slice()
	if err == nil && len(res) == 2 {
		return decision{
			Allowed:    res[0] == 1,
			Remaining:  int(res[1]),
			RetryAfter: time.Duration(winMs-elapsed) * time.Millisecond,
		}, nil
	}
	l.log.Warn("rate limiter redis error", "err", err)
	if failClosed {
		return decision{}, errLimiterUnavailable
	}
	return l.mem.allow(key, limit, window), nil
}

type memEntry struct {
	count int
	reset time.Time
}

type memLimiter struct {
	mu sync.Mutex
	m  map[string]*memEntry
}

func (m *memLimiter) allow(key string, limit int, window time.Duration) decision {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if len(m.m) > 10000 {
		for k, e := range m.m {
			if now.After(e.reset) {
				delete(m.m, k)
			}
		}
	}
	e, ok := m.m[key]
	if !ok || now.After(e.reset) {
		e = &memEntry{reset: now.Add(window)}
		m.m[key] = e
	}
	if e.count >= limit {
		return decision{Allowed: false, RetryAfter: e.reset.Sub(now)}
	}
	e.count++
	return decision{Allowed: true, Remaining: limit - e.count, RetryAfter: e.reset.Sub(now)}
}

// enforce applies a one minute limit and writes the error response itself.
// It returns true when the request may continue.
func (s *Server) enforce(w http.ResponseWriter, r *http.Request, key string, limit int, failClosed bool) bool {
	d, err := s.limiter.Allow(r.Context(), key, limit, time.Minute, failClosed)
	if err != nil {
		w.Header().Set("Retry-After", "5")
		writeError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Service temporarily unavailable")
		return false
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(d.Remaining))
	if !d.Allowed {
		secs := int(math.Ceil(d.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, r, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests")
		return false
	}
	return true
}

// ipLimit runs before auth. Login and register fail closed if Redis is down.
func (s *Server) ipLimit(failClosed bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.enforce(w, r, "ip:auth:"+clientIP(r), s.cfg.AuthIPRPM, failClosed) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// userLimit runs after JWT auth because it needs the verified user ID.
func (s *Server) userLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := claimsFrom(r.Context())
		if !s.enforce(w, r, "u:"+claims.UserID, s.cfg.UserRPM, false) {
			return
		}
		next.ServeHTTP(w, r)
	})
}
