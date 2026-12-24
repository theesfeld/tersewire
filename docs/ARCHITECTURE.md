# Tersewire Architecture

Tersewire is engineered as a modular Go 1.24 monolith backed by PostgreSQL 16, Redis 7, and local disk storage, serving a normalized React 19 single-page application. Its internal package layout mirrors the proven, non-algorithmic core of Twitter/X while deliberately omitting every ranking, monetization, verification, and external SaaS subsystem.

---

## 1. Twitter/X to Tersewire Subsystem Mapping

Every domain boundary inside `internal/` maps 1:1 to a real core Twitter/X service, connected through narrow Go consumer interfaces in `internal/app/app.go` to prevent circular dependencies and keep each subsystem independently testable.

| Twitter/X Service | Tersewire Package | Primary Files | Storage & Cache Backing |
|---|---|---|---|
| **Snowflake** | `internal/snowflake` | `snowflake.go` | In-process mutex-guarded 64-bit generator |
| **Gizmoduck** (Users & Auth) | `internal/gizmoduck` | `service.go`, `auth.go`, `bio.go` | PG `users`, `sessions`; Redis `user:{id}`, `user:handle:{lower}`, `sess:{sha256}` |
| **Tweetypie** (Posts & Hydration) | `internal/tweetypie` | `service.go`, `hydrator.go`, `entities.go` | PG `posts`, `post_hashtags`, `post_mentions`, `post_media`; Redis `post:{id}` |
| **FlockDB** (Social Graph) | `internal/flock` | `service.go` | PG `flock_edges`; Redis `flock:following:{uid}`, `flock:followers:{uid}`, `flock:excluded:{uid}` |
| **Timeline Service (TLS)** | `internal/timeline` | `service.go`, `fanout.go` | Redis `timeline:home:{uid}`, `timeline:user:{uid}`, `timeline:global` + PG fallback |
| **Engagement / Counters** | `internal/engagement` | `service.go`, `views.go` | PG `likes`, `bookmarks`, `posts.*_count`; Redis `view:dedup:*`, `views:dirty` |
| **Earlybird** (Real-Time Search) | `internal/earlybird` | `service.go`, `parser.go` | PG `posts.search_tsv` (GIN), `pg_trgm` GIN on `users`, `post_hashtags`, `post_mentions` |
| **Media Service** | `internal/media` | `service.go` | PG `media`, `post_media`; local disk `./data/media/{snowflake}.{ext}` |
| **Notifications** | `internal/notifications` | `service.go` | PG `notifications`; Redis Pub/Sub `sse:user:{uid}` |
| **API Gateway / Web BFF** | `internal/gateway` | `server.go`, `graphql.go`, `stream.go`, `spa.go` | `chi` HTTP router, `/api/v1/*`, `/graphql`, `/api/v1/stream`, `/media/*`, `web/dist` |
| **Twitter Lite Web Client** | `web/src/` | `store/useAppStore.ts`, `api/stream.ts`, `hooks/` | React 19, Zustand normalized entity store, `@tanstack/react-virtual`, Tailwind v4 |

Supporting foundation packages:
- `internal/config`: Strict, validated environment variable loader (`internal/config/config.go`).
- `internal/storage`: Tuned `pgxpool.Pool`, `go-redis` client, and advisory-locked embedded SQL migrations (`migrations/embed.go`, `migrations/001_initial.sql`).
- `internal/model`: Single source of truth for domain structs, JSON string Snowflake serialization, `AppError`, `CursorPage[T]`, `ThreadResponse`, and `TimelineEvent`.
- `internal/app`: Dependency wiring (`app.New`), background worker lifecycle, and graceful drain order (`timeline.Close()` -> final `engagement.FlushViews` -> Redis close -> Postgres close).

---

## 2. Explicitly Excluded Subsystems

Tersewire rejects algorithmic manipulation, pay-to-play status, surveillance telemetry, and product bloat at the architectural level. None of the following Twitter/X subsystems exist in this repository:

### Algorithmic Ranking & Recommendation Pipelines
- `home-mixer`, `product-mixer`, `cr-mixer`, `tweet-mixer`
- `heavy-ranker`, `light-ranker`, `phoenix`, `phoenix-rankall`, `thunder`, `vm-ranker`, `xai-value-model`, `timelineranker`
- `simclusters`, `twhin`, `real-graph`, `tweepcred`, `user-cred-v2`
- `GraphJet` / `user-tweet-entity-graph`, `follow-recommendations-service`
- Algorithmic recommended push (`pushservice`)
- Behavioral dwell/click/negative-signal telemetry (`unified-user-actions`, `user-signal-service`)

