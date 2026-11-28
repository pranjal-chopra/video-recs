CREATE EXTENSION IF NOT EXISTS citext;  -- case-insensitive email
-- gen_random_uuid() is built in from PostgreSQL 13

CREATE TABLE users (
  id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email         CITEXT UNIQUE NOT NULL,
  password_hash TEXT NOT NULL,
  is_active     BOOLEAN NOT NULL DEFAULT TRUE,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE refresh_tokens (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  family_id   UUID NOT NULL,  -- one family per login, kept across rotations
  token_hash  TEXT NOT NULL UNIQUE,
  expires_at  TIMESTAMPTZ NOT NULL,
  revoked_at  TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_refresh_family ON refresh_tokens (family_id);
-- A token with revoked_at set that is presented again is reuse: revoke the whole family.

CREATE TABLE videos (
  video_id         TEXT PRIMARY KEY,
  title            TEXT NOT NULL,
  channel_title    TEXT NOT NULL,
  thumbnail_url    TEXT,
  published_at     TIMESTAMPTZ,
  view_count       BIGINT,
  duration_seconds INT,
  fetched_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE video_keywords (
  keyword        TEXT NOT NULL,
  video_id       TEXT NOT NULL REFERENCES videos(video_id) ON DELETE CASCADE,
  relevance_rank INT NOT NULL,
  fetched_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (keyword, video_id)
);
CREATE INDEX idx_video_keywords_kw_time ON video_keywords (keyword, fetched_at DESC);

CREATE TABLE search_history (
  id         BIGSERIAL PRIMARY KEY,
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  keywords   TEXT[] NOT NULL,
  video_ids  TEXT[] NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_history_user_time ON search_history (user_id, created_at DESC);
