# Tersewire

**Pure reverse-chronological microblogging. X architecture without the algorithm, monetization, blue checks, analytics dashboards, or bio links.**

Tersewire (`github.com/theesfeld/tersewire`) is a 100% self-hosted microblogging engine modeled after the real core infrastructure of Twitter/X—64-bit Snowflake IDs, Gizmoduck user service, Tweetypie post hydration, Flock directed social graph, hybrid push/pull Timeline Service, Redis write-behind view buffering, and Earlybird real-time search—stripped of every ranking model, ad mixer, AI drawer, verification badge, and external SaaS dependency.

One Go binary, one static React SPA, PostgreSQL 16, and Redis 7. Nothing phones home.

---

## Non-Negotiable Rules

| Rule | Guarantee | Enforcement |
|---|---|---|
| **Reverse-Chronological Only** | Every feed, search result, profile tab, and notification inbox is ordered strictly by `Snowflake ID DESC` (thread replies: `id ASC`). Zero "For You" tabs, zero ranking weights, zero ML scoring. | `internal/timeline`, `internal/earlybird`, `internal/notifications` |
| **256-Grapheme Limit** | Posts are capped at 256 NFC-normalized Unicode grapheme clusters by default (`POST_MAX_CHARS=256`). Emojis and CJK scripts count fairly; no essay walls or "Show more" traps. | `internal/tweetypie` + `rivo/uniseg`, `web/src/lib/text.ts` |
| **Zero Links in Bios** | Profiles have no `website`/`url` column. Any URL, scheme, `www.`, punycode, IPv4, bare domain, or homoglyph/obfuscated domain in a bio returns HTTP `422 BIO_LINKS_FORBIDDEN`. | `migrations/001_initial.sql`, `internal/gizmoduck/bio.go`, `internal/gateway/users.go` |
| **Zero Monetization, Ads, or AI** | No ads, no promoted posts, no subscriptions, no payouts, no tips, no Grok, no AI summaries, no dwell/click telemetry. | Excluded by architecture (see [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)) |
| **Zero Badges or Checkmarks** | No `verified`, `blue_verified`, `badge`, or `premium` fields in the schema, API, or UI. Every account is equal. | `migrations/001_initial.sql`, `internal/model/model.go` |
| **Plain Read-Only Counters** | Posts display plain engagement counts and a deduplicated 24h `view_count`. Zero reach graphs, zero creator dashboards, zero algorithmic feedback loops. | `internal/engagement/views.go`, `internal/model/model.go` |
| **100% Self-Hosted** | Zero external CDNs, zero external font fetches, zero third-party avatar hosts, zero external SaaS. System font stack, local disk media (`./data/media`), embedded SQL migrations. | `Dockerfile`, `internal/media`, `internal/gateway/spa.go` |

---

## Architecture Overview

Tersewire runs as a modular Go 1.24 monolith (`cmd/tersewire`) with strict internal package boundaries mirroring Twitter/X's real non-algorithmic services, paired with a React 19 + TypeScript + Vite 6 + Tailwind CSS v4 SPA (`web/`) served directly from the Go binary.

```text
+------------------------------------------------------------------------------+
|  Browser SPA (React 19 + TS + Zustand + @tanstack/react-virtual + Tailwind)  |
|  Normalized entity store | Optimistic actions | IntersectionObserver views   |
+---------------------+-------------------------------+------------------------+
                      | REST /api/v1/*  &  /graphql   | SSE /api/v1/stream
                      v                               v
+------------------------------------------------------------------------------+
|  internal/gateway  (API Gateway + Zero-Dep /graphql BFF + SSE Hub + SPA)     |
|  chi router | 64-shard token-bucket limiter | pooled gzip | security headers |
+--+-------+--------+--------+---------+---------+----------+---------+--------+
   |       |        |        |         |         |          |         |
   v       v        v        v         v         v          v         v
+------+ +-----+ +------+ +------+ +-------+ +-------+ +--------+ +-------+
|Gizmo-| |Flock| |Tweety| |Time- | |Engage-| |Early- | | Media  | |Notifi-|
| duck | |     | | pie  | | line | | ment  | | bird  | |        | |cations|
|      | |     | |      | | (TLS)| |       | |       | |        | |       |
|Users | |Graph| |Posts | |Hybrid| |Likes  | |Search | |EXIF    | |Chrono |
|Argon2| |Edges| |Batch | |Push/ | |Reposts| |tsvec  | |strip   | |inbox  |
|No-URL| |Block| |Hydra-| |Pull  | |Views  | |pg_trgm| |Local   | |SSE    |
|bio   | |Mute | |tor   | |800 Z | |Lua WB | |Tags   | |disk    | |push   |
+--+---+ +--+--+ +--+---+ +--+---+ +---+---+ +---+---+ +---+----+ +---+---+
   |        |       |        |         |         |         |          |
   +--------+-------+--------+----+----+---------+---------+----------+
                                  |
              +-------------------+-------------------+
              |                   |                   |
              v                   v                   v
     +-----------------+  +---------------+   +---------------+
     |  PostgreSQL 16  |  |    Redis 7    |   |  Local Disk   |
     |  pgxpool (50)   |  | go-redis(100) |   | ./data/media  |
     |  12 tables +    |  | ZSETs (800),  |   | Content-keyed |
     |  GIN tsvector + |  | MGET caches,  |   | immutable PNG |
     |  pg_trgm        |  | views:dirty,  |   | JPG/WebP/GIF  |
     |                 |  | Pub/Sub SSE   |   |               |
     +-----------------+  +---------------+   +---------------+
                                  ^
                                  |
                        +-------------------+
                        | internal/snowflake|
                        | 64-bit ID (0 alloc|
                        | 41|5|5|12 bits)   |
                        +-------------------+
```

