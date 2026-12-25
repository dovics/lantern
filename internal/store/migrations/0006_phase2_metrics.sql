-- 0006_phase2_metrics: Phase 2 service catalog fingerprint fields, network
-- health, DNS, speed and IPv6 exposure observation.
--
-- Append-only migration; 0001-0005 are never modified. Existing databases
-- upgrade in place: the new device columns get empty/zero defaults and the
-- new tables are created empty.

-- Service catalog fingerprint (persisted from the HTTP header probe that runs
-- during discovery scans only). http_port is the port the title/server came
-- from; 0 when no HTTP hint was captured.
ALTER TABLE devices ADD COLUMN http_title TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN http_server TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN http_port INTEGER NOT NULL DEFAULT 0;

-- Network health: monitored targets (gateway + key LAN devices) and samples.
-- device_id references devices(id) so deleting a device cascades its target.
CREATE TABLE IF NOT EXISTS health_targets (
    device_id  INTEGER PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    ip         TEXT    NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS health_samples (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    target_ip  TEXT    NOT NULL,
    device_id  INTEGER,
    ts         INTEGER NOT NULL,
    sent       INTEGER NOT NULL DEFAULT 0,
    lost       INTEGER NOT NULL DEFAULT 0,
    rtt_min_ms REAL,
    rtt_avg_ms REAL,
    rtt_max_ms REAL,
    jitter_ms  REAL,
    source     TEXT    NOT NULL DEFAULT 'icmp'
);
CREATE INDEX IF NOT EXISTS idx_health_samples_ip_ts ON health_samples(target_ip, ts);
CREATE INDEX IF NOT EXISTS idx_health_samples_device_ts ON health_samples(device_id, ts);

-- DNS resolution test samples.
CREATE TABLE IF NOT EXISTS dns_samples (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,
    domain      TEXT    NOT NULL,
    resolver    TEXT    NOT NULL DEFAULT '',
    ok          INTEGER NOT NULL DEFAULT 0,
    duration_ms REAL    NOT NULL DEFAULT 0,
    ips         TEXT    NOT NULL DEFAULT '[]',
    error       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_dns_samples_domain_ts ON dns_samples(domain, ts);

-- Speed test samples.
CREATE TABLE IF NOT EXISTS speed_samples (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,
    url         TEXT    NOT NULL DEFAULT '',
    bytes       INTEGER NOT NULL DEFAULT 0,
    duration_ms REAL    NOT NULL DEFAULT 0,
    ttfb_ms     REAL    NOT NULL DEFAULT 0,
    mbps        REAL    NOT NULL DEFAULT 0,
    ok          INTEGER NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_speed_samples_ts ON speed_samples(ts);

-- IPv6 exposure snapshots (JSON documents).
CREATE TABLE IF NOT EXISTS ipv6_snapshots (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    ts   INTEGER NOT NULL,
    json TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ipv6_snapshots_ts ON ipv6_snapshots(ts);
