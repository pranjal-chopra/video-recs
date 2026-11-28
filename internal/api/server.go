package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"video-recs/internal/auth"
	"video-recs/internal/config"
	"video-recs/internal/model"
	"video-recs/internal/recommend"
	"video-recs/internal/store"
)

const (
	maxLoginFailures = 5
	lockoutWindow    = 15 * time.Minute
)

type Server struct {
	cfg       *config.Config
	log       *slog.Logger
	pg        *store.Postgres
	rdb       *redis.Client
	hasher    *auth.Hasher
	tokens    *auth.TokenManager
	rec       *recommend.Service
	limiter   *Limiter
	dummyHash string // verified against when the email is unknown, to equalise timing
}

func NewServer(cfg *config.Config, log *slog.Logger, pg *store.Postgres, rdb *redis.Client, rec *recommend.Service) (*Server, error) {
	hasher := auth.NewHasher(4)
	dummy, err := hasher.Hash("dummy-password-used-for-timing")
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:       cfg,
		log:       log,
		pg:        pg,
		rdb:       rdb,
		hasher:    hasher,
		tokens:    auth.NewTokenManager(cfg.JWTSecret, cfg.AccessTokenTTL),
		rec:       rec,
		limiter:   NewLimiter(rdb, log),
		dummyHash: dummy,
	}, nil
}

// Routes builds the router. Middleware order: request ID, logging, panic
// recovery, security headers, CORS, body limit, per-IP limiter (auth routes),
// JWT auth, per-user limiter, handler.
func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(requestIDMiddleware, s.loggingMiddleware, s.recoverMiddleware,
		securityHeaders, cors(s.cfg.AllowedOrigins), bodyLimit(1<<20))

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "Not found")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed")
	})

	r.Get("/healthz", s.handleHealth)
	r.Get("/readyz", s.handleReady)

	r.Route("/api/v1", func(r chi.Router) {
		r.With(s.ipLimit(true)).Post("/auth/register", s.handleRegister)
		r.With(s.ipLimit(true)).Post("/auth/login", s.handleLogin)
		r.With(s.ipLimit(false)).Post("/auth/refresh", s.handleRefresh)

		r.Group(func(r chi.Router) {
			r.Use(s.authenticate, s.userLimit)
			r.Post("/auth/logout", s.handleLogout)
			r.Get("/recommendations", s.handleRecommendations)
			r.Get("/history", s.handleHistory)
		})
	})
	return r
}

