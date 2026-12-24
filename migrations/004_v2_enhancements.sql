-- Tersewire v2 Enhancements Schema
-- Strictly self-hosted, zero external services, zero public verification badges/checkmarks.
-- 100% idempotent across fresh and upgraded PostgreSQL 16 databases.

-- 1. User v2 columns (optional origin_country metadata, protected accounts, pinned post,
--    DM policy, post auto-delete retention, and local RFC 6238 TOTP 2FA).
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS origin_country CHAR(2) NULL;

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS is_protected BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS pinned_post_id BIGINT NULL REFERENCES posts(id) ON DELETE SET NULL;

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS dm_policy VARCHAR(16) NOT NULL DEFAULT 'everyone'
        CHECK (dm_policy IN ('everyone', 'following', 'nobody'));

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS auto_delete_days INT NOT NULL DEFAULT 0
        CHECK (auto_delete_days IN (0, 30, 90, 365));

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS totp_secret TEXT NULL;

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS totp_enabled BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS totp_recovery_hashes JSONB NOT NULL DEFAULT '[]'::jsonb;

CREATE INDEX IF NOT EXISTS idx_users_auto_delete
    ON users (auto_delete_days)
    WHERE auto_delete_days > 0;

-- 2. Post Editing Metadata & Immutable Edit History
ALTER TABLE posts
    ADD COLUMN IF NOT EXISTS edited_at TIMESTAMPTZ NULL;

ALTER TABLE posts
    ADD COLUMN IF NOT EXISTS edit_count INT NOT NULL DEFAULT 0 CHECK (edit_count >= 0);

