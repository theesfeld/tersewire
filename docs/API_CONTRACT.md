# Tersewire API Contract

Single source of truth for REST (`/api/v1/*`), GraphQL (`/graphql`), Media (`/media/*`), and Server-Sent Events (`/api/v1/stream`) contracts across Go backend (`internal/model/model.go`) and React frontend (`web/src/types/api.ts`).

---

## Global Invariants

1. **100% Self-Hosted**: Zero external services, zero external CDNs, zero external font or avatar URLs.
2. **Strict Reverse-Chronological Order**: All feeds, threads, notifications, and search results are ordered by Snowflake `id DESC` (replies within a thread: `id ASC`). Zero algorithmic ranking, zero "For You" feeds.
3. **Zero Badges / Tiers / Monetization / AI**: No `verified`, `badge`, `premium`, `ads`, or AI fields anywhere.
4. **Strict No-Bio-Links Rule**: Zero `website`/`url` profile column. Bios containing URLs or bare domains are rejected with HTTP `422` (`BIO_LINKS_FORBIDDEN`).
5. **64-bit Snowflake IDs as Strings**: Every `int64` Snowflake ID (`id`, `author_id`, `conversation_id`, `in_reply_to_post_id`, `in_reply_to_user_id`, `repost_of_id`, `quote_of_id`, `post_id`, `notification_id`, `cursor`, `next_cursor`) is serialized as a **base-10 JSON string** (`"1871520193847193600"`).
6. **Authentication**:
   - Cookie: `tersewire_session` (`HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` controlled by `COOKIE_SECURE`).
   - Header alternative: `Authorization: Bearer <token>`.
   - Unauthenticated visitors can browse public reads (`Latest`, profiles, threads, search, active tags, config, SSE global stream). Mutating endpoints return `401 UNAUTHORIZED`.
7. **Pagination**: Cursor-based using Snowflake IDs (`?cursor=<snowflake_id>&limit=20`, default `limit=20`, max `limit=50`). Returns:
   ```json
   {
     "items": [],
     "next_cursor": "1871520193847193600",
     "has_more": true
   }
   ```
   (`next_cursor` is omitted when `has_more` is `false`.)

---

## Core JSON Models

### `User`
```json
{
  "id": "1871520193847193600",
  "handle": "ada",
  "display_name": "Ada Lovelace",
  "bio": "Analytical engine notes. #math @babbage",
  "location": "London",
  "avatar_url": "/media/1871520193847193601",
  "banner_url": "",
  "follower_count": 42,
  "following_count": 18,
  "post_count": 127,
  "created_at": "2026-12-23T23:58:00Z",
  "is_following": false,
  "is_followed_by": true,
  "is_blocking": false,
  "is_muting": false
}
```
*Note: `is_following`, `is_followed_by`, `is_blocking`, `is_muting` are optional viewer-relative booleans (omitted when unauthenticated or viewing self).*

### `Media`
```json
{
  "id": "1871520193847193605",
  "url": "/media/1871520193847193605",
  "mime_type": "image/jpeg",
  "width": 1200,
  "height": 800,
  "alt_text": "Terminal screenshot showing 400k req/s"
}
```

### `Post`
```json
{
  "id": "1871520193847193610",
  "author_id": "1871520193847193600",
  "author": { "...User..." },
  "body": "Strictly chronological, zero bloat. #tersewire @babbage https://tersewire.com",
  "entities": {
    "mentions": ["babbage"],
    "hashtags": ["tersewire"],
    "urls": ["https://tersewire.com"]
  },
  "in_reply_to_post_id": "1871520193847193500",
  "in_reply_to_user_id": "1871520193847193400",
  "in_reply_to_handle": "babbage",
  "conversation_id": "1871520193847193500",
  "repost_of_id": null,
  "repost_of": null,
  "quote_of_id": null,
  "quote_of": null,
  "media": [],
  "reply_count": 3,
  "repost_count": 5,
  "quote_count": 1,
  "like_count": 19,
  "bookmark_count": 4,
  "view_count": 240,
  "liked": false,
  "reposted": false,
  "bookmarked": false,
  "created_at": "2026-12-23T23:59:00Z"
}
```
*Optional IDs (`in_reply_to_post_id`, `in_reply_to_user_id`, `in_reply_to_handle`, `repost_of_id`, `repost_of`, `quote_of_id`, `quote_of`) are omitted in JSON when unset. Repost/Quote hydration depth is capped at 1.*