### AI, Monetization, Status Tiers & Bloat
- **AI / Grok**: `grox`, AI drawers, "Explain this post", AI thread summaries.
- **Monetization & Ads**: Ad Mixer, Ad Server, Promoted Posts, X Money, Payments, Creator Subscriptions, Payouts, Tips.
- **Status Badges & Paywalls**: Blue/Gold/Grey checkmarks, Verified Organizations, Premium tiers, paid reply boosting.
- **Analytics & Secondary Surfaces**: View/Reach Analytics Dashboards, Creator Studio, Radar, Pro tools, Jobs, Communities.
- **Bio Link Spam**: Profile `website`/`url` fields and clickable or bare links inside user bios.

---

## 3. Concurrency & Million-Action Scaling Architecture

Tersewire is built to sustain high concurrency on modest self-hosted hardware by keeping hot paths in memory/Redis, batching every database interaction, and bounding every pool, queue, and cache.

### 3.1 Zero-Allocation 64-Bit Snowflake IDs (`internal/snowflake`)

`snowflake.Generator` implements Twitter's exact 64-bit signed-positive bit layout:

```text
 0 | 41 bits: ms since Twepoch (1288834974657) | 5 bits: DC | 5 bits: Worker | 12 bits: Sequence
```

- **Throughput**: Up to 4,096 IDs/ms per `(datacenter_id, worker_id)` pair (4.096M IDs/sec per node) across up to 1,024 nodes (`0..31` x `0..31`).
- **Zero Heap Allocations**: Verified via `go test -race -bench=. -benchmem ./internal/snowflake/...` (`0 B/op`, `0 allocs/op`).
- **Clock Rollback Protection**: Spins gently for small NTP backward jitter (`<= 5ms`) and fails fast with `ErrClockMovedBackwards` on larger rollbacks to guarantee strict monotonicity.
- **Native Reverse-Chronological Ordering**: Because timestamps occupy the high bits, `ORDER BY id DESC` is strictly chronological with zero secondary sort keys.
- **JavaScript Precision Safety**: Every `int64` Snowflake ID is serialized as a base-10 JSON string (`"1871520193847193600"`) in REST, GraphQL, and SSE payloads so browsers never lose precision past IEEE-754's `2^53 - 1` (`Number.MAX_SAFE_INTEGER`).

### 3.2 Storage & Connection Pool Tuning (`internal/storage`, `docker-compose.yml`)

- **PostgreSQL 16 (`pgxpool`)**:
  - `MaxConns=50`, `MinConns=5`, `MaxConnLifetime=30m`, `MaxConnIdleTime=5m`, `HealthCheckPeriod=30s`.
  - `DefaultQueryExecMode = pgx.QueryExecModeCacheStatement` eliminates repeated parse/bind overhead on hot prepared queries.
  - Container tuned with `max_connections=300`, `shared_buffers=256MB`, `effective_cache_size=768MB`, `work_mem=4MB`, `maintenance_work_mem=64MB`, `wal_buffers=16MB`, `checkpoint_completion_target=0.9`, `random_page_cost=1.1`, `effective_io_concurrency=200`.
  - Embedded SQL migrations run idempotently on boot under a PostgreSQL session advisory lock (`pg_advisory_lock`).
- **Redis 7 (`go-redis/v9`)**:
  - `PoolSize=100`, `MinIdleConns=10`, `DialTimeout=5s`, `ReadTimeout=3s`, `WriteTimeout=3s`, `PoolTimeout=4s`.
  - Container configured with `maxmemory 512mb`, `allkeys-lru` eviction, AOF persistence (`--appendonly yes`), and `--tcp-backlog 511`.

### 3.3 Hybrid Timeline Fan-Out & Celebrity Pull-Merge (`internal/timeline`)

Tersewire combines **Fan-Out-on-Write** for regular accounts with **Fan-Out-on-Read** for high-follower ("celebrity") accounts, keeping timelines strictly reverse-chronological (`Snowflake ID DESC`):