CREATE TABLE IF NOT EXISTS post_edits (
    id            BIGINT PRIMARY KEY,
    post_id       BIGINT NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    previous_body TEXT NOT NULL,
    edited_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_post_edits_post_id
    ON post_edits (post_id, id DESC);

-- 3. Native Polls (2-4 options, single vote per user)
CREATE TABLE IF NOT EXISTS polls (
    post_id    BIGINT PRIMARY KEY REFERENCES posts(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS poll_options (
    id         BIGSERIAL PRIMARY KEY,
    poll_id    BIGINT NOT NULL REFERENCES polls(post_id) ON DELETE CASCADE,
    position   SMALLINT NOT NULL CHECK (position BETWEEN 0 AND 3),
    label      VARCHAR(50) NOT NULL,
    vote_count INT NOT NULL DEFAULT 0 CHECK (vote_count >= 0),
    UNIQUE (poll_id, position)
);

CREATE TABLE IF NOT EXISTS poll_votes (
    poll_id         BIGINT NOT NULL REFERENCES polls(post_id) ON DELETE CASCADE,
    user_id         BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    option_position SMALLINT NOT NULL CHECK (option_position BETWEEN 0 AND 3),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (poll_id, user_id)
);

-- 4. Protected Account Follow Requests
CREATE TABLE IF NOT EXISTS follow_requests (
    requester_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    target_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (requester_id, target_id),
    CHECK (requester_id <> target_id)
);

CREATE INDEX IF NOT EXISTS idx_follow_requests_target
    ON follow_requests (target_id, created_at DESC);

-- 5. User Muted Words & Phrases
CREATE TABLE IF NOT EXISTS user_muted_words (
    id           BIGINT PRIMARY KEY,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    phrase       VARCHAR(100) NOT NULL,
    phrase_lower VARCHAR(100) NOT NULL,
    match_mode   VARCHAR(16) NOT NULL DEFAULT 'contains' CHECK (match_mode IN ('contains', 'whole_word', 'hashtag')),
    scope        VARCHAR(16) NOT NULL DEFAULT 'both' CHECK (scope IN ('timelines', 'notifications', 'both')),
    expires_at   TIMESTAMPTZ NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, phrase_lower)
);

CREATE INDEX IF NOT EXISTS idx_user_muted_words_user
    ON user_muted_words (user_id, id DESC);

-- 6. Bookmark Folders
CREATE TABLE IF NOT EXISTS bookmark_folders (
    id         BIGINT PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       VARCHAR(50) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, name)
);

ALTER TABLE bookmarks
    ADD COLUMN IF NOT EXISTS folder_id BIGINT NULL REFERENCES bookmark_folders(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_bookmarks_user_folder
    ON bookmarks (user_id, folder_id, created_at DESC);

-- 7. Post Drafts & Scheduled Posts
CREATE TABLE IF NOT EXISTS post_drafts (
    id                  BIGINT PRIMARY KEY,
    author_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    body                TEXT NOT NULL DEFAULT '',
    media_ids           JSONB NOT NULL DEFAULT '[]'::jsonb,
    in_reply_to_post_id BIGINT NULL,
    quote_of_id         BIGINT NULL,
    poll_options        JSONB NOT NULL DEFAULT '[]'::jsonb,
    poll_duration_min   INT NOT NULL DEFAULT 0,
    scheduled_at        TIMESTAMPTZ NULL,
    published_post_id   BIGINT NULL,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_post_drafts_author
    ON post_drafts (author_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS idx_post_drafts_scheduled_pending
    ON post_drafts (scheduled_at ASC)
    WHERE scheduled_at IS NOT NULL AND published_post_id IS NULL;

-- 8. Curated Lists & Pinned Lists
CREATE TABLE IF NOT EXISTS lists (
    id           BIGINT PRIMARY KEY,
    owner_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         VARCHAR(50) NOT NULL,
    description  VARCHAR(160) NOT NULL DEFAULT '',
    is_private   BOOLEAN NOT NULL DEFAULT FALSE,
    member_count INT NOT NULL DEFAULT 0 CHECK (member_count >= 0),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_lists_owner
    ON lists (owner_id, id DESC);

CREATE TABLE IF NOT EXISTS list_members (
    list_id  BIGINT NOT NULL REFERENCES lists(id) ON DELETE CASCADE,
    user_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    added_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (list_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_list_members_user
    ON list_members (user_id);

CREATE TABLE IF NOT EXISTS user_pinned_lists (
    user_id   BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    list_id   BIGINT NOT NULL REFERENCES lists(id) ON DELETE CASCADE,
    position  SMALLINT NOT NULL DEFAULT 0,
    pinned_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, list_id)
);

-- 9. Starter Packs
CREATE TABLE IF NOT EXISTS starter_packs (
    id           BIGINT PRIMARY KEY,
    slug         VARCHAR(64) UNIQUE NOT NULL,
    owner_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         VARCHAR(60) NOT NULL,
    description  VARCHAR(200) NOT NULL DEFAULT '',
    member_count INT NOT NULL DEFAULT 0 CHECK (member_count >= 0),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_starter_packs_owner
    ON starter_packs (owner_id, id DESC);

CREATE TABLE IF NOT EXISTS starter_pack_members (
    pack_id  BIGINT NOT NULL REFERENCES starter_packs(id) ON DELETE CASCADE,
    user_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    added_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (pack_id, user_id)
);

-- 10. Direct Messages (1:1 Conversations & Messages)
CREATE TABLE IF NOT EXISTS dm_conversations (
    id                  BIGINT PRIMARY KEY,
    user_a_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user_b_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    last_message_id     BIGINT NULL,
    last_message_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    user_a_last_read_id BIGINT NOT NULL DEFAULT 0,
    user_b_last_read_id BIGINT NOT NULL DEFAULT 0,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (user_a_id < user_b_id),
    UNIQUE (user_a_id, user_b_id)
);

CREATE INDEX IF NOT EXISTS idx_dm_conversations_user_a
    ON dm_conversations (user_a_id, last_message_at DESC);

CREATE INDEX IF NOT EXISTS idx_dm_conversations_user_b
    ON dm_conversations (user_b_id, last_message_at DESC);

CREATE TABLE IF NOT EXISTS dm_messages (
    id              BIGINT PRIMARY KEY,
    conversation_id BIGINT NOT NULL REFERENCES dm_conversations(id) ON DELETE CASCADE,
    sender_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    body            VARCHAR(1000) NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_dm_messages_conversation
    ON dm_messages (conversation_id, id DESC);

-- 11. Timeline Reading Position Markers
CREATE TABLE IF NOT EXISTS user_timeline_markers (
    user_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    feed_key          VARCHAR(32) NOT NULL,
    last_read_post_id BIGINT NOT NULL,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, feed_key)
);

-- 12. Expand notifications.type CHECK constraint to include 'FOLLOW_REQUEST'
DO $$
DECLARE
    c RECORD;
BEGIN
    FOR c IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'notifications'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) LIKE '%type%'
    LOOP
        EXECUTE format('ALTER TABLE notifications DROP CONSTRAINT IF EXISTS %I', c.conname);
    END LOOP;

    ALTER TABLE notifications
        ADD CONSTRAINT notifications_type_check
        CHECK (type IN ('REPLY', 'REPOST', 'QUOTE', 'LIKE', 'MENTION', 'FOLLOW', 'FOLLOW_REQUEST'));
END $$;
