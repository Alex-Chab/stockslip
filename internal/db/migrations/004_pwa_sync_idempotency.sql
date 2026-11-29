-- PWA Offline Sync Idempotency Log
-- Ensures retried offline barcode scans never double-count document or stock-take quantities.

CREATE TABLE IF NOT EXISTS pwa_sync_events (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL,
    action_type TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_pwa_sync_events_account_created
    ON pwa_sync_events(account_id, created_at DESC);
