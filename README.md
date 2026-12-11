# Keyword Video Recommendation API

A secure REST API written in Go that turns 1 to 5 plain keywords (for example `cooking`, `bollywood`, `sports`) into 10 relevant YouTube video recommendations. Input is keywords only, never sentences.

Built with **Go**, **PostgreSQL** and **Redis**. Every data endpoint needs authentication and is rate limited. A small web page is included as a frontend.

## Demo

**[Watch the demo video](YOUR_VIDEO_LINK)**

The demo shows:

1. Creating an account and signing in on the web page.
2. Typing keywords (`cooking`, `bollywood`, `sports`) and getting 10 video picks, with the keyword colors and rank on each card.
3. Repeating a search to show results served from stored data (cache).
4. Security checks: no token gives 401, logout invalidates a token, refresh token reuse is rejected, login lockout and rate limiting.
5. The architecture: Go API, Redis, PostgreSQL, YouTube.

## Contents

- [Demo](#demo)
- [Features](#features)
- [How it works](#how-it-works)
- [Quick start](#quick-start)
- [Using real YouTube data](#using-real-youtube-data)
- [Frontend](#frontend)
- [API reference](#api-reference)
- [Configuration](#configuration)
- [Security](#security)
- [Project structure](#project-structure)
- [Development and testing](#development-and-testing)
- [Troubleshooting](#troubleshooting)
- [Production checklist](#production-checklist)
- [Roadmap](#roadmap)

## Features

- Keyword input only: 1 to 5 keywords, 2 to 30 characters each (letters, digits, hyphens).
- Returns 10 videos, split fairly across keywords, deduplicated, ranked by relevance, popularity and freshness.
- JWT access tokens (15 min) with rotating refresh tokens (7 days) and reuse detection.
- Argon2id password hashing, login lockout, per-IP and per-user rate limits.
- Redis caching so the YouTube quota (about 100 searches per day by default) is not wasted.
- Daily quota guard, plus fallback to stored Postgres results if YouTube fails.
- Search history per user.
- Mock mode: runs with fake videos, so no YouTube key is needed to try it.
- Single-file web frontend, Docker Compose setup, unit tests, a security test script, structured JSON logs.

## How it works

```mermaid
flowchart LR
    C[Client] -->|HTTPS + JWT| A[Go API]
    A --> R[(Redis)]
    A --> P[(PostgreSQL)]
    A -->|only on cache miss| Y[YouTube Data API v3]
    R -.->|keyword cache, rate limits, quota counter, token denylist| A
    P -.->|users, videos, history| A
```

For each keyword the API looks in this order:

1. Redis cache (fresh for 6 hours).
2. Postgres rows fetched within the last 24 hours.
3. YouTube `search.list` plus one batched `videos.list`, but only if the daily quota budget allows it.
4. If YouTube is unavailable or the budget is used up, older Postgres rows of any age.
5. If nothing exists for any keyword, the API returns 503.

Concurrent requests for the same uncached keyword share one YouTube call (`singleflight`).

### Ranking and selection

Each candidate video gets a score between 0 and 1:

```
score = 0.5 * relevance (position in YouTube results)
      + 0.2 * popularity (log of view count)
      + 0.2 * freshness (decays with video age)
      + 0.1 * multi-keyword bonus
```

The 10 slots are split by keyword count:

| Keywords | Slots per keyword |
| --- | --- |
| 1 | 10 |
| 2 | 5, 5 |
| 3 | 4, 3, 3 |
| 4 | 3, 3, 2, 2 |
| 5 | 2, 2, 2, 2, 2 |

Selection order: pool and dedupe by video ID, score, quota pass (the keyword with the best candidate goes first and gets the extra slots), refill from the best remaining videos if a keyword is short, then sort the final 10 by score.

## Quick start

### Prerequisites

- [Docker Desktop](https://www.docker.com/products/docker-desktop/) (must be running)
- [Git](https://git-scm.com/)
- [Go 1.22 or newer](https://go.dev/dl/) (optional, only to run the tests)

### 1. Clone

```bash
git clone <your-repo-url>
cd video-recs
```

The repository includes `go.mod` and `go.sum`, so you do not need Go to run the app with Docker.

### 2. Create your `.env`

```bash
cp .env.example .env          # PowerShell: copy .env.example .env
```

Open `.env` and set `JWT_SECRET` to a random string of at least 32 characters. In PowerShell:

```powershell
[guid]::NewGuid().ToString("N") + [guid]::NewGuid().ToString("N")
```

Or with openssl: `openssl rand -hex 32`.

Leave `YOUTUBE_MOCK=true` for now (fake videos, no YouTube key needed).

### 3. Start everything

```bash
docker compose up --build
```

This starts PostgreSQL, Redis and the API. The database schema is created automatically on the first start. Wait for a log line containing `listening`, and leave this window open.

The API is available at **http://127.0.0.1:9090**. If another program already uses port 9090, set a different `API_PORT` in `.env` and run `docker compose up -d`.

Check that it works (from a second terminal):

```powershell
Invoke-RestMethod http://127.0.0.1:9090/healthz
```

It should print `status ok`.

### 4. Try it

**PowerShell**

```powershell
$base = "http://127.0.0.1:9090/api/v1"
$cred = @{ email = "me@example.com"; password = "supersecret123" } | ConvertTo-Json

# Register (run once, a second run returns 409)
Invoke-RestMethod -Method Post -Uri "$base/auth/register" -Body $cred -ContentType "application/json"

# Login and keep the token
$login = Invoke-RestMethod -Method Post -Uri "$base/auth/login" -Body $cred -ContentType "application/json"
$headers = @{ Authorization = "Bearer $($login.access_token)" }

# Recommendations
$res = Invoke-RestMethod -Uri "$base/recommendations?keywords=cooking,bollywood,sports" -Headers $headers
$res.videos | Format-Table title, channel, view_count, matched_keywords

# History
Invoke-RestMethod -Uri "$base/history" -Headers $headers
```

**bash / curl**

```bash
BASE=http://127.0.0.1:9090/api/v1

curl -X POST $BASE/auth/register -d '{"email":"me@example.com","password":"supersecret123"}'

TOKEN=$(curl -s -X POST $BASE/auth/login \
  -d '{"email":"me@example.com","password":"supersecret123"}' | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

curl -H "Authorization: Bearer $TOKEN" "$BASE/recommendations?keywords=cooking,bollywood,sports"
```

You can also use Postman: send the same requests and set the header `Authorization: Bearer <access_token>`.

### 5. Use the web page

See [Frontend](#frontend) to open the web page and search by keyword in the browser.

### Stop and reset

```bash
docker compose down        # stop, keep data
docker compose down -v     # stop and delete the database
```

## Using real YouTube data

1. In [Google Cloud Console](https://console.cloud.google.com/), create a project and enable **YouTube Data API v3**.
2. Create an API key. Restrict it to the YouTube Data API v3 (and to your server IP when deployed).
3. In `.env` set:
   ```
   YOUTUBE_API_KEY=<your key>
   YOUTUBE_MOCK=false
   ```
4. Apply the change: `docker compose up -d --force-recreate api`.

Quota facts: the default quota is 10,000 units per day. One keyword search costs 101 units (100 for `search.list`, 1 for `videos.list`), so roughly 100 uncached keyword searches per day. The API stops calling YouTube once 90 percent of `YOUTUBE_DAILY_QUOTA` is used (the day resets at midnight Pacific time) and serves stored data instead. Check your real quota in the Google Cloud console.

## Frontend

A small single-file web page lives in `web/index.html`. It has no build step and no dependencies. You sign in, type up to five keywords (each becomes a colored chip), and get 10 video cards. Each card shows its rank, duration and the keywords it matched, and recent searches can be re-run with one click.

1. Make sure `.env` allows the page's address, then recreate the API container if you changed it:
   ```
   ALLOWED_ORIGINS=http://127.0.0.1:5500,http://localhost:5500
   ```
   ```bash
   docker compose up -d --force-recreate api
   ```
2. Serve the page. Either use the VS Code **Live Server** extension (right-click `web/index.html`, then **Open with Live Server**), or run:
   ```bash
   python -m http.server 5500 --directory web      # Windows: py -m http.server 5500 --directory web
   ```
3. Open `http://127.0.0.1:5500` (with Live Server the address is `http://127.0.0.1:5500/web/index.html`). On the sign-in screen, set **API address** to `http://127.0.0.1:9090` (your `API_PORT`) and press **Create account**.

Do not open the file by double-clicking it. Browsers send the origin `null` for local files, so the API rejects the requests. Tokens are kept in `sessionStorage` and are cleared when the tab closes. In mock mode the thumbnails are blank because the fake video IDs do not exist on YouTube.

## API reference

Base path: `/api/v1`. Request and response bodies are JSON. Protected endpoints need the header `Authorization: Bearer <access_token>`.

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| POST | `/auth/register` | No | Create an account |
| POST | `/auth/login` | No | Get access and refresh tokens |
| POST | `/auth/refresh` | Refresh token | Rotate tokens |
| POST | `/auth/logout` | Yes | Revoke tokens |
| GET | `/recommendations` | Yes | Get 10 videos for keywords |
| GET | `/history` | Yes | List your past searches |
| GET | `/healthz` | No | Liveness (outside `/api/v1`) |
| GET | `/readyz` | No | Readiness: Postgres and Redis (outside `/api/v1`) |

### POST /auth/register

```json
{ "email": "me@example.com", "password": "supersecret123" }
```

Password must be 10 to 128 characters. Returns `201` with `{ "id": "...", "email": "..." }`. A duplicate email returns `409`.

### POST /auth/login

Same body as register. Returns `200`:

```json
{
  "access_token": "eyJ...",
  "refresh_token": "kJ3...",
  "token_type": "Bearer",
  "expires_in": 900
}
```

Wrong email and wrong password give the identical `401` response.

### POST /auth/refresh

```json
{ "refresh_token": "kJ3..." }
```

Returns a new token pair. Each refresh token works once. Presenting an already used token revokes every token from that login and returns `401`.

### POST /auth/logout

Optional body `{ "refresh_token": "..." }` revokes that login's refresh tokens. The current access token is denylisted until it expires. Returns `204`.

### GET /recommendations

```
GET /api/v1/recommendations?keywords=cooking,bollywood,sports
```

Response `200`:

```json
{
  "keywords": ["bollywood", "cooking", "sports"],
  "count": 10,
  "cached": true,
  "videos": [
    {
      "video_id": "abc123XYZ_0",
      "title": "Example title",
      "channel": "Example Channel",
      "thumbnail_url": "https://i.ytimg.com/vi/abc123XYZ_0/hqdefault.jpg",
      "url": "https://www.youtube.com/watch?v=abc123XYZ_0",
      "published_at": "2026-10-01T12:00:00Z",
      "view_count": 125000,
      "duration_seconds": 612,
      "matched_keywords": ["cooking"]
    }
  ]
}
```

Keywords are trimmed, lowercased, deduplicated and sorted. `cached` is `true` when no YouTube call was made for the request.

### GET /history

Query parameters: `limit` (1 to 100, default 20) and `cursor` (the `next_cursor` from the previous page).

```json
{
  "items": [
    { "id": 12, "keywords": ["cooking"], "video_ids": ["..."], "created_at": "2026-11-28T10:00:00Z" }
  ],
  "next_cursor": "12"
}
```

`next_cursor` is an empty string on the last page.

### Errors

All errors use one shape:

```json
{ "error": { "code": "INVALID_KEYWORDS", "message": "...", "request_id": "..." } }
```

| Status | Meaning |
| --- | --- |
| 400 | Invalid body, keywords, limit or cursor |
| 401 | Missing, invalid, expired or revoked token, or bad credentials |
| 404 | Unknown route |
| 409 | Email already registered |
| 429 | Rate limit exceeded (see the `Retry-After` header) |
| 503 | No data available, or Redis is down on login and register |
| 500 | Unexpected error (generic message, details only in server logs) |

Every response carries an `X-Request-ID` header that also appears in the logs.

## Configuration

All settings are environment variables (see `.env.example`).

| Variable | Default | Description |
| --- | --- | --- |
| `API_PORT` | `9090` | Port on your computer that maps to the API. Read by Docker Compose from `.env` |
| `HTTP_ADDR` | `:8080` | Listen address inside the container or process (leave as is with Docker) |
| `DATABASE_URL` | none (required) | PostgreSQL connection string |
| `REDIS_ADDR` | `localhost:6379` | Redis address |
| `REDIS_PASSWORD` | empty | Redis password (set in production) |
| `JWT_SECRET` | none (required) | At least 32 characters |
| `ACCESS_TOKEN_TTL` | `15m` | Access token lifetime |
| `REFRESH_TOKEN_TTL` | `168h` | Refresh token lifetime (7 days) |
| `YOUTUBE_API_KEY` | empty | Required unless `YOUTUBE_MOCK=true` |
| `YOUTUBE_MOCK` | `false` | Serve fake videos, no YouTube calls |
| `YOUTUBE_DAILY_QUOTA` | `10000` | Daily quota units. The guard stops at 90 percent |
| `YOUTUBE_REGION` | `IN` | Region code for searches |
| `YOUTUBE_LANGUAGE` | `en` | Relevance language for searches |
| `ALLOWED_ORIGINS` | empty | Comma separated CORS origins, for example the frontend's `http://127.0.0.1:5500` (empty means no CORS) |
| `RATE_LIMIT_USER_RPM` | `60` | Requests per minute per user |
| `RATE_LIMIT_AUTH_RPM` | `10` | Register, login and refresh requests per minute per IP |

Region and language are fixed for all requests. If you change them, flush the Redis keyword cache (`docker compose exec redis redis-cli flushall`).

After editing `.env`, apply it with `docker compose up -d --force-recreate api`.

## Security

| Area | What is implemented |
| --- | --- |
| Passwords | Argon2id, 10 to 128 characters, concurrent hashing capped |
| Access tokens | JWT HS256, 15 minutes, algorithm checked explicitly, logout denylist in Redis |
| Refresh tokens | Random 256 bit values stored only as SHA-256 hashes, rotated on every use, reuse revokes the whole login family |
| Rate limiting | Sliding window in Redis (atomic Lua script). Per IP before auth, per user after auth |
| Lockout | 5 failed logins per email in 15 minutes, answered like a wrong password |
| Input | Keyword whitelist regex, 1 MB body limit, unknown JSON fields rejected |
| SQL | Parameterised queries only |
| HTTP | Security headers, CORS allowlist, server timeouts, graceful shutdown, non-root container |
| Errors | Generic messages to clients, details in logs only, API key stripped from upstream errors |
| Enumeration | Login errors are identical. Registration returns 409 for a duplicate email, an accepted v1 trade-off because there is no email verification |

If Redis is down: login and register return 503 (brute force limits cannot be enforced), the logout denylist fails open (exposure is capped at 15 minutes), and recommendations use a per-instance limiter and serve from Postgres without calling YouTube.

## Project structure

```
video-recs/
  cmd/api/main.go              entry point, wiring, graceful shutdown
  internal/
    config/                    environment loading and validation
    model/                     shared types
    auth/                      Argon2id hashing, JWT and refresh tokens
    store/                     PostgreSQL access (pgx)
    youtube/                   YouTube client, mock provider, quota costs
    recommend/                 keyword validation, ranking, caching, quota guard
    api/                       router, handlers, middleware, rate limiter
  web/index.html               single-file frontend
  scripts/security-test.ps1    automated security checks (PowerShell)
  migrations/001_init.sql      schema (runs on first Postgres start)
  Dockerfile
  docker-compose.yml           api, postgres, redis
  .env.example
```

## Development and testing

Run the unit tests (no Docker needed):

```bash
go test ./...
go vet ./...
```

Run the security checks against a running API (it creates a test user and prints PASS or FAIL for each check):

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\security-test.ps1 -Base http://127.0.0.1:9090/api/v1
```

It checks authentication, tampered and unsigned tokens, input validation, refresh token reuse, logout, login lockout, rate limits, security headers, and that passwords and refresh tokens are stored only as hashes.

Run the API outside Docker with only Postgres and Redis in containers:

```bash
docker compose up -d postgres redis
```

Then in PowerShell, from the project root, load `.env` and start the API:

```powershell
Get-Content .env | ForEach-Object {
  if ($_ -match '^\s*([^#=]+)=(.*)$') { [Environment]::SetEnvironmentVariable($matches[1].Trim(), $matches[2].Trim()) }
}
go run ./cmd/api
```

On bash: `set -a; source .env; set +a; go run ./cmd/api`.

Note that `go run` does not read `.env` by itself, and the database port on your computer is set in `docker-compose.yml`. If you run Go outside Docker, make sure `DATABASE_URL` uses the port that Compose publishes for PostgreSQL.

Inspect the database:

```bash
docker compose exec postgres psql -U recs -d recs -c "select email, created_at from users;"
```

## Troubleshooting

| Problem | Fix |
| --- | --- |
| `curl -X` fails in PowerShell | `curl` is an alias for `Invoke-WebRequest`. Use `Invoke-RestMethod` as shown above, or call `curl.exe` |
| Health check returns an HTML `404 Not Found` page, or "connection closed" | Another program owns the port. Check with `netstat -ano \| findstr :9090`, then set a different `API_PORT` in `.env` and run `docker compose up -d` |
| Web page says "Cannot reach the API" | The **API address** in the form must match your port, for example `http://127.0.0.1:9090`. Check the port with `docker compose ps`, and make sure the page's address is in `ALLOWED_ORIGINS` |
| `go run` says `DATABASE_URL is required` | `go run` does not read `.env`. Use `docker compose up --build`, or load `.env` first (see Development and testing) and run `go run ./cmd/api` from the project root |
| `docker compose up` fails at `go.sum` | Run `go mod tidy` and commit `go.mod` and `go.sum` |
| API exits with `JWT_SECRET must be at least 32 characters` | Set `JWT_SECRET` in `.env` |
| API exits with `YOUTUBE_API_KEY is required` | Set `YOUTUBE_MOCK=true` or provide a key |
| Tables do not exist | The migration only runs on an empty data volume. Run `docker compose down -v` and start again |
| `503 NO_DATA` | YouTube failed or the quota guard blocked it, and nothing is stored for those keywords. Check `docker compose logs api` |
| `429` on login | More than 10 auth requests per minute from your IP. Wait one minute |

## Production checklist

- Terminate TLS at a reverse proxy (Caddy or Nginx) and serve HTTPS only.
- Change the Postgres password, set a Redis password, use `sslmode=require` for Postgres.
- Store secrets in a secrets manager or environment, never in git.
- Restrict the YouTube API key by API and server IP.
- Set `ALLOWED_ORIGINS` to your frontend origin.
- Behind a proxy, add trusted proxy handling in `clientIP` (`internal/api/middleware.go`) so rate limits use the real client IP.
- Run several API instances behind a load balancer (the API is stateless).
- Add backups for Postgres and log shipping.

## Roadmap

Deferred from v1:

- Like and dislike feedback, and a penalty for recently seen videos.
- Region and language request parameters with filter-aware cache keys.
- Stale cache tiers, per-user YouTube search caps, cross-instance Redis locks.
- Metrics endpoint and quota alerts.
- Personalised ranking, OAuth login, admin role.