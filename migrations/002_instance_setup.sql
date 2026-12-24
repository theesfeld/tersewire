-- Tersewire Instance Setup, Runtime Settings, Internal Roles & Invite Codes
-- Idempotent migration: strictly self-hosted, zero badges/checkmarks, zero user analytics.

-- 1. Singleton Instance Settings (id = 1)
CREATE TABLE IF NOT EXISTS instance_settings (
    id                 SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    setup_completed    BOOLEAN NOT NULL DEFAULT FALSE,
    instance_name      VARCHAR(60) NOT NULL DEFAULT 'Tersewire',
    public_url         TEXT NOT NULL DEFAULT '',
    public_domain      VARCHAR(255) NOT NULL DEFAULT '',
    max_post_chars     INT NOT NULL DEFAULT 256 CHECK (max_post_chars BETWEEN 64 AND 512),
    registration_mode  VARCHAR(20) NOT NULL DEFAULT 'open' CHECK (registration_mode IN ('open', 'invite_only', 'closed')),
    trust_proxy        BOOLEAN NOT NULL DEFAULT FALSE,
    auto_tls           BOOLEAN NOT NULL DEFAULT FALSE,
    setup_completed_at TIMESTAMPTZ NULL,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO instance_settings (id)
VALUES (1)
ON CONFLICT (id) DO NOTHING;

-- 2. Internal User Authorization Role & Suspension Timestamp
-- role ('user' | 'superadmin') is strictly internal authorization and NEVER rendered as a badge or checkmark.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS role VARCHAR(16) NOT NULL DEFAULT 'user' CHECK (role IN ('user', 'superadmin'));

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS suspended_at TIMESTAMPTZ NULL;

CREATE INDEX IF NOT EXISTS idx_users_role_privileged
    ON users (role)
    WHERE role <> 'user';

CREATE INDEX IF NOT EXISTS idx_users_suspended
    ON users (suspended_at)
    WHERE suspended_at IS NOT NULL;

-- 3. Invite Codes (for invite_only registration mode)
CREATE TABLE IF NOT EXISTS invite_codes (
    code       VARCHAR(32) PRIMARY KEY,
    created_by BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    note       VARCHAR(120) NOT NULL DEFAULT '',
    max_uses   INT NOT NULL DEFAULT 1 CHECK (max_uses >= 1),
    use_count  INT NOT NULL DEFAULT 0 CHECK (use_count >= 0),
    expires_at TIMESTAMPTZ NULL,
    revoked_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_invite_codes_created_at
    ON invite_codes (created_at DESC);
