-- 012_resend_channel.sql — Resend as a notification channel kind.
--
-- Channels gain kind 'resend' and a sender column: the Resend API needs the
-- verified "from" address next to the recipient, and the API key travels in the
-- existing secret_ciphertext (AES-GCM, same envelope as the Telegram token).
--
-- SQLite cannot ALTER a CHECK constraint, so the table is rebuilt (the documented
-- recipe). PRAGMA foreign_keys=OFF must run OUTSIDE the migration transaction —
-- the engine detects it below and applies it on the migration connection.

PRAGMA foreign_keys=OFF;

-- sqlite:begin
CREATE TABLE monitoring_channels_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('email','telegram','resend')),
    destination TEXT NOT NULL,
    sender TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
    secret_ciphertext TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
INSERT INTO monitoring_channels_new(id, account_id, name, kind, destination, sender, enabled, secret_ciphertext, created_at, updated_at)
    SELECT id, account_id, name, kind, destination, '', enabled, secret_ciphertext, created_at, updated_at FROM monitoring_channels;
DROP TABLE monitoring_channels;
ALTER TABLE monitoring_channels_new RENAME TO monitoring_channels;
CREATE INDEX IF NOT EXISTS idx_monitoring_channels_account ON monitoring_channels(account_id, id);
PRAGMA foreign_keys=ON;
-- sqlite:end

-- pg:begin
ALTER TABLE monitoring_channels DROP CONSTRAINT IF EXISTS monitoring_channels_kind_check;
ALTER TABLE monitoring_channels ADD CONSTRAINT monitoring_channels_kind_check CHECK(kind IN ('email','telegram','resend'));
ALTER TABLE monitoring_channels ADD COLUMN IF NOT EXISTS sender TEXT NOT NULL DEFAULT '';
-- pg:end
