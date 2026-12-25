-- 0003_upnp: UPnP owned-mapping ledger.
--
-- Append-only migration; 0001/0002 are never modified.
--
-- upnp_owned_mappings is LANtern's ledger of port mappings that LANtern
-- itself created (or adopted because their description carries the
-- "lantern: " prefix). It drives ownership checks, keep-alive/renewal and
-- rebuild-after-loss reconciliation. Router mappings that are not listed
-- here (Tailscale, ZeroTier, ...) are never modified or deleted automatically.
--
-- Public-IP baseline is stored in the existing settings table under keys
-- "public_ip.current" and "public_ip.since".

CREATE TABLE IF NOT EXISTS upnp_owned_mappings (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    protocol        TEXT    NOT NULL CHECK (protocol IN ('TCP', 'UDP')),
    external_port   INTEGER NOT NULL,
    internal_port   INTEGER NOT NULL,
    internal_ip     TEXT    NOT NULL,
    description     TEXT    NOT NULL DEFAULT '',      -- full router description, e.g. "lantern: nas-web"
    lease_duration  INTEGER NOT NULL DEFAULT 0,       -- seconds; 0 = permanent
    enabled         INTEGER NOT NULL DEFAULT 1,
    device_id       INTEGER REFERENCES devices(id) ON DELETE SET NULL,
    last_applied_at INTEGER NOT NULL DEFAULT 0,       -- last successful AddPortMapping (renew/rebuild)
    created_at      INTEGER NOT NULL DEFAULT 0,
    updated_at      INTEGER NOT NULL DEFAULT 0,
    UNIQUE (protocol, external_port)
);

CREATE INDEX IF NOT EXISTS idx_upnp_owned_mappings_device ON upnp_owned_mappings(device_id);
