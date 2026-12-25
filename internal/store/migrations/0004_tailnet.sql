-- 0004_tailnet: Tailscale tailnet nodes as first-class devices.
--
-- Append-only migration; 0001..0003 are never modified.
--
-- Tailnet peers have no LAN MAC and are keyed by their stable Tailscale node
-- id (tailnet_id). The devices table is rebuilt so MAC uniqueness applies only
-- to LAN devices (partial unique index) and tailnet devices are unique by
-- tailnet_id. Existing rows migrate as network='lan' with tailnet_id=''.
-- The migration runner disables PRAGMA foreign_keys during the pass so child
-- tables (device_events, device_ips, notifications, port_mappings,
-- upnp_owned_mappings) keep referencing the new "devices" table.
--
-- New columns:
--   devices.network            'lan' (default) | 'tailnet'
--   devices.tailnet_id         stable Tailscale peer ID ('' for LAN devices)
--   devices.tailnet_dns_name   MagicDNS name without the trailing dot
--   devices.os                 OS reported by Tailscale (linux/windows/macOS/iOS/...)
--   devices.exit_node          1 when the node is currently used as an exit node
--   devices.tags               JSON array of Tailscale ACL tags

CREATE TABLE devices_new (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    mac              TEXT    NOT NULL DEFAULT '',
    ip               TEXT    NOT NULL DEFAULT '',
    hostname         TEXT    NOT NULL DEFAULT '',
    name             TEXT    NOT NULL DEFAULT '',
    note             TEXT    NOT NULL DEFAULT '',
    vendor           TEXT    NOT NULL DEFAULT '',
    type             TEXT    NOT NULL DEFAULT 'unknown',
    online           INTEGER NOT NULL DEFAULT 0,
    is_gateway       INTEGER NOT NULL DEFAULT 0,
    services         TEXT    NOT NULL DEFAULT '[]',
    first_seen       INTEGER NOT NULL DEFAULT 0,
    last_seen        INTEGER NOT NULL DEFAULT 0,
    created_at       INTEGER NOT NULL DEFAULT 0,
    updated_at       INTEGER NOT NULL DEFAULT 0,
    online_since     INTEGER NOT NULL DEFAULT 0,
    uptime_seconds   INTEGER NOT NULL DEFAULT 0,
    disconnects      INTEGER NOT NULL DEFAULT 0,
    type_source      TEXT    NOT NULL DEFAULT '',
    network          TEXT    NOT NULL DEFAULT 'lan',
    tailnet_id       TEXT    NOT NULL DEFAULT '',
    tailnet_dns_name TEXT    NOT NULL DEFAULT '',
    os               TEXT    NOT NULL DEFAULT '',
    exit_node        INTEGER NOT NULL DEFAULT 0,
    tags             TEXT    NOT NULL DEFAULT '[]'
);

INSERT INTO devices_new (
    id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services,
    first_seen, last_seen, created_at, updated_at, online_since, uptime_seconds,
    disconnects, type_source, network, tailnet_id, tailnet_dns_name, os, exit_node, tags
)
SELECT
    id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services,
    first_seen, last_seen, created_at, updated_at, online_since, uptime_seconds,
    disconnects, type_source, 'lan', '', '', '', 0, '[]'
FROM devices;

DROP TABLE devices;
ALTER TABLE devices_new RENAME TO devices;

-- LAN devices remain unique by MAC; tailnet devices by their stable node id.
CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_lan_mac ON devices(mac) WHERE network = 'lan';
CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_tailnet_id ON devices(tailnet_id) WHERE network = 'tailnet';
CREATE INDEX IF NOT EXISTS idx_devices_ip ON devices(ip);
CREATE INDEX IF NOT EXISTS idx_devices_online ON devices(online);
CREATE INDEX IF NOT EXISTS idx_devices_network ON devices(network);
