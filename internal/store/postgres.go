package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"video-recs/internal/model"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrEmailTaken   = errors.New("email already registered")
	ErrInvalidToken = errors.New("invalid refresh token")
	ErrTokenReuse   = errors.New("refresh token reuse detected")
)

type Postgres struct {
	pool *pgxpool.Pool
}

func NewPostgres(ctx context.Context, url string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Postgres{pool: pool}, nil
}

func (p *Postgres) Close()                         { p.pool.Close() }
func (p *Postgres) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }

// ---- users ----

func (p *Postgres) CreateUser(ctx context.Context, email, passwordHash string) (model.User, error) {
	u := model.User{Email: email, PasswordHash: passwordHash, IsActive: true}
	err := p.pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id::text`,
		email, passwordHash).Scan(&u.ID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.User{}, ErrEmailTaken
		}
		return model.User{}, err
	}
	return u, nil
}

func (p *Postgres) GetUserByEmail(ctx context.Context, email string) (model.User, error) {
	var u model.User
	err := p.pool.QueryRow(ctx,
		`SELECT id::text, email::text, password_hash, is_active FROM users WHERE email = $1`,
		email).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.IsActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.User{}, ErrNotFound
	}
	return u, err
}

// ---- refresh tokens ----

func (p *Postgres) InsertRefreshToken(ctx context.Context, userID, familyID, tokenHash string, expiresAt time.Time) error {
	_, err := p.pool.Exec(ctx,
		`INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)`,
		userID, familyID, tokenHash, expiresAt)
	return err
}

// RotateRefreshToken revokes the presented token and stores its replacement in
// the same family. Presenting an already revoked token revokes the whole family.
func (p *Postgres) RotateRefreshToken(ctx context.Context, oldHash, newHash string, newExpires time.Time) (string, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var userID, familyID string
	var revokedAt *time.Time
	var expiresAt time.Time
	var active bool
	err = tx.QueryRow(ctx, `
		SELECT rt.user_id::text, rt.family_id::text, rt.revoked_at, rt.expires_at, u.is_active
		FROM refresh_tokens rt JOIN users u ON u.id = rt.user_id
		WHERE rt.token_hash = $1
		FOR UPDATE OF rt`, oldHash).Scan(&userID, &familyID, &revokedAt, &expiresAt, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidToken
	}
	if err != nil {
		return "", err
	}

	if revokedAt != nil {
		if _, err := tx.Exec(ctx,
			`UPDATE refresh_tokens SET revoked_at = now() WHERE family_id = $1 AND revoked_at IS NULL`,
			familyID); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", ErrTokenReuse
	}
	if !active || time.Now().After(expiresAt) {
		return "", ErrInvalidToken
	}

	if _, err := tx.Exec(ctx,
		`UPDATE refresh_tokens SET revoked_at = now() WHERE token_hash = $1`, oldHash); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)`,
		userID, familyID, newHash, newExpires); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return userID, nil
}

// RevokeRefreshFamily revokes every active token in the family of the given
// token, but only if it belongs to userID.
func (p *Postgres) RevokeRefreshFamily(ctx context.Context, tokenHash, userID string) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE revoked_at IS NULL AND user_id = $2
		  AND family_id = (SELECT family_id FROM refresh_tokens WHERE token_hash = $1 AND user_id = $2)`,
		tokenHash, userID)
	return err
}

// ---- videos ----

// KeywordVideos returns stored videos for a keyword in YouTube relevance order.
// maxAge <= 0 means any age.
func (p *Postgres) KeywordVideos(ctx context.Context, keyword string, maxAge time.Duration) ([]model.Video, error) {
	cutoff := time.Unix(0, 0)
	if maxAge > 0 {
		cutoff = time.Now().Add(-maxAge)
	}
	rows, err := p.pool.Query(ctx, `
		SELECT v.video_id, v.title, v.channel_title,
		       COALESCE(v.thumbnail_url, ''),
		       COALESCE(v.published_at, 'epoch'::timestamptz),
		       COALESCE(v.view_count, 0),
		       COALESCE(v.duration_seconds, 0)
		FROM video_keywords vk JOIN videos v ON v.video_id = vk.video_id
		WHERE vk.keyword = $1 AND vk.fetched_at > $2
		ORDER BY vk.relevance_rank ASC`, keyword, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Video
	for rows.Next() {
		var v model.Video
		if err := rows.Scan(&v.VideoID, &v.Title, &v.Channel, &v.ThumbnailURL,
			&v.PublishedAt, &v.ViewCount, &v.DurationSeconds); err != nil {
			return nil, err
		}
		v.URL = model.WatchURL(v.VideoID)
		out = append(out, v)
	}
	return out, rows.Err()
}

// SaveKeywordVideos upserts videos and replaces the keyword's ranked list.
func (p *Postgres) SaveKeywordVideos(ctx context.Context, keyword string, videos []model.Video) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	for _, v := range videos {
		if _, err := tx.Exec(ctx, `
			INSERT INTO videos (video_id, title, channel_title, thumbnail_url, published_at, view_count, duration_seconds, fetched_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			ON CONFLICT (video_id) DO UPDATE SET
			  title = EXCLUDED.title, channel_title = EXCLUDED.channel_title,
			  thumbnail_url = EXCLUDED.thumbnail_url, published_at = EXCLUDED.published_at,
			  view_count = EXCLUDED.view_count, duration_seconds = EXCLUDED.duration_seconds,
			  fetched_at = now()`,
			v.VideoID, v.Title, v.Channel, v.ThumbnailURL, v.PublishedAt, v.ViewCount, v.DurationSeconds); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM video_keywords WHERE keyword = $1`, keyword); err != nil {
		return err
	}
	for i, v := range videos {
		if _, err := tx.Exec(ctx,
			`INSERT INTO video_keywords (keyword, video_id, relevance_rank) VALUES ($1, $2, $3)
			 ON CONFLICT (keyword, video_id) DO NOTHING`,
			keyword, v.VideoID, i); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ---- history ----

func (p *Postgres) InsertHistory(ctx context.Context, userID string, keywords, videoIDs []string) error {
	_, err := p.pool.Exec(ctx,
		`INSERT INTO search_history (user_id, keywords, video_ids) VALUES ($1, $2, $3)`,
		userID, keywords, videoIDs)
	return err
}

// ListHistory returns newest first. beforeID == 0 means from the newest entry.
func (p *Postgres) ListHistory(ctx context.Context, userID string, limit int, beforeID int64) ([]model.HistoryItem, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id, keywords, video_ids, created_at FROM search_history
		WHERE user_id = $1 AND ($2::bigint = 0 OR id < $2::bigint)
		ORDER BY id DESC LIMIT $3`, userID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []model.HistoryItem{}
	for rows.Next() {
		var h model.HistoryItem
		if err := rows.Scan(&h.ID, &h.Keywords, &h.VideoIDs, &h.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
