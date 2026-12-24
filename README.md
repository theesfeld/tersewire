# Tersewire

**Pure reverse-chronological microblogging. X architecture without the algorithm, monetization, blue checks, analytics dashboards, or bio links.**

Tersewire (`github.com/theesfeld/tersewire`) is a 100% self-hosted microblogging engine modeled after the real core infrastructure of Twitter/X—64-bit Snowflake IDs, Gizmoduck user service, Tweetypie post hydration, Flock directed social graph, hybrid push/pull Timeline Service, Redis write-behind view buffering, and Earlybird real-time search—stripped of every ranking model, ad mixer, AI drawer, verification badge, and external SaaS dependency.

One self-contained Go binary with an embedded React SPA, self-managed private PostgreSQL + in-process Redis cache (or optional external PostgreSQL 16 + Redis 7), and a guided first-run `/setup` wizard. Nothing phones home.

---

## Non-Negotiable Rules

| Rule | Guarantee | Enforcement |
|---|---|---|
| **Reverse-Chronological Only** | Every feed, search result, profile tab, and notification inbox is ordered strictly by `Snowflake ID DESC` (thread replies: `id ASC`). Zero "For You" tabs, zero ranking weights, zero ML scoring. | `internal/timeline`, `internal/earlybird`, `internal/notifications` |
| **256-Grapheme Limit** | Posts are capped at 256 NFC-normalized Unicode grapheme clusters by default (configurable `64..512` live via `/setup` or `/admin`). Emojis and CJK scripts count fairly; no essay walls or "Show more" traps. | `internal/tweetypie` + `rivo/uniseg`, `web/src/lib/text.ts` |
| **Zero Links in Bios** | Profiles have no `website`/`url` column. Any URL, scheme, `www.`, punycode, IPv4, bare domain, or homoglyph/obfuscated domain in a bio returns HTTP `422 BIO_LINKS_FORBIDDEN`. | `migrations/001_initial.sql`, `internal/gizmoduck/bio.go`, `internal/gateway/users.go` |
| **Zero Monetization, Ads, or AI** | No ads, no promoted posts, no subscriptions, no payouts, no tips, no Grok, no AI summaries, no dwell/click telemetry. | Excluded by architecture (see [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)) |
| **Zero Badges or Checkmarks** | No `verified`, `blue_verified`, `badge`, or `premium` fields in the schema, API, or UI. Superadmin authorization is strictly internal and never rendered as a public badge. | `migrations/001_initial.sql`, `internal/model/model.go` |
| **Plain Read-Only Counters** | Posts display plain engagement counts and a deduplicated 24h `view_count`. Zero reach graphs, zero creator dashboards, zero algorithmic feedback loops. | `internal/engagement/views.go`, `internal/model/model.go` |
| **100% Self-Hosted** | Zero external CDNs, zero external font fetches, zero third-party avatar hosts, zero external SaaS. System font stack, local disk media (`./data/media`), embedded SQL migrations, embedded SPA. | `Dockerfile`, `internal/media`, `internal/selfhost`, `internal/gateway/spa.go` |

---

## Quickstart

Pick whichever drop-in deployment fits your server or workstation. On first boot, Tersewire generates a one-time setup token and walks you through creating your superadmin account, domain/subdomain settings, post character limit, and optional starter timeline at **`/setup`**.

### 1. One-Command Linux Drop-In Install (Recommended for VPS / Bare Metal)

```bash
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh
```

Or bind directly to your bare domain or subdomain with built-in automatic HTTPS:

```bash
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh -s -- --domain wire.example.com --auto-tls
```

- Installs a single self-contained binary (`/usr/local/bin/tersewire`) with the React SPA embedded inside
- Bootstraps an isolated, self-managed private PostgreSQL cluster in `/var/lib/tersewire/postgres` + in-process Redis cache (does not disturb any existing system Postgres)
- Registers a hardened `systemd` unit (`tersewire.service`), waits for `/api/v1/health`, and prints your one-time `/setup?token=...` link
- Supports `--port`, `--domain`, `--auto-tls`, `--data-dir`, `--no-systemd`, and `--uninstall` (and includes ready-made `deploy/nginx.conf.example` and `deploy/Caddyfile.example` reverse-proxy templates, also generated live in `/admin` -> **Deployment**)

### 2. One-Command Docker Drop-In

```bash
docker compose up -d
```

Then open **`http://<host>:8080/setup`** (grab the one-time setup token from `docker compose logs tersewire` or `/data/setup-token`). Zero `.env` editing required — `tersewire`, PostgreSQL 16, and Redis 7 boot together with healthchecks and persistent named volumes.

### 3. Zero-Config Single Binary (Local / Portable)

```bash
make build && ./bin/tersewire
```

With `DATABASE_URL` and `REDIS_URL` unset, `./bin/tersewire` automatically starts a private local PostgreSQL cluster inside `./data/postgres`, an in-process pure-Go Redis engine, and serves the embedded Web UI on **`http://localhost:8080/setup`**.

---

### Local Development (External Postgres/Redis + Seed + Hot Reload)

1. **Start PostgreSQL 16 and Redis 7:**

   ```bash
   docker compose up -d postgres redis
   ```

   *(Optional: copy `.env.example` to `.env` or export environment variables to override defaults.)*

2. **Seed the chronological demo dataset (idempotent; generates 24 local PNG assets, 8 accounts with `@ada` as superadmin, 32 posts, threads, quotes, reposts, and notifications, and marks setup completed):**

   ```bash
   make seed
   ```

   To wipe existing data and reseed from scratch:

   ```bash
   go run ./cmd/seed --reset
   ```

