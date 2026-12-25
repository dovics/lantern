-- 0002_core_stats: device statistics, IP history and event metadata.
--
-- Append-only migration; 0001 is never modified.
--   devices.online_since    start of the current online session (0 = offline)
--   devices.uptime_seconds  cumulative *completed* online seconds; the API adds
--                           the current session's (now - online_since) when online
--   devices.disconnects     count of online -> offline transitions
--   devices.type_source     ''/auto (inferred) or 'manual' (user pinned)
--   device_events.meta      optional JSON blob for structured event detail
--   device_ips              IP history per device (a MAC may use several IPs)

ALTER TABLE devices ADD COLUMN online_since INTEGER NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN uptime_seconds INTEGER NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN disconnects INTEGER NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN type_source TEXT NOT NULL DEFAULT '';

ALTER TABLE device_events ADD COLUMN meta TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS device_ips (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id  INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    ip         TEXT    NOT NULL,
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    UNIQUE (device_id, ip)
);

CREATE INDEX IF NOT EXISTS idx_device_ips_device ON device_ips(device_id, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_device_ips_ip ON device_ips(ip);

CREATE INDEX IF NOT EXISTS idx_device_events_device_id ON device_events(device_id, id DESC);
