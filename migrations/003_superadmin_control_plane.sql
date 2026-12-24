-- Tersewire Superadmin Control Plane, Policies, Reports & Audit Logs
-- Strictly self-hosted, zero external services, zero public badges/checkmarks, zero user analytics.

-- 1. Instance Policies JSONB column on singleton instance_settings
ALTER TABLE instance_settings
    ADD COLUMN IF NOT EXISTS config_json JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 2. Expand internal users.role CHECK constraint to ('user', 'moderator', 'superadmin')
-- Idempotent across fresh and upgraded databases; role is strictly internal authorization.
DO $$
DECLARE
    c RECORD;
BEGIN
    FOR c IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'users'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) LIKE '%role%'
    LOOP
        EXECUTE format('ALTER TABLE users DROP CONSTRAINT IF EXISTS %I', c.conname);
    END LOOP;

    ALTER TABLE users
        ADD CONSTRAINT users_role_check
        CHECK (role IN ('user', 'moderator', 'superadmin'));
END $$;

-- 3. Moderation Reports Queue
CREATE TABLE IF NOT EXISTS reports (
    id              BIGINT PRIMARY KEY,
    reporter_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    target_user_id  BIGINT NULL REFERENCES users(id) ON DELETE CASCADE,
    target_post_id  BIGINT NULL REFERENCES posts(id) ON DELETE SET NULL,
    reason          VARCHAR(32) NOT NULL CHECK (reason IN ('spam', 'harassment', 'impersonation', 'illegal', 'other')),
    details         VARCHAR(500) NOT NULL DEFAULT '',
    status          VARCHAR(16) NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'dismissed')),
    resolved_by     BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    resolution_note VARCHAR(300) NOT NULL DEFAULT '',
    resolved_at     TIMESTAMPTZ NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_reports_status_id
    ON reports (status, id DESC);

-- 4. Superadmin & Moderation Audit Trail
CREATE TABLE IF NOT EXISTS admin_audit_logs (
    id           BIGINT PRIMARY KEY,
    actor_id     BIGINT NOT NULL,
    actor_handle VARCHAR(30) NOT NULL,
    action       VARCHAR(64) NOT NULL,
    target_type  VARCHAR(32) NOT NULL DEFAULT '',
    target_id    VARCHAR(128) NOT NULL DEFAULT '',
    summary      TEXT NOT NULL,
    details      JSONB NOT NULL DEFAULT '{}'::jsonb,
    ip_address   VARCHAR(64) NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_admin_audit_logs_id
    ON admin_audit_logs (id DESC);

CREATE INDEX IF NOT EXISTS idx_admin_audit_logs_action_id
    ON admin_audit_logs (action, id DESC);
