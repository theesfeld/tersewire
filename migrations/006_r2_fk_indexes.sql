-- Tersewire Round 2 Foreign Key & Scheduler Index Hardening
-- 100% idempotent across fresh and upgraded PostgreSQL 16 databases.

-- 1. Posts author & reply-target FK indexes
CREATE INDEX IF NOT EXISTS idx_posts_author_id
    ON posts (author_id);

CREATE INDEX IF NOT EXISTS idx_posts_in_reply_to_user_id
    ON posts (in_reply_to_user_id)
    WHERE in_reply_to_user_id IS NOT NULL;

-- 2. Notifications FK cascade indexes (actor_id, post_id)
CREATE INDEX IF NOT EXISTS idx_notifications_actor_id
    ON notifications (actor_id);

CREATE INDEX IF NOT EXISTS idx_notifications_post_id
    ON notifications (post_id)
    WHERE post_id IS NOT NULL;

-- 3. Poll votes, starter pack members, and bookmark folder FK indexes
CREATE INDEX IF NOT EXISTS idx_poll_votes_user_id
    ON poll_votes (user_id);

CREATE INDEX IF NOT EXISTS idx_starter_pack_members_user_id
    ON starter_pack_members (user_id);

CREATE INDEX IF NOT EXISTS idx_bookmarks_folder_id
    ON bookmarks (folder_id)
    WHERE folder_id IS NOT NULL;

-- 4. Active scheduled drafts partial covering index for FOR UPDATE SKIP LOCKED scheduler
CREATE INDEX IF NOT EXISTS idx_post_drafts_scheduled_active
    ON post_drafts (scheduled_at ASC, id ASC)
    WHERE scheduled_at IS NOT NULL AND published_post_id IS NULL AND failed_at IS NULL;

-- 5. Direct messages sender FK index
CREATE INDEX IF NOT EXISTS idx_dm_messages_sender_id
    ON dm_messages (sender_id);

-- 6. Moderation reports FK cascade / lookup indexes
CREATE INDEX IF NOT EXISTS idx_reports_reporter_id
    ON reports (reporter_id);

CREATE INDEX IF NOT EXISTS idx_reports_target_user_id
    ON reports (target_user_id)
    WHERE target_user_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_reports_target_post_id
    ON reports (target_post_id)
    WHERE target_post_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_reports_resolved_by
    ON reports (resolved_by)
    WHERE resolved_by IS NOT NULL;