1. **Immediate Author & Global Write (`applyImmediatePostCreated`)**:
   - On non-reply post creation, a single Redis pipeline updates `timeline:user:{authorID}` (capped at 800), `timeline:global` (capped at 2,000), and `timeline:home:{authorID}` (capped at 800), and publishes `new_post` to `sse:global` and `sse:user:{authorID}`.
2. **Async Bounded Worker Pool (`FanoutWorkers=16`, `FanoutQueueSize=10000`)**:
   - Non-blocking submission onto a bounded channel ensures burst traffic never stalls HTTP write handlers (any dropped job under saturation is seamlessly covered by PG fallback on read).
   - If `author.follower_count < FANOUT_CELEBRITY_THRESHOLD` (default `500`), workers fetch followers from Flock and push `ZADD` + `ZREMRANGEBYRANK 0 -801` + `PUBLISH sse:user:{fid}` in **500-follower pipelined chunks** (`FanoutChunkSize=500`).
   - If `author.follower_count >= FANOUT_CELEBRITY_THRESHOLD`, follower push is skipped entirely; the post stays in `timeline:user:{authorID}`.
3. **Celebrity Pull-Merge & Cursor Safety (`GetFollowingTimeline`)**:
   - On home feed read, TLS partitions the viewer's active followees (excluding muted/blocked users) into regular accounts and celebrities.
   - It reads `timeline:home:{viewerID}` plus each followed celebrity's `timeline:user:{cid}` and performs a descending **k-way heap merge** (`container/heap`) by exact `int64` Snowflake ID.
   - **IEEE-754 Float64 Cursor Safety (`readZSetBelowCursor`)**: Redis ZSET scores are IEEE-754 `float64` (53-bit mantissa), whereas 64-bit Snowflake IDs (~`2^61`) can collide into the same `float64` score within the same millisecond. Tersewire queries inclusively at `math.Nextafter(float64(cursor), +Inf)` and filters exact `int64` member strings (`id < cursor`) in Go, then deduplicates and sorts descending—guaranteeing zero skipped posts and zero duplicate pages.
   - **Seamless Cold-Cache & Deep-Pagination Fallback**: If Redis is cold, unavailable, or a viewer paginates past the 800-item Redis window, TLS transparently falls back to an indexed PostgreSQL query (`WHERE author_id = ANY($1) AND id < $2 ORDER BY id DESC`).
4. **Follow / Unfollow Coherence**:
   - `OnFollow` backfills a newly followed non-celebrity's recent posts into `timeline:home:{followerID}` (celebrities require no backfill).
   - `OnUnfollow` invalidates `timeline:home:{followerID}` so unfollowed posts disappear immediately and the ZSET re-warms cleanly on next read.

### 3.4 Atomic Lua Write-Behind View Buffer (`internal/engagement/views.go`)

Tracking plain view counters synchronously in PostgreSQL would turn every scroll into row-level lock contention. Tersewire decouples view ingestion from persistence completely:

1. **Client Batching (`web/src/hooks/useViewTracker.ts`)**: `IntersectionObserver` accumulates visible post IDs and posts batches (max 50 IDs/request) to `POST /api/v1/posts/views`.
2. **Single-RTT Atomic Lua Deduplication (`recordViewScript`)**:
   - Viewer key is `u:<userID>` (authenticated) or `a:<sha256(ip|userAgent)[:12]>` (anonymous).
   - A single Redis Lua script loops over post IDs and executes `SET view:dedup:{pid}:{viewer} 1 NX EX 86400`; only on a new 24h view does it execute `HINCRBY views:dirty {pid} 1`.
3. **2-Second Bulk Write-Behind Flusher (`FlushViews`)**:
   - Every 2 seconds (`DefaultFlushInterval`), `renameDirtyViewsScript` atomically rotates `views:dirty` to a unique `views:flushing:{ns}:{seq}` key (zero lost concurrent increments).
   - All accumulated deltas are applied to PostgreSQL in **one bulk statement**:
     ```sql
     UPDATE posts
     SET view_count = view_count + v.delta
     FROM unnest($1::bigint[], $2::bigint[]) AS v(id, delta)
     WHERE posts.id = v.id
     ```
   - On transient Postgres errors, unflushed deltas are atomically restored back into `views:dirty` via pipelined `HINCRBY`, losing zero views.
   - On success, affected `post:{id}` cache keys are invalidated; meanwhile, `Tweetypie` overlays live `HMGET views:dirty` deltas during hydration so users see fresh counts immediately before the next flush.

