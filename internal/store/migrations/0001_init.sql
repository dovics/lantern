-- 0001_init: LANtern core schema.
--
-- Tables: devices, device_events, port_mappings, notifications, settings.
-- Timestamps are unix seconds (UTC) unless noted otherwise.

CREATE TABLE IF NOT EXISTS devices (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    mac         TEXT    NOT NULL UNIQUE,
    ip          TEXT    NOT NULL DEFAULT '',
    hostname    TEXT    NOT NULL DEFAULT '',
    name        TEXT    NOT NULL DEFAULT '',          -- user-assigned friendly name
    note        TEXT    NOT NULL DEFAULT '',
    vendor      TEXT    NOT NULL DEFAULT '',
    type        TEXT    NOT NULL DEFAULT 'unknown',   -- router|computer|phone|iot|printer|nas|unknown
    online      INTEGER NOT NULL DEFAULT 0,           -- 0/1
    is_gateway  INTEGER NOT NULL DEFAULT 0,           -- 0/1
    services    TEXT    NOT NULL DEFAULT '[]',        -- JSON array of service labels
    first_seen  INTEGER NOT NULL DEFAULT 0,
    last_seen   INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL DEFAULT 0,
    updated_at  INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_devices_ip ON devices(ip);
CREATE INDEX IF NOT EXISTS idx_devices_online ON devices(online);

-- Online/offline transitions and other notable per-device events (history).
CREATE TABLE IF NOT EXISTS device_events (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id   INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL,                     -- online|offline|seen|note
    detail      TEXT    NOT NULL DEFAULT '',
    occurred_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_device_events_device_time ON device_events(device_id, occurred_at DESC);

-- UPnP / manual port forwarding entries.
CREATE TABLE IF NOT EXISTS port_mappings (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id      INTEGER REFERENCES devices(id) ON DELETE SET NULL,
    name           TEXT    NOT NULL DEFAULT '',       -- description shown by the router
    protocol       TEXT    NOT NULL DEFAULT 'TCP' CHECK (protocol IN ('TCP', 'UDP')),
    external_port  INTEGER NOT NULL,
    internal_port  INTEGER NOT NULL,
    internal_ip    TEXT    NOT NULL,
    enabled        INTEGER NOT NULL DEFAULT 1,
    lease_duration INTEGER NOT NULL DEFAULT 0,        -- seconds; 0 = permanent
    source         TEXT    NOT NULL DEFAULT 'upnp',   -- upnp|manual
    created_at     INTEGER NOT NULL DEFAULT 0,
    updated_at     INTEGER NOT NULL DEFAULT 0,
    UNIQUE (protocol, external_port)
);

CREATE INDEX IF NOT EXISTS idx_port_mappings_device ON port_mappings(device_id);

-- In-app notification center items (pushed to the UI over SSE).
CREATE TABLE IF NOT EXISTS notifications (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL DEFAULT 'info',       -- info|new_device|public_ip|upnp|system
    title      TEXT    NOT NULL,
    body       TEXT    NOT NULL DEFAULT '',
    device_id  INTEGER REFERENCES devices(id) ON DELETE SET NULL,
    read_at    INTEGER,                               -- NULL = unread
    created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_notifications_read ON notifications(read_at, created_at DESC);

-- Key/value application settings (JSON-encoded values).
CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0
);
