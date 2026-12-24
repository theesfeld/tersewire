-- Tersewire Audit Fixes Migration (Iteration 1)
-- 100% idempotent across fresh and upgraded PostgreSQL 16 databases.

-- 1. Missing FK / join / lookup indexes for post entities, bookmarks, and pinned lists
CREATE INDEX IF NOT EXISTS idx_post_hashtags_post_id
    ON post_hashtags (post_id);

CREATE INDEX IF NOT EXISTS idx_post_mentions_post_id
    ON post_mentions (post_id);

CREATE INDEX IF NOT EXISTS idx_bookmarks_post_id
    ON bookmarks (post_id);

CREATE INDEX IF NOT EXISTS idx_user_pinned_lists_list_id
    ON user_pinned_lists (list_id);

-- 2. Trigram GIN index on live post bodies for phrase / ILIKE search acceleration
CREATE INDEX IF NOT EXISTS idx_posts_body_trgm
    ON posts USING GIN (body gin_trgm_ops)
    WHERE deleted_at IS NULL;

-- 3. TOTP replay protection (strictly monotonic 30-second time step counter)
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS totp_last_used_step BIGINT NOT NULL DEFAULT 0;

-- 4. Scheduled draft publish retry & error tracking columns
ALTER TABLE post_drafts
    ADD COLUMN IF NOT EXISTS publish_attempts INT NOT NULL DEFAULT 0;

ALTER TABLE post_drafts
    ADD COLUMN IF NOT EXISTS last_error TEXT NOT NULL DEFAULT '';

ALTER TABLE post_drafts
    ADD COLUMN IF NOT EXISTS failed_at TIMESTAMPTZ;