// ---- health ----

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.pg.Ping(ctx); err != nil {
		s.log.Error("readiness: postgres down", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	if err := s.rdb.Ping(ctx).Err(); err != nil {
		s.log.Error("readiness: redis down", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- auth ----

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

func normalizeEmail(raw string) (string, bool) {
	e := strings.ToLower(strings.TrimSpace(raw))
	if len(e) < 3 || len(e) > 254 {
		return "", false
	}
	addr, err := mail.ParseAddress(e)
	if err != nil || addr.Address != e {
		return "", false
	}
	return e, true
}

func (s *Server) audit(r *http.Request, event, userID string) {
	s.log.Info("auth", "event", event, "user_id", userID,
		"ip", clientIP(r), "request_id", requestID(r.Context()))
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if err := readJSON(r, &in); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_BODY", "Invalid request body")
		return
	}
	email, ok := normalizeEmail(in.Email)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "INVALID_EMAIL", "Invalid email address")
		return
	}
	if n := utf8.RuneCountInString(in.Password); n < 10 || n > 128 {
		writeError(w, r, http.StatusBadRequest, "INVALID_PASSWORD", "Password must be 10 to 128 characters")
		return
	}
	hash, err := s.hasher.Hash(in.Password)
	if err != nil {
		s.log.Error("hash failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	user, err := s.pg.CreateUser(r.Context(), email, hash)
	if errors.Is(err, store.ErrEmailTaken) {
		writeError(w, r, http.StatusConflict, "EMAIL_TAKEN", "Email already registered")
		return
	}
	if err != nil {
		s.log.Error("create user failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	s.audit(r, "register", user.ID)
	writeJSON(w, http.StatusCreated, map[string]string{"id": user.ID, "email": user.Email})
}

func loginFailKey(email string) string {
	sum := sha256.Sum256([]byte(email))
	return "login:fail:" + hex.EncodeToString(sum[:])
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if err := readJSON(r, &in); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_BODY", "Invalid request body")
		return
	}
	invalid := func() {
		writeError(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Invalid email or password")
	}
	email, ok := normalizeEmail(in.Email)
	if !ok || len(in.Password) > 512 {
		invalid()
		return
	}

	// Lockout. A locked account gets the same response as a wrong password.
	key := loginFailKey(email)
	failures, err := s.rdb.Get(r.Context(), key).Int()
	if err != nil && !errors.Is(err, redis.Nil) {
		s.log.Warn("lockout check failed", "err", err)
		w.Header().Set("Retry-After", "5")
		writeError(w, r, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Service temporarily unavailable")
		return
	}
	if failures >= maxLoginFailures {
		s.audit(r, "login_locked", "")
		invalid()
		return
	}

	fail := func(userID string) {
		if n, err := s.rdb.Incr(r.Context(), key).Result(); err == nil {
			_ = n
			s.rdb.Expire(r.Context(), key, lockoutWindow)
		}
		s.audit(r, "login_failed", userID)
		invalid()
	}

	user, err := s.pg.GetUserByEmail(r.Context(), email)
	if errors.Is(err, store.ErrNotFound) {
		_, _ = s.hasher.Verify(in.Password, s.dummyHash)
		fail("")
		return
	}
	if err != nil {
		s.log.Error("get user failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	match, err := s.hasher.Verify(in.Password, user.PasswordHash)
	if err != nil || !match || !user.IsActive {
		fail(user.ID)
		return
	}
	s.rdb.Del(r.Context(), key)

	access, err := s.tokens.NewAccessToken(user.ID)
	if err != nil {
		s.log.Error("sign token failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	refresh, refreshHash, err := auth.NewRefreshToken()
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	familyID := uuid.NewString()
	if err := s.pg.InsertRefreshToken(r.Context(), user.ID, familyID, refreshHash,
		time.Now().Add(s.cfg.RefreshTokenTTL)); err != nil {
		s.log.Error("store refresh token failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	s.audit(r, "login_success", user.ID)
	writeJSON(w, http.StatusOK, tokenResponse{
		AccessToken:  access,
		RefreshToken: refresh,
		TokenType:    "Bearer",
		ExpiresIn:    int(s.tokens.AccessTTL().Seconds()),
	})
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := readJSON(r, &in); err != nil || in.RefreshToken == "" || len(in.RefreshToken) > 200 {
		writeError(w, r, http.StatusBadRequest, "INVALID_BODY", "Invalid request body")
		return
	}
	newRaw, newHash, err := auth.NewRefreshToken()
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	userID, err := s.pg.RotateRefreshToken(r.Context(), auth.HashRefreshToken(in.RefreshToken),
		newHash, time.Now().Add(s.cfg.RefreshTokenTTL))
	switch {
	case errors.Is(err, store.ErrTokenReuse):
		s.audit(r, "refresh_reuse_detected", "")
		writeError(w, r, http.StatusUnauthorized, "INVALID_TOKEN", "Invalid refresh token")
		return
	case errors.Is(err, store.ErrInvalidToken):
		writeError(w, r, http.StatusUnauthorized, "INVALID_TOKEN", "Invalid refresh token")
		return
	case err != nil:
		s.log.Error("rotate refresh failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	access, err := s.tokens.NewAccessToken(userID)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	s.audit(r, "refresh", userID)
	writeJSON(w, http.StatusOK, tokenResponse{
		AccessToken:  access,
		RefreshToken: newRaw,
		TokenType:    "Bearer",
		ExpiresIn:    int(s.tokens.AccessTTL().Seconds()),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())

	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := readJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, r, http.StatusBadRequest, "INVALID_BODY", "Invalid request body")
		return
	}
	if in.RefreshToken != "" {
		if err := s.pg.RevokeRefreshFamily(r.Context(), auth.HashRefreshToken(in.RefreshToken), claims.UserID); err != nil {
			s.log.Error("revoke refresh failed", "err", err)
			writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
			return
		}
	}
	// Denylist the access token until it would have expired anyway.
	if ttl := time.Until(claims.ExpiresAt); ttl > 0 {
		if err := s.rdb.Set(r.Context(), "jwt:deny:"+claims.JTI, 1, ttl).Err(); err != nil {
			s.log.Warn("denylist write failed", "err", err)
		}
	}
	s.audit(r, "logout", claims.UserID)
	w.WriteHeader(http.StatusNoContent)
}

// ---- recommendations and history ----

func (s *Server) handleRecommendations(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	keywords, err := recommend.NormalizeKeywords(r.URL.Query().Get("keywords"))
	if err != nil {
		var ve *recommend.ValidationError
		if errors.As(err, &ve) {
			writeError(w, r, http.StatusBadRequest, "INVALID_KEYWORDS", ve.Msg)
			return
		}
		writeError(w, r, http.StatusBadRequest, "INVALID_KEYWORDS", "Invalid keywords")
		return
	}
	res, err := s.rec.Recommend(r.Context(), claims.UserID, keywords)
	if errors.Is(err, recommend.ErrNoData) {
		w.Header().Set("Retry-After", "60")
		writeError(w, r, http.StatusServiceUnavailable, "NO_DATA", "Recommendations are temporarily unavailable")
		return
	}
	if err != nil {
		s.log.Error("recommend failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Keywords []string      `json:"keywords"`
		Count    int           `json:"count"`
		Cached   bool          `json:"cached"`
		Videos   []model.Video `json:"videos"`
	}{res.Keywords, len(res.Videos), res.Cached, res.Videos})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	q := r.URL.Query()

	limit := 20
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeError(w, r, http.StatusBadRequest, "INVALID_LIMIT", "limit must be 1 to 100")
			return
		}
		limit = n
	}
	var before int64
	if v := q.Get("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeError(w, r, http.StatusBadRequest, "INVALID_CURSOR", "Invalid cursor")
			return
		}
		before = n
	}

	items, err := s.pg.ListHistory(r.Context(), claims.UserID, limit+1, before)
	if err != nil {
		s.log.Error("list history failed", "err", err)
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "Internal server error")
		return
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		next = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}