### 3.5 O(1) Batch Post Hydration — Zero N+1 Queries (`internal/tweetypie/hydrator.go`)

`Tweetypie.HydratePosts` resolves any page of post IDs in a constant number of round-trips regardless of page size:

1. Fetch viewer's excluded author set (`Flock.GetExcludedAuthorIDs`) from Redis `flock:excluded:{uid}` (5m TTL).
2. Batch-fetch raw posts via Redis `MGET post:{id}...`; fetch only cache misses from PostgreSQL in one `WHERE id = ANY($1::bigint[]) AND deleted_at IS NULL` query and backfill Redis.
3. Collect depth-1 `repost_of_id` and `quote_of_id` targets (strictly capped at depth 1) and resolve any uncached targets in one second batch pass. Drop bare reposts whose target is deleted or authored by a blocked/muted user.
4. Overlay unflushed view counts with one Redis `HMGET views:dirty` call.
5. Batch-hydrate all unique authors and `in_reply_to_handle` via `Gizmoduck.BatchGetByIDs` (`MGET` + single `ANY($1)` fallback).
6. Batch-hydrate media attachments via `Media.BatchGetByPostIDs` (`WHERE pm.post_id = ANY($1::bigint[]) ORDER BY pm.post_id ASC, pm.position ASC`).
7. Batch-hydrate viewer engagement flags (`liked`, `reposted`, `bookmarked`) in a single `pgx.Batch` round-trip.

### 3.6 Deadlock-Free Social Graph (`internal/flock`)

- Directed adjacency lists stored in `flock_edges (source_id, destination_id, edge_type, state, position)` with `state = 1` (NORMAL) / `0` (REMOVED) and dual composite indexes for forward and backward lookups.
- `nextPosition()` uses a lock-free `atomic.Int64` CAS loop over epoch milliseconds so edges created in the same millisecond retain strictly ordered cursor positions.
- `lockUserPair` always locks both rows in `users` via `ORDER BY id ASC FOR UPDATE`, eliminating deadlocks under simultaneous mutual follow/unfollow/block transactions.
- `BLOCK` atomically removes follow edges in both directions, updates follower/following counts, and caches the union of blocked-by-me, blocking-me, and muted-by-me IDs in `flock:excluded:{uid}` (using sentinel `"0"` to cache empty sets without DB thrash).

### 3.7 64-Shard Token-Bucket Rate Limiter, Pooled Gzip & SSE (`internal/gateway`)

- **64-Shard Rate Limiter (`server.go`)**: Keys authenticated traffic by `u:<id>` and anonymous traffic by `ip:<addr>`, hashed via FNV-1a across 64 independent mutex-guarded shards. Each shard caps memory at 4,096 buckets (`rateLimitMaxPerShrd`) with lazy 3-minute idle eviction plus half-table eviction under distinct-key floods. Health, `/media/*`, and `/assets/*` bypass rate limiting.
- **Pooled Gzip Compression**: Uses `sync.Pool` of `gzip.BestSpeed` writers for JSON, text, JS, and SVG responses while strictly bypassing `/api/v1/stream` and `/media/*`.
- **Real-Time SSE Hub (`stream.go`)**: Subscribes to `sse:global` (and `sse:user:{uid}` when authenticated) with subscription-ready synchronization, `X-Accel-Buffering: no`, write-deadline clearing, a 64-entry event deduplication ring, 25s `: ping` heartbeats, and immediate context-cancel cleanup.
- **Zero-Dependency GraphQL BFF (`graphql.go`)**: Parses and dispatches all documented queries and mutations directly to the internal Go services with variable resolution, aliases, and fragments—no runtime reflection or heavy third-party codegen layer.

---

## 4. Security & Bio-Link Defense-in-Depth

### 4.1 Authentication & Session Security (`internal/gizmoduck/auth.go`)

