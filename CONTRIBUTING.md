# Contributing to Tersewire

Thank you for contributing to **Tersewire**. This project exists to prove that a high-throughput, Twitter/X-grade microblogging platform can stay minimal, strictly reverse-chronological, and 100% self-hosted.

Before opening a pull request, please read both the **Architectural Guardrails** and the **Verification Checklist** below.

---

## Architectural Guardrails (Hard PR Rejection Rules)

Tersewire is intentionally opinionated. Pull requests that violate any of the following invariants will be closed without merge:

1. **No Algorithmic Feeds or Ranking**
   - Do not add "For You" tabs, ML models, engagement scoring, affinity weights, content boosting, "who to follow" recommenders, or behavioral dwell/click telemetry.
   - All timelines, search results, profile lists, and notifications must remain strictly ordered by `Snowflake ID DESC` (thread replies: `id ASC`).
2. **No Badges, Checkmarks, or Account Tiers**
   - Do not add `verified`, `blue_verified`, `badge`, `premium`, or paid/privileged account tiers anywhere in the schema, API, or frontend.
3. **No Bio Links**
   - Do not add a `website` or `url` column to `users`, and do not weaken or bypass `internal/gizmoduck/bio.go` (`ValidateBio`).
4. **No Monetization, Ads, AI, or Analytics Dashboards**
   - Do not add ads, promoted posts, subscriptions, payments, tips, AI assistants/summaries, or reach/impression analytics dashboards. Plain read-only counters are the deliberate ceiling.
5. **Zero Outside Services**
   - Do not add third-party SaaS integrations, external CDNs, external font fetches, external avatar/image hosts, external badge images, or analytics/tracking scripts. Every asset, font stack, and storage layer must remain 100% self-hosted.
6. **Protect Performance & Contract Invariants**
   - Keep 64-bit Snowflake IDs serialized as base-10 JSON strings across REST, GraphQL, and SSE.
   - Do not introduce N+1 queries on timeline, thread, notification, or profile hydration paths—batch via Redis `MGET` and PostgreSQL `ANY($1::bigint[])` / `pgx.Batch`.
   - Keep all hot-path caches, queues, connection pools, and rate-limiter shards memory-bounded.

---

## Development Setup

### Prerequisites

- **Go 1.24+**
- **Node.js 22+** and **pnpm**
- **Docker** & **Docker Compose** (for PostgreSQL 16 and Redis 7)

### Boot Local Dependencies

```bash
docker compose up -d postgres redis
make seed
```

Run the backend and frontend during development:

```bash
# Terminal 1: Go API server (port 8080)
make dev

# Terminal 2: Vite dev server with HMR (proxies API/media to :8080)
cd web && pnpm install && pnpm run dev
```

Or build and run the full self-contained binary:

```bash
make build && ./bin/tersewire
```

---

## Running Tests & Checks

Every pull request must pass all backend and frontend checks cleanly against live PostgreSQL 16 and Redis 7.

### Backend (Go)

```bash
# Full unit + integration test suite with race detector
go test -race -count=1 ./...

# Static analysis
go vet ./...

# Snowflake zero-allocation benchmark
go test -race -bench=. -benchmem ./internal/snowflake/...
```

### Frontend (TypeScript / React / Vite)

```bash
cd web
pnpm run typecheck && pnpm run lint && pnpm run build
```

### Makefile Shortcuts

```bash
make test    # go test -race -count=1 ./...
make lint    # go vet ./... + web pnpm run typecheck
make bench   # Snowflake benchmark with -race -benchmem
make build   # Build web/dist + static bin/tersewire
```

---

## Codebase Conventions

- **Service Boundaries**: Keep domain logic inside its owning `internal/<service>` package (`snowflake`, `gizmoduck`, `tweetypie`, `flock`, `timeline`, `engagement`, `earlybird`, `media`, `notifications`, `gateway`). Wire cross-service dependencies in `internal/app/app.go` using narrow consumer interfaces.
- **API Contract First**: `docs/API_CONTRACT.md`, `internal/model/model.go`, and `web/src/types/api.ts` must stay in lockstep. Any endpoint or schema change must update all three.
- **Database Migrations**: Add new numbered SQL files under `migrations/` (e.g. `002_<description>.sql`). Never edit an already-applied migration in place; keep migrations idempotent where possible.
- **Zero External Assets**: If tests or seeders need images, generate them locally in Go (see `cmd/seed/main.go`). Never hardcode remote image or font URLs.
- **Testing Expectations**: Add or update `*_test.go` tests for every behavioral change or bug fix. Integration tests run directly against local Postgres 16 and Redis 7 and must clean up or isolate their own test data so repeated `go test -race -count=3 ./...` runs pass deterministically.

---

## Pull Request Checklist

- [ ] Adheres to all **Architectural Guardrails** (strict reverse-chrono, no bio links, no badges, no monetization/AI/analytics, zero outside services).
- [ ] `go test -race -count=1 ./...` and `go vet ./...` pass with zero warnings.
- [ ] `cd web && pnpm run typecheck && pnpm run lint && pnpm run build` pass with zero errors.
- [ ] `docs/API_CONTRACT.md` and `docs/ARCHITECTURE.md` updated if endpoints, config flags, or internals changed.
- [ ] Commits are focused, self-contained, and clearly explain *why* the change is needed.
