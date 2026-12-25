-- 0007_phase3_security_webhooks: Phase 3 passive ARP security events,
-- public-exposure snapshots (stored in settings) and outbound webhooks.
--
-- Append-only migration; 0001-0006 are never modified. Existing databases
-- upgrade in place: new tables are created empty.

-- Passive ARP/security observations: ip_conflict, gateway_mac_changed,
-- rogue_router, arp_anomaly, multi_ip, accepted_gateway. Retained 30 days.
CREATE TABLE IF NOT EXISTS security_events (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    ts       INTEGER NOT NULL,
    kind     TEXT    NOT NULL,
    severity TEXT    NOT NULL,               -- info | low | medium | high
    ip       TEXT    NOT NULL DEFAULT '',
    mac      TEXT    NOT NULL DEFAULT '',
    detail   TEXT    NOT NULL DEFAULT '',
    meta     TEXT    NOT NULL DEFAULT '{}',  -- structured JSON detail
    acked_at INTEGER                        -- NULL = unacknowledged
);
CREATE INDEX IF NOT EXISTS idx_security_events_ts ON security_events(ts DESC);
CREATE INDEX IF NOT EXISTS idx_security_events_kind_ts ON security_events(kind, ts DESC);
CREATE INDEX IF NOT EXISTS idx_security_events_severity_ts ON security_events(severity, ts DESC);

-- Outbound webhook endpoints. events is a JSON array of subscribed webhook
-- event names ("[]" or ["*"] means all events). secret is the HMAC-SHA256 key
-- (never returned by the API in plaintext).
CREATE TABLE IF NOT EXISTS webhooks (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT    NOT NULL,
    url              TEXT    NOT NULL,
    secret           TEXT    NOT NULL DEFAULT '',
    events           TEXT    NOT NULL DEFAULT '[]',
    enabled          INTEGER NOT NULL DEFAULT 1,
    created_at       INTEGER NOT NULL DEFAULT 0,
    updated_at       INTEGER NOT NULL DEFAULT 0,
    last_status      INTEGER NOT NULL DEFAULT 0,
    last_error       TEXT    NOT NULL DEFAULT '',
    last_delivery_at INTEGER NOT NULL DEFAULT 0,
    fail_count       INTEGER NOT NULL DEFAULT 0,
    next_retry_at    INTEGER NOT NULL DEFAULT 0
);

-- Recent webhook delivery attempts (retained 7 days), per webhook.
CREATE TABLE IF NOT EXISTS webhook_deliveries (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    webhook_id  INTEGER NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
    delivery_id TEXT    NOT NULL DEFAULT '',
    event       TEXT    NOT NULL,
    attempt     INTEGER NOT NULL DEFAULT 0,
    status      INTEGER NOT NULL DEFAULT 0,
    ok          INTEGER NOT NULL DEFAULT 0,
    duration_ms REAL    NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_webhook ON webhook_deliveries(webhook_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_created ON webhook_deliveries(created_at);