- **Argon2id Password Hashing**: OWASP-recommended parameters (`m=19456` / 19 MiB, `t=2` iterations, `p=1` thread, 16-byte `crypto/rand` salt, 32-byte key), stored in standard PHC format (`$argon2id$v=19$m=19456,t=2,p=1$...`) and verified via `subtle.ConstantTimeCompare`.
- **Opaque Sessions**: 32-byte `crypto/rand` tokens base64url-encoded to the client; only the SHA-256 digest is stored in `sessions.token_hash` (`BYTEA`) and cached in Redis (`sess:<hex>`, capped at 10m TTL).
- **Cookie & Transport Controls**: Session cookie `tersewire_session` is `HttpOnly`, `SameSite=Lax`, `Path=/`, with `Secure` controlled by `COOKIE_SECURE`. Logout revokes the token in both PostgreSQL and Redis immediately.

### 4.2 Media Sanitization & Local Disk Hardening (`internal/media/service.go`)

- **Bounded Reads & Magic-Byte Verification**: `io.LimitReader(r, 10 MiB + 1)` prevents memory exhaustion. Uploaded bytes are checked with `http.DetectContentType` and cross-verified against `image.DecodeConfig` format and `MaxDimension` (`8192x8192`, including every frame of animated GIFs).
- **EXIF & Metadata Stripping**: JPEG (re-encoded at quality 88) and PNG uploads are fully decoded into raw pixel buffers and re-encoded via Go's stdlib codecs, stripping all EXIF, GPS, camera, and ancillary metadata chunks. GIF and WebP uploads are fully decoded to verify integrity and frame bounds before persisting.
- **Atomic Writes & Path-Traversal Prevention**: Files are written via `os.CreateTemp` -> `Chmod(0644)` -> `Sync()` -> `Close()` -> `os.Rename` so readers never observe partial files. `ServeHTTP` rejects encoded traversal sequences in `RawPath`, enforces `^[0-9]+\.(jpg|png|gif|webp|svg)$`, verifies `filepath.Dir(fullPath) == s.mediaDir`, sets `X-Content-Type-Options: nosniff` and `Cache-Control: public, max-age=31536000, immutable`, and applies a sandbox CSP (`default-src 'none'; style-src 'unsafe-inline'; sandbox`) to SVG files.

### 4.3 Bio-Link Enforcement Defense-in-Depth

Tersewire enforces the **Zero Links in Bios** rule at three independent layers:

1. **Schema Layer (`migrations/001_initial.sql`)**: The `users` table contains no `website` or `url` column.
2. **Gateway Layer (`internal/gateway/users.go`)**: `PATCH /api/v1/users/me` explicitly rejects requests attempting to smuggle `website` or `url` fields with `422 BIO_LINKS_FORBIDDEN`.
3. **Domain Validator (`internal/gizmoduck/bio.go`)**:
   - Enforces `<= 160` NFC-normalized Unicode grapheme clusters (`rivo/uniseg`).
   - **Invisible Character Stripping**: Removes zero-width spaces, joiners, directional marks, word joiners, BOM, and soft hyphens (`U+200B..U+200F`, `U+2060`, `U+FEFF`, `U+00AD`).
   - **NFKC Compatibility Folding**: Collapses fullwidth Latin characters, fullwidth dots/slashes, and one-dot leaders (`U+2024`) into canonical ASCII forms.
   - **Homoglyph & Obfuscation Folding**: Maps Unicode dot lookalikes (`。`, `｡`, `۔`, `܁`, `܂`, `．`, `﹒`) to `.`, folds alphanumeric-adjacent middle dots (`·`, `‧`, `∙`, `•`) while keeping prose separators (`Engineer · Coffee`) valid, and collapses bracketed `[dot]` / `(dot)` / `{.}` patterns.
   - **Pattern & TLD Detection**: Rejects explicit schemes (`http`, `https`, `ftp`, `mailto`, `tg`, protocol-relative `//`), `www.` prefixes, punycode (`xn--`), IPv4 addresses, spoken `example dot com`, and bare domains matching a curated list of TLDs and link shorteners—while exempting non-domain code identifiers like `Node.js/React` or `app.py/3.12` from false positives.

### 4.4 Gateway Hardening

- **HTTP Security Headers**: Every response carries `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, and `Referrer-Policy: same-origin`.
- **Bounded Payloads**: JSON request bodies are capped at 1 MiB (`http.MaxBytesReader`).
- **Parameterized Queries Everywhere**: All SQL queries—including Earlybird's operator search (`from:`, `#hashtag`, `@mention`, `"phrase"`, free text)—use bound `pgx` parameters with zero SQL string interpolation.