3. **Run backend + Vite HMR:**

   ```bash
   make dev
   # In a second terminal:
   cd web && pnpm run dev
   ```

### Demo Accounts

All seeded accounts (whether created via `make seed` or the `/setup` starter timeline toggle) share the password **`tersewire-demo`** (login with either handle or email):

| Handle | Display Name | Notes |
|---|---|---|
| `@ada` | Ada Lovelace | Follows 6 accounts (leaves `@ren` unfollowed so **Following** and **Latest** differ) |
| `@linus` | Linus Lindqvist | Systems & profiling posts |
| `@karen` | Karen Okafor | PostgreSQL internals & query planner posts |
| `@diego` | Diego Morales | Typography & editorial grid posts |
| `@maya` | Maya Chen | Transit & chronological feed posts |

Additional seeded accounts (same password `tersewire-demo`): `@samir`, `@claire`, and `@ren`.

---

## Architecture Overview

Tersewire runs as a modular Go 1.24 monolith (`cmd/tersewire`) with strict internal package boundaries mirroring Twitter/X's real non-algorithmic services, paired with a React 19 + TypeScript + Vite 6 + Tailwind CSS v4 SPA (`web/`) served directly from the Go binary.

```text
+------------------------------------------------------------------------------+
|  Browser SPA (React 19 + TS + Zustand + @tanstack/react-virtual + Tailwind)  |
|  Normalized entity store | Guided /setup wizard | Operational /admin console |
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
     | Embedded or Ext |  | In-Proc or Ext|   | ./data/media  |
     |  pgxpool (50)   |  | ZSETs (800),  |   | Content-keyed |
     |  GIN tsvector + |  | MGET caches,  |   | immutable PNG |
     |  pg_trgm        |  | views:dirty,  |   | JPG/WebP/GIF  |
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
| **Instance & Self-Host** | `internal/instance`, `internal/selfhost` | Guided `/setup` wizard, live runtime settings, invite codes, superadmin account moderation, embedded PostgreSQL/Redis, and automatic ACME TLS. |
| **API Gateway / BFF** | `internal/gateway` | Typed REST `/api/v1/*`, zero-dependency `/graphql` BFF, Redis Pub/Sub SSE hub (`/api/v1/stream`), 64-shard rate limiter, embedded/disk static SPA server. |

For deep engineering internals, read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/API_CONTRACT.md](docs/API_CONTRACT.md).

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

All settings are loaded from environment variables via `internal/config/config.go` (see `.env.example`). Most instance rules (`instance_name`, `public_domain`, `public_url`, `max_post_chars`, `registration_mode`, `trust_proxy`) can also be edited live from `/setup` or `/admin`:

| Variable | Default | Constraints / Description |
|---|---|---|
| `PORT` | `8080` | TCP port (`1..65535`) |
| `DATA_DIR` | `./data` | Local root for embedded PostgreSQL (`postgres/`), media (`media/`), ACME certs (`certs/`), and one-time `setup-token` |
| `DATABASE_URL` | `""` *(embedded)* | Optional external PostgreSQL 16 DSN; when empty, Tersewire runs a private self-managed PostgreSQL cluster in `$DATA_DIR/postgres` |
| `REDIS_URL` | `""` *(embedded)* | Optional external Redis 7 URL; when empty, Tersewire runs an embedded in-process Redis engine |
| `PUBLIC_DOMAIN` | `""` | Bare domain or subdomain (e.g. `tersewire.com` or `wire.example.com`) |
| `PUBLIC_URL` | `""` | Canonical public URL (e.g. `https://wire.example.com`) |
| `BASE_PATH` | `""` | Optional reverse-proxy subpath prefix (e.g. `/wire`) |
| `AUTO_TLS` | `false` | Set `true` with `PUBLIC_DOMAIN` for built-in ACME HTTPS on `:443` + `:80` |
| `TERSEWIRE_SETUP_TOKEN` | `""` *(auto-generated)* | Optional fixed one-time `/setup` token; otherwise generated and saved to `$DATA_DIR/setup-token` |
| `POST_MAX_CHARS` | `256` | Default max NFC grapheme clusters per post (`64..512`, hot-reloadable in `/admin`) |
| `MAX_MEDIA_PER_POST` | `4` | Max image attachments per post (`1..4`) |
| `FANOUT_CELEBRITY_THRESHOLD` | `500` | Follower count (`>= 1`) switching from push fan-out to pull-merge |
| `MEDIA_DIR` | `$DATA_DIR/media` | Local directory for uploaded and generated media |
| `STATIC_DIR` | `./web/dist` | Optional disk SPA directory (falls back to embedded SPA when built with `-tags embedweb`) |
| `COOKIE_SECURE` | `false` | Force `Secure` cookie flag (also auto-enabled over HTTPS / `X-Forwarded-Proto: https`) |
| `SESSION_TTL` | `720h` | Opaque session lifetime (positive Go duration, default 30 days) |
| `DATACENTER_ID` | `0` | Snowflake datacenter bits (`0..31`) |
| `WORKER_ID` | `0` | Snowflake worker bits (`0..31`) |
| `RATE_LIMIT_RPS` | `100` | Sustained per-user / per-IP token-bucket rate limit (`> 0`) |
| `TRUST_PROXY` | `false` | Set `true` behind nginx/Caddy (or toggle live in `/setup` / `/admin`) to honor `X-Forwarded-*` headers |
| `ACCESS_LOG` | `false` | Emit concise HTTP request access logs to stdout |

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