### Twitter/X Subsystem Mapping

| Twitter/X Subsystem | Tersewire Package | Responsibility |
|---|---|---|
| **Snowflake** | `internal/snowflake` | 64-bit time-ordered IDs (`Twepoch=1288834974657`, 41/5/5/12 bits), zero-allocation, clock-rollback safe, serialized as JSON strings. |
| **Gizmoduck** | `internal/gizmoduck` | Users, Argon2id password auth, opaque SHA-256 sessions, Redis `user:{id}` cache, strict NFKC + homoglyph bio-link blocker. |
| **Tweetypie** | `internal/tweetypie` | Post CRUD (original, reply, repost, quote, soft-delete), `@mention`/`#hashtag`/URL entity extraction, O(1) batch `MGET` + `ANY($1)` hydrator. |
| **FlockDB** | `internal/flock` | Directed adjacency lists (`FOLLOW`, `BLOCK`, `MUTE`), forward/backward indexes, deadlock-free pair locking, atomic mutual unfollow on block. |
| **Timeline Service (TLS)** | `internal/timeline` | Pure reverse-chronological feeds. 16-worker async push fan-out in 500-follower Redis pipelines (`<= 800` IDs) + celebrity pull-merge (`>= FANOUT_CELEBRITY_THRESHOLD`). |
| **Engagement / Counters** | `internal/engagement` | Transactional likes, reposts, bookmarks, and atomic Lua deduplicated write-behind view counter flushed to Postgres every 2s via bulk `unnest`. |
| **Earlybird** | `internal/earlybird` | Real-time full-text search (`tsvector` GIN + `pg_trgm` + hashtag/mention posting lists) supporting `from:`, `#tag`, `@mention`, `"phrase"`, and 24h raw active tags. |
| **Media Service** | `internal/media` | Multipart upload (max 4/post, 10 MiB, JPEG/PNG/WebP/GIF), magic-byte + dimension validation, JPEG/PNG EXIF stripping, immutable local disk serving. |
| **Notifications** | `internal/notifications` | Strictly chronological inbox (`REPLY`, `REPOST`, `QUOTE`, `LIKE`, `MENTION`, `FOLLOW`), block/mute suppression, live SSE delivery. |
| **API Gateway / BFF** | `internal/gateway` | Typed REST `/api/v1/*`, zero-dependency `/graphql` BFF, Redis Pub/Sub SSE hub (`/api/v1/stream`), 64-shard rate limiter, static SPA server. |

For deep engineering internals, read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/API_CONTRACT.md](docs/API_CONTRACT.md).

---

## Quickstart

### Prerequisites

- **Docker** & **Docker Compose** (for PostgreSQL 16 and Redis 7, or full containerized run)
- **Go 1.24+** and **Node.js 22+ / pnpm** (for local native builds)

### Local Development

1. **Start PostgreSQL 16 and Redis 7:**

   ```bash
   docker compose up -d postgres redis
   ```

   *(Optional: copy `.env.example` to `.env` or export environment variables to override defaults.)*

2. **Seed the chronological demo dataset (idempotent; generates 24 local PNG assets, 8 accounts, 32 posts, threads, quotes, reposts, and notifications):**

   ```bash
   make seed
   ```

   To wipe existing data and reseed from scratch:

   ```bash
   go run ./cmd/seed --reset
   ```

3. **Build and run Tersewire:**

   Production-style single binary serving both API and built SPA on `http://localhost:8080`:

   ```bash
   make build && ./bin/tersewire
   ```

   Or run the Go backend in dev mode (after `make build-web`, or alongside `cd web && pnpm run dev` for Vite HMR):

   ```bash
   make dev
   ```