### `Notification`
```json
{
  "id": "1871520193847193620",
  "type": "REPLY",
  "actor": { "...User..." },
  "post": { "...Post..." },
  "read": false,
  "created_at": "2026-12-23T23:59:05Z"
}
```
*`type` enum: `REPLY`, `REPOST`, `QUOTE`, `LIKE`, `MENTION`, `FOLLOW`. `post` is omitted for `FOLLOW`.*

### `ActiveTag`
```json
{
  "tag": "tersewire",
  "post_count": 142
}
```

### `ServerConfig`
```json
{
  "name": "Tersewire",
  "max_post_chars": 256,
  "max_media_per_post": 4,
  "bio_links_allowed": false,
  "feed_order": "reverse_chronological",
  "setup_completed": true,
  "public_url": "https://wire.example.com",
  "public_domain": "wire.example.com",
  "base_path": "",
  "registration_mode": "open",
  "db_mode": "embedded_postgres",
  "cache_mode": "embedded_redis",
  "trust_proxy": true,
  "auto_tls": false
}
```
*`registration_mode` enum: `open`, `invite_only`, `closed`.*

### `SetupStatus`
```json
{
  "setup_completed": false,
  "setup_token_required": true,
  "detected_origin": "http://localhost:8080",
  "detected_host": "localhost:8080",
  "instance_name": "Tersewire",
  "public_url": "",
  "public_domain": "",
  "max_post_chars": 256,
  "registration_mode": "open",
  "trust_proxy": false,
  "auto_tls": false,
  "db_mode": "embedded_postgres",
  "cache_mode": "embedded_redis"
}
```

### `InviteCode`
```json
{
  "code": "TW7K-9Q4M-X2HP",
  "created_by": "1871520193847193600",
  "note": "Founding cohort",
  "max_uses": 5,
  "use_count": 1,
  "expires_at": "2027-01-01T00:00:00Z",
  "revoked_at": null,
  "created_at": "2026-12-23T23:58:00Z"
}
```

### `AdminOverview`
```json
{
  "total_users": 8,
  "active_posts": 32,
  "media_file_count": 24,
  "media_disk_bytes": 184320,
  "db_mode": "embedded_postgres",
  "cache_mode": "embedded_redis",
  "uptime_seconds": 3600,
  "go_version": "go1.24.0"
}
```
*Strictly operational telemetry only — zero user reach, impression, or engagement analytics.*

### `APIError`
```json
{
  "error": {
    "code": "BIO_LINKS_FORBIDDEN",
    "message": "Links are not allowed in bios"
  }
}
```

