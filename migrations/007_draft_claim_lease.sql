-- Tersewire Round 2 Pass 2: Lease-based scheduled draft claiming
-- Allows scheduled publishing to commit a short claim lease before invoking
-- publishFn so no PostgreSQL transaction or row lock is held across external writes.
-- 100% idempotent across fresh and upgraded PostgreSQL 16 databases.

ALTER TABLE post_drafts
    ADD COLUMN IF NOT EXISTS claimed_at TIMESTAMPTZ;

DROP INDEX IF EXISTS idx_post_drafts_scheduled_active;
CREATE INDEX IF NOT EXISTS idx_post_drafts_scheduled_active
    ON post_drafts (scheduled_at ASC, id ASC)
    INCLUDE (claimed_at)
    WHERE scheduled_at IS NOT NULL AND published_post_id IS NULL AND failed_at IS NULL;
