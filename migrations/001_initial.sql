-- Tersewire Initial PostgreSQL 16 Schema
-- Strictly reverse-chronological, zero external services, zero bio links, zero badges/tiers.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- 1. Users (Gizmoduck)
-- Intentionally excludes website/url, verified, badge, and premium columns.
CREATE TABLE IF NOT EXISTS users (
    id              BIGINT PRIMARY KEY,
    handle          VARCHAR(30) NOT NULL UNIQUE,
    handle_lower    VARCHAR(30) NOT NULL UNIQUE,
    email           VARCHAR(255) NOT NULL UNIQUE,
    password_hash   TEXT NOT NULL,
    display_name    VARCHAR(50) NOT NULL,
    bio             VARCHAR(160) NOT NULL DEFAULT '',
    location        VARCHAR(50) NOT NULL DEFAULT '',
    avatar_url      TEXT NOT NULL DEFAULT '',
    banner_url      TEXT NOT NULL DEFAULT '',
    follower_count  INTEGER NOT NULL DEFAULT 0 CHECK (follower_count >= 0),
    following_count INTEGER NOT NULL DEFAULT 0 CHECK (following_count >= 0),
    post_count      INTEGER NOT NULL DEFAULT 0 CHECK (post_count >= 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_users_handle_trgm
    ON users USING GIN (handle_lower gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_users_display_name_trgm
    ON users USING GIN (LOWER(display_name) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_users_follower_count
    ON users (follower_count DESC);

-- 2. Sessions (Opaque token SHA-256 hash)
CREATE TABLE IF NOT EXISTS sessions (
    token_hash BYTEA PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id
    ON sessions (user_id);

CREATE INDEX IF NOT EXISTS idx_sessions_expires_at
    ON sessions (expires_at);

-- 3. Posts (Tweetypie + Earlybird full-text inverted index)
CREATE TABLE IF NOT EXISTS posts (
    id                  BIGINT PRIMARY KEY,
    author_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    body                TEXT NOT NULL DEFAULT '',
    entities            JSONB NOT NULL DEFAULT '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb,
    in_reply_to_post_id BIGINT NULL REFERENCES posts(id) ON DELETE SET NULL,
    in_reply_to_user_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    conversation_id     BIGINT NOT NULL,
    repost_of_id        BIGINT NULL REFERENCES posts(id) ON DELETE CASCADE,
    quote_of_id         BIGINT NULL REFERENCES posts(id) ON DELETE SET NULL,
    reply_count         INTEGER NOT NULL DEFAULT 0 CHECK (reply_count >= 0),
    repost_count        INTEGER NOT NULL DEFAULT 0 CHECK (repost_count >= 0),
    quote_count         INTEGER NOT NULL DEFAULT 0 CHECK (quote_count >= 0),
    like_count          INTEGER NOT NULL DEFAULT 0 CHECK (like_count >= 0),
    bookmark_count      INTEGER NOT NULL DEFAULT 0 CHECK (bookmark_count >= 0),
    view_count          BIGINT NOT NULL DEFAULT 0 CHECK (view_count >= 0),
    search_tsv          TSVECTOR GENERATED ALWAYS AS (to_tsvector('english', COALESCE(body, ''))) STORED,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at          TIMESTAMPTZ NULL
);

CREATE INDEX IF NOT EXISTS idx_posts_id_live
    ON posts (id DESC)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_posts_author_id_live
    ON posts (author_id, id DESC)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_posts_author_replies_live
    ON posts (author_id, id DESC)
    WHERE deleted_at IS NULL AND in_reply_to_post_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_posts_in_reply_to
    ON posts (in_reply_to_post_id, id ASC)
    WHERE deleted_at IS NULL AND in_reply_to_post_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_posts_conversation
    ON posts (conversation_id, id ASC)
    WHERE deleted_at IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_posts_unique_repost
    ON posts (author_id, repost_of_id)
    WHERE repost_of_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_posts_repost_of
    ON posts (repost_of_id)
    WHERE repost_of_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_posts_quote_of
    ON posts (quote_of_id, id DESC)
    WHERE quote_of_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_posts_search_tsv
    ON posts USING GIN (search_tsv);

-- 4. Media & Post-Media Attachments (max 4 per post)
CREATE TABLE IF NOT EXISTS media (
    id         BIGINT PRIMARY KEY,
    owner_id   BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    storage_key TEXT NOT NULL,
    mime_type  VARCHAR(50) NOT NULL,
    width      INTEGER NOT NULL DEFAULT 0 CHECK (width >= 0),
    height     INTEGER NOT NULL DEFAULT 0 CHECK (height >= 0),
    size_bytes INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    alt_text   VARCHAR(1000) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_media_owner
    ON media (owner_id, id DESC);

CREATE TABLE IF NOT EXISTS post_media (
    post_id  BIGINT NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    media_id BIGINT NOT NULL REFERENCES media(id) ON DELETE CASCADE,
    position SMALLINT NOT NULL CHECK (position >= 0 AND position < 4),
    PRIMARY KEY (post_id, media_id),
    UNIQUE (post_id, position)
);

CREATE INDEX IF NOT EXISTS idx_post_media_media
    ON post_media (media_id);

-- 5. Flock Social Graph Edges (Directed adjacency lists: FOLLOW, BLOCK, MUTE)
CREATE TABLE IF NOT EXISTS flock_edges (
    source_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    destination_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    edge_type      VARCHAR(10) NOT NULL CHECK (edge_type IN ('FOLLOW', 'BLOCK', 'MUTE')),
    state          SMALLINT NOT NULL DEFAULT 1 CHECK (state IN (0, 1)),
    position       BIGINT NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (source_id, edge_type, destination_id),
    CHECK (source_id <> destination_id)
);

CREATE INDEX IF NOT EXISTS idx_flock_forward
    ON flock_edges (source_id, edge_type, state, position DESC);

CREATE INDEX IF NOT EXISTS idx_flock_backward
    ON flock_edges (destination_id, edge_type, state, position DESC);

-- 6. Likes & Bookmarks (Engagement)
CREATE TABLE IF NOT EXISTS likes (
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    post_id    BIGINT NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, post_id)
);

CREATE INDEX IF NOT EXISTS idx_likes_user_recent
    ON likes (user_id, created_at DESC, post_id DESC);

CREATE INDEX IF NOT EXISTS idx_likes_post
    ON likes (post_id);

CREATE TABLE IF NOT EXISTS bookmarks (
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    post_id    BIGINT NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, post_id)
);

CREATE INDEX IF NOT EXISTS idx_bookmarks_user_recent
    ON bookmarks (user_id, created_at DESC, post_id DESC);

-- 7. Earlybird Posting Lists (Hashtags & Mentions)
CREATE TABLE IF NOT EXISTS post_hashtags (
    tag        VARCHAR(100) NOT NULL,
    post_id    BIGINT NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (tag, post_id)
);

CREATE INDEX IF NOT EXISTS idx_post_hashtags_tag_post
    ON post_hashtags (tag, post_id DESC);

CREATE INDEX IF NOT EXISTS idx_post_hashtags_recent
    ON post_hashtags (created_at DESC, tag);

CREATE TABLE IF NOT EXISTS post_mentions (
    mentioned_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    post_id           BIGINT NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    PRIMARY KEY (mentioned_user_id, post_id)
);

CREATE INDEX IF NOT EXISTS idx_post_mentions_user_post
    ON post_mentions (mentioned_user_id, post_id DESC);

-- 8. Notifications (Strictly chronological inbox)
CREATE TABLE IF NOT EXISTS notifications (
    id           BIGINT PRIMARY KEY,
    recipient_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    actor_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type         VARCHAR(16) NOT NULL CHECK (type IN ('REPLY', 'REPOST', 'QUOTE', 'LIKE', 'MENTION', 'FOLLOW')),
    post_id      BIGINT NULL REFERENCES posts(id) ON DELETE CASCADE,
    read_at      TIMESTAMPTZ NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_notifications_recipient
    ON notifications (recipient_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_notifications_recipient_unread
    ON notifications (recipient_id, id DESC)
    WHERE read_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_notifications_recipient_mentions
    ON notifications (recipient_id, id DESC)
    WHERE type IN ('MENTION', 'REPLY');