#### Standardized Error Codes
| Code | HTTP Status | Description |
|---|---|---|
| `BIO_LINKS_FORBIDDEN` | `422` | Bio contains a URL, scheme, `www.`, or bare domain |
| `POST_TOO_LONG` | `422` | Post body exceeds live `max_post_chars` NFC grapheme clusters |
| `POST_EMPTY` | `422` | Post has no text, no media, and no `quote_of_id` |
| `UNAUTHORIZED` | `401` | Missing, invalid, or expired session |
| `FORBIDDEN` | `403` | Viewer lacks permission (e.g. non-superadmin calling `/admin/*` or deleting another user's post) |
| `NOT_FOUND` | `404` | Target user, post, invite, or media does not exist or is soft-deleted |
| `CONFLICT` | `409` | Duplicate handle, email, or idempotency conflict |
| `RATE_LIMITED` | `429` | Per-IP or per-user rate limit exceeded |
| `VALIDATION_ERROR` | `422` | Malformed request payload or invalid parameter |
| `BLOCKED` | `403` | Bidirectional block prevents interaction |
| `REGISTRATION_CLOSED` | `403` | Registration attempted while `registration_mode` is `closed` |
| `INVALID_INVITE` | `422` | Missing, unknown, revoked, expired, or exhausted invite code in `invite_only` mode |
| `SETUP_COMPLETED` | `409` | `/api/v1/setup/complete` called after initial setup already succeeded |
| `INVALID_SETUP_TOKEN` | `403` | Invalid one-time setup token submitted to `/api/v1/setup/complete` |
| `ACCOUNT_SUSPENDED` | `403` | Account has been suspended by the instance superadmin |
| `INTERNAL_ERROR` | `500` | Unexpected server failure |

---

## REST Endpoints (`/api/v1/*`)

### Health & Config
- `GET /api/v1/health` → `200 { "status": "ok", "postgres": "ok", "redis": "ok" }`
- `GET /api/v1/config` → `200 ServerConfig`

### Guided First-Run Setup (`/api/v1/setup/*`)
- `GET /api/v1/setup/status`
  - Public first-run discovery endpoint. Returns `200 SetupStatus` with detected host/origin, storage engine modes, and whether setup has been completed.
- `POST /api/v1/setup/complete`
  - One-time endpoint creating the initial `superadmin` account, persisting live instance settings, permanently invalidating the setup token, optionally seeding starter demo content, and signing the superadmin in via `Set-Cookie: tersewire_session`.
  - Body (`SetupCompleteRequest`):
    ```json
    {
      "setup_token": "<one-time-token>",
      "handle": "operator",
      "email": "operator@example.com",
      "password": "strong-password",
      "display_name": "Instance Operator",
      "instance_name": "Tersewire",
      "public_url": "https://wire.example.com",
      "public_domain": "wire.example.com",
      "max_post_chars": 256,
      "registration_mode": "open",
      "trust_proxy": true,
      "auto_tls": false,
      "seed_demo": true
    }
    ```
  - Responses:
    - `201 { "user": User, "token": "<opaque>", "config": ServerConfig, "seeded"?: SeedSummary }`
    - `403 INVALID_SETUP_TOKEN` on bad token
    - `409 SETUP_COMPLETED` if setup was already completed

### Superadmin Console (`/api/v1/admin/*`)
*All `/api/v1/admin/*` endpoints require an authenticated session with internal `role = "superadmin"` (`401 UNAUTHORIZED` when unauthenticated, `403 FORBIDDEN` for standard users). `role` is strictly an internal authorization field and is omitted from public timelines/profiles.*

- `GET /api/v1/admin/overview` *(Superadmin)*
  - Response: `200 AdminOverview` (strictly operational counts, media disk usage, DB/cache modes, uptime, Go runtime version).
- `PATCH /api/v1/admin/settings` *(Superadmin)*
  - Body (partial `AdminSettingsPatch`): `{ "instance_name"?, "public_url"?, "public_domain"?, "max_post_chars"? (64..512), "registration_mode"? ("open"|"invite_only"|"closed"), "trust_proxy"?, "auto_tls"? }`
  - Updates live runtime configuration immediately (including `max_post_chars` and `trust_proxy`) without restarting the server.
  - Response: `200 { "settings": InstanceSettings, "config": ServerConfig }`
- `GET /api/v1/admin/invites` *(Superadmin)*
  - Response: `200 { "invites": InviteCode[] }`
- `POST /api/v1/admin/invites` *(Superadmin)*
  - Body: `{ "note"?: string, "max_uses"?: int (1..10000, default 1), "ttl_hours"?: int (0..8760, 0 = never expires) }`
  - Response: `201 { "invite": InviteCode }`
- `DELETE /api/v1/admin/invites/{code}` *(Superadmin)*
  - Permanently revokes an invite code.
  - Response: `204 No Content`
- `GET /api/v1/admin/users?q=&limit=50` *(Superadmin)*
  - Lists accounts ordered newest-first, optionally filtered by handle or display name (`limit` max `200`). Includes internal `role` (when `"superadmin"`) and `suspended_at`.
  - Response: `200 { "users": User[] }`
- `POST /api/v1/admin/users/{handle}/suspend` *(Superadmin)*
  - Suspends a non-superadmin account, revokes all active sessions, and evicts cached profile state. Rejects suspending self or another superadmin.
  - Response: `200 { "user": User }`
- `POST /api/v1/admin/users/{handle}/restore` *(Superadmin)*
  - Clears `suspended_at` on the target account and invalidates cached profile state.
  - Response: `200 { "user": User }`

### Auth (Gizmoduck)
- `POST /api/v1/auth/register`
  - Body: `{ "handle": "ada", "email": "ada@tersewire.com", "password": "...", "display_name": "Ada Lovelace", "invite_code"?: "..." }`
  - Rules: `handle` `^[A-Za-z0-9_]{3,30}$`, `password` >= 8 chars, `display_name` 1..50 chars. Enforces live `registration_mode` (`closed` → `403 REGISTRATION_CLOSED`; `invite_only` → requires valid `invite_code` or returns `422 INVALID_INVITE`).
  - Response: `201 { "user": User, "token": "<opaque>" }` + sets `Set-Cookie: tersewire_session`
- `POST /api/v1/auth/login`
  - Body: `{ "identifier": "ada", "password": "..." }` (`identifier` accepts handle or email; suspended accounts return `403 ACCOUNT_SUSPENDED`)
  - Response: `200 { "user": User, "token": "<opaque>" }` + sets session cookie
- `POST /api/v1/auth/logout` *(Auth)*
  - Response: `204 No Content` + clears session cookie
- `GET /api/v1/auth/me`
  - Response: `200 { "user": User }` when signed in (includes internal `"role": "superadmin"` only for superadmins), or `200 { "user": null }` when unauthenticated (avoids noisy `401` logs on guest loads).

### Users & Profiles (Gizmoduck)
- `GET /api/v1/users/{handle}` → `200 { "user": User }`
- `PATCH /api/v1/users/me` *(Auth)*
  - Body (partial): `{ "display_name"?, "bio"?, "location"?, "avatar_url"?, "banner_url"? }`
  - Strictly rejects any link/domain in `bio` (`422 BIO_LINKS_FORBIDDEN`). Ignores/rejects `website`.
  - Response: `200 { "user": User }`
- `GET /api/v1/users/{handle}/posts?tab=posts|replies|media|likes&cursor=&limit=20` → `200 CursorPage<Post>`
- `GET /api/v1/users/{handle}/followers?cursor=&limit=20` → `200 CursorPage<User>`
- `GET /api/v1/users/{handle}/following?cursor=&limit=20` → `200 CursorPage<User>`
- `GET /api/v1/users/me/muted?cursor=&limit=20` *(Auth)* → `200 CursorPage<User>`
- `GET /api/v1/users/me/blocked?cursor=&limit=20` *(Auth)* → `200 CursorPage<User>`

### Social Graph (Flock)
- `POST /api/v1/users/{handle}/follow` *(Auth)* → `200 { "following": true }`
- `DELETE /api/v1/users/{handle}/follow` *(Auth)* → `200 { "following": false }`
- `POST /api/v1/users/{handle}/block` *(Auth)* → `200 { "blocking": true }` *(atomically removes mutual follows)*
- `DELETE /api/v1/users/{handle}/block` *(Auth)* → `200 { "blocking": false }`
- `POST /api/v1/users/{handle}/mute` *(Auth)* → `200 { "muting": true }`
- `DELETE /api/v1/users/{handle}/mute` *(Auth)* → `200 { "muting": false }`

### Posts (Tweetypie)
- `POST /api/v1/posts` *(Auth)*
  - Body: `{ "body": "...", "media_ids"?: ["..."], "in_reply_to_post_id"?: "...", "quote_of_id"?: "..." }`
  - Enforces NFC grapheme count <= `max_post_chars` (`422 POST_TOO_LONG`), non-empty (`422 POST_EMPTY`), max 4 media items owned by viewer.
  - Response: `201 { "post": Post }`
- `GET /api/v1/posts/{id}?cursor=&limit=20`
  - Response: `200 ThreadResponse` (`{ "ancestors": Post[], "post": Post, "replies": Post[], "next_cursor"?, "has_more": bool }`)
- `DELETE /api/v1/posts/{id}` *(Auth, owner only)*
  - Soft-deletes post, evicts from caches/timelines, emits `post_deleted` SSE.
  - Response: `204 No Content`

### Timelines (TLS — Pure Reverse-Chronological)
- `GET /api/v1/timelines/following?cursor=&limit=20` *(Auth)* → `200 CursorPage<Post>`
- `GET /api/v1/timelines/latest?cursor=&limit=20` → `200 CursorPage<Post>`

### Engagement & Plain View Counter
- `POST /api/v1/posts/{id}/like` *(Auth)* → `200 { "liked": true, "like_count": 20 }`
- `DELETE /api/v1/posts/{id}/like` *(Auth)* → `200 { "liked": false, "like_count": 19 }`
- `POST /api/v1/posts/{id}/repost` *(Auth)* → `200 { "reposted": true, "repost_count": 6, "repost": Post }`
- `DELETE /api/v1/posts/{id}/repost` *(Auth)* → `200 { "reposted": false, "repost_count": 5 }`
- `POST /api/v1/posts/{id}/bookmark` *(Auth)* → `200 { "bookmarked": true, "bookmark_count": 5 }`
- `DELETE /api/v1/posts/{id}/bookmark` *(Auth)* → `200 { "bookmarked": false, "bookmark_count": 4 }`
- `GET /api/v1/bookmarks?cursor=&limit=20` *(Auth)* → `200 CursorPage<Post>`
- `DELETE /api/v1/bookmarks` *(Auth)* → `204 No Content` *(clear all bookmarks)*
- `POST /api/v1/posts/views`
  - Body: `{ "post_ids": ["1871520193847193610", "..."] }` (max 50 IDs per batch)
  - Deduplicated per `(post_id, viewer_id_or_anon_hash)` in Redis (24h TTL) and write-behind flushed to Postgres.
  - Response: `202 { "accepted": 2 }`

### Search & Explore (Earlybird)
- `GET /api/v1/search?q=<query>&type=latest|people&cursor=&limit=20`
  - Supports operators: `from:handle`, `#hashtag`, `@mention`, `"exact phrase"`, and free text.
  - `type=latest` → `200 CursorPage<Post>` (strictly `id DESC`)
  - `type=people` → `200 CursorPage<User>`
- `GET /api/v1/explore/tags?limit=10` → `200 { "tags": ActiveTag[] }` *(24h raw post count, zero promotion)*

### Media (Local Disk)
- `POST /api/v1/media` *(Auth)*
  - `multipart/form-data`: `file` (JPEG/PNG/WebP/GIF, magic-byte checked, max 10MB), optional `alt_text` (max 1000 chars).
  - Strips EXIF metadata and stores under `./data/media/`.
  - Response: `201 { "media": Media }`
- `GET /media/{id}`
  - Serves image bytes with `Cache-Control: public, max-age=31536000, immutable` and safe `Content-Type`.

### Notifications
- `GET /api/v1/notifications?filter=all|mentions&cursor=&limit=20` *(Auth)* → `200 CursorPage<Notification>` (also includes `"unread_count": int` or use `GET /api/v1/notifications/unread-count` → `200 { "unread_count": int }`)
- `POST /api/v1/notifications/read` *(Auth)*
  - Body: `{ "up_to_id"?: "<snowflake_id>" }` (marks all unread if omitted)
  - Response: `200 { "unread_count": 0 }`

---

## Real-Time Stream (`/api/v1/stream` — SSE)

`GET /api/v1/stream` opens a `text/event-stream` connection backed by Redis Pub/Sub (`sse:global` for all clients + `sse:user:{uid}` for authenticated clients). Heartbeat comments (`: ping\n\n`) are sent every 25s.

### Event Payloads (`TimelineEvent`)
- `event: new_post`
  ```json
  { "type": "new_post", "post_id": "1871520193847193610", "author_id": "1871520193847193600" }
  ```
- `event: notification`
  ```json
  { "type": "notification", "notification_id": "1871520193847193620", "post_id": "1871520193847193610", "author_id": "1871520193847193600" }
  ```
- `event: post_deleted`
  ```json
  { "type": "post_deleted", "post_id": "1871520193847193610", "author_id": "1871520193847193600" }
  ```

---

## GraphQL BFF (`POST /graphql`)

Lightweight BFF endpoint accepting `{ "query": "...", "operationName"?: "...", "variables"?: {} }` and delegating directly to the same internal Go services. Returns standard `{ "data": ..., "errors"?: [{ "message": "...", "extensions": { "code": "..." } }] }`.

### Supported Operations
- **Queries**:
  - `serverConfig: ServerConfig!`
  - `homeTimeline(cursor: ID, limit: Int): PostPage!` *(Auth)*
  - `latestTimeline(cursor: ID, limit: Int): PostPage!`
  - `postDetail(id: ID!, cursor: ID, limit: Int): ThreadResponse!`
  - `userByHandle(handle: String!): User`
  - `searchPosts(query: String!, cursor: ID, limit: Int): PostPage!`
  - `activeTags(limit: Int): [ActiveTag!]!`
- **Mutations** *(Auth)*:
  - `createPost(body: String!, mediaIds: [ID!], inReplyToPostId: ID, quoteOfId: ID): Post!`
  - `deletePost(id: ID!): Boolean!`
  - `toggleLike(postId: ID!): ToggleLikeResult!`
  - `toggleRepost(postId: ID!): ToggleRepostResult!`
  - `toggleBookmark(postId: ID!): ToggleBookmarkResult!`
  - `toggleFollow(handle: String!): ToggleFollowResult!`
