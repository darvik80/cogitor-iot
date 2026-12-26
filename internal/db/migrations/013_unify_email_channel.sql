-- 013_unify_email_channel.sql — one email channel kind, transport from config.
--
-- 012 added kind 'resend' with a per-channel sender and API key. Mail is now
-- configured once on the platform (EMAIL_MODE smtp|resend with its sender), so a
-- channel only names a recipient: existing 'resend' rows become 'email' channels,
-- their per-channel key is dropped, and the sender column goes away.
--
-- SQLite cannot ALTER a CHECK constraint or drop a column inside it, so the table
-- is rebuilt (the documented recipe). PRAGMA foreign_keys=OFF must run OUTSIDE the
-- migration transaction — the engine detects it below and applies it on the
-- migration connection.

PRAGMA foreign_keys=OFF;

-- sqlite:begin
CREATE TABLE monitoring_channels_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('email','telegram')),
    destination TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
    secret_ciphertext TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
INSERT INTO monitoring_channels_new(id, account_id, name, kind, destination, enabled, secret_ciphertext, created_at, updated_at)
    SELECT id, account_id, name,
           CASE kind WHEN 'resend' THEN 'email' ELSE kind END,
           destination, enabled,
           CASE kind WHEN 'resend' THEN '' ELSE secret_ciphertext END,
           created_at, updated_at
    FROM monitoring_channels;
DROP TABLE monitoring_channels;
ALTER TABLE monitoring_channels_new RENAME TO monitoring_channels;
CREATE INDEX IF NOT EXISTS idx_monitoring_channels_account ON monitoring_channels(account_id, id);
PRAGMA foreign_keys=ON;
-- sqlite:end

-- pg:begin
ALTER TABLE monitoring_channels DROP CONSTRAINT IF EXISTS monitoring_channels_kind_check;
UPDATE monitoring_channels SET kind='email', secret_ciphertext='' WHERE kind='resend';
ALTER TABLE monitoring_channels ADD CONSTRAINT monitoring_channels_kind_check CHECK(kind IN ('email','telegram'));
ALTER TABLE monitoring_channels DROP COLUMN IF EXISTS sender;
-- pg:end