4. **Full Docker Production Build (PostgreSQL 16 + Redis 7 + Multi-Stage App Container):**

   ```bash
   docker compose --profile app up --build
   ```

   The multi-stage `Dockerfile` builds the Vite SPA with Node 22, compiles a static `CGO_ENABLED=0` Go binary, and runs as a non-root `tersewire` user on `alpine:3.21` at `http://localhost:8080`.

### Demo Accounts

All seeded accounts share the password **`tersewire-demo`** (login with either handle or email):

| Handle | Display Name | Notes |
|---|---|---|
| `@ada` | Ada Lovelace | Follows 6 accounts (leaves `@ren` unfollowed so **Following** and **Latest** differ) |
| `@linus` | Linus Lindqvist | Systems & profiling posts |
| `@karen` | Karen Okafor | PostgreSQL internals & query planner posts |
| `@diego` | Diego Morales | Typography & editorial grid posts |
| `@maya` | Maya Chen | Transit & chronological feed posts |

Additional seeded accounts (same password `tersewire-demo`): `@samir`, `@claire`, and `@ren`.

---

## Keyboard Shortcuts

Press `?` anywhere outside an input field to open the built-in shortcuts modal.

### Navigation

| Key | Action |
|---|---|
| `j` / `k` | Focus next / previous post |
| `Enter` or `o` | Open focused post thread |
| `/` | Focus search input |
| `.` | Load pending new posts & scroll to top |
| `g` then `h` | Go to Home |
| `g` then `e` | Go to Explore |
| `g` then `n` | Go to Notifications |
| `g` then `b` | Go to Bookmarks |
| `g` then `p` | Go to Profile |

### Actions & Composer

| Key | Action |
|---|---|
| `l` | Like / unlike focused post |
| `t` | Repost / undo repost on focused post |
| `r` | Reply to focused post |
| `b` | Bookmark / unbookmark focused post |
| `n` | Open new post composer |
| `Cmd/Ctrl` + `Enter` | Submit active post or reply |
| `Esc` | Close topmost modal/lightbox or blur active input |
| `?` | Toggle keyboard shortcuts modal |

---

## Configuration

All settings are loaded from environment variables via `internal/config/config.go` (see `.env.example`):

| Variable | Default | Constraints / Description |
|---|---|---|
| `PORT` | `8080` | TCP port (`1..65535`) |
| `DATABASE_URL` | `postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable` | PostgreSQL 16 connection string |
| `REDIS_URL` | `redis://localhost:6379/0` | Redis 7 connection URL |
| `POST_MAX_CHARS` | `256` | Max NFC grapheme clusters per post (`1..4096`) |
| `MAX_MEDIA_PER_POST` | `4` | Max image attachments per post (`1..4`) |
| `FANOUT_CELEBRITY_THRESHOLD` | `500` | Follower count (`>= 1`) switching from push fan-out to pull-merge |
| `MEDIA_DIR` | `./data/media` | Local directory for uploaded and generated media |
| `STATIC_DIR` | `./web/dist` | Directory containing built Vite SPA assets |
| `COOKIE_SECURE` | `false` | Set `true` behind TLS to mark `tersewire_session` cookie `Secure` |
| `SESSION_TTL` | `720h` | Opaque session lifetime (positive Go duration, default 30 days) |
| `DATACENTER_ID` | `0` | Snowflake datacenter bits (`0..31`) |
| `WORKER_ID` | `0` | Snowflake worker bits (`0..31`) |
| `RATE_LIMIT_RPS` | `100` | Sustained per-user / per-IP token-bucket rate limit (`> 0`) |
| `TRUST_PROXY` | `false` | Set `true` only behind a trusted reverse proxy to honor `X-Forwarded-For` / `X-Real-IP` |

---

## Testing & Benchmarks

Requires live PostgreSQL 16 and Redis 7 (`docker compose up -d postgres redis`):

```bash
# Run full Go unit + live integration test suite with race detector
make test
# Equivalent: go test -race -count=1 ./...

# Benchmark 64-bit Snowflake ID generator (0 B/op, 0 allocs/op)
make bench
# Equivalent: go test -race -bench=. -benchmem ./internal/snowflake/...

# Static analysis & TypeScript check
make lint

# Full frontend verification (typecheck, ESLint, production Vite bundle)
cd web && pnpm run typecheck && pnpm run lint && pnpm run build
```

---

## Documentation & License

- [Architecture Deep Dive](docs/ARCHITECTURE.md) — subsystem mapping, concurrency & scaling design, security defense-in-depth
- [API Contract](docs/API_CONTRACT.md) — REST `/api/v1/*`, GraphQL `/graphql`, SSE `/api/v1/stream`, error codes
- [Contributing Guide](CONTRIBUTING.md) — development workflow and non-negotiable PR guardrails
- Licensed under the [MIT License](LICENSE).
