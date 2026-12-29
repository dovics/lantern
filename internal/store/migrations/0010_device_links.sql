-- 0010_device_links: automatic LAN <-> Tailscale device association.
--
-- Append-only migration; 0001-0009 are never modified. Existing databases
-- upgrade in place: devices gets an empty cur_addr column and device_links is
-- created empty (no associations until the first monitor recompute).
--
-- cur_addr stores the raw Tailscale CurAddr of a tailnet node (for example
-- "192.168.1.49:41641" when the peer is directly reachable on the LAN, a
-- public IP:port, or '' for DERP relay). Only tailnet devices use it.
--
-- device_links keeps at most one active link per LAN device and per tailnet
-- device (partial unique indexes where manual_blocked = 0). A manual "unlink"
-- is stored as a manual_blocked = 1 row for the exact (lan, tailnet) pair: it
-- forbids the auto matcher from re-linking that pair while leaving both
-- devices free to link with other devices.
--
-- source:     auto_cur_addr | auto_hostname | auto_similar | manual
-- confidence: strong | weak
CREATE TABLE IF NOT EXISTS device_links (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    lan_device_id    INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    tailnet_device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    source           TEXT    NOT NULL,
    confidence       TEXT    NOT NULL,
    reason           TEXT    NOT NULL DEFAULT '',
    manual_blocked   INTEGER NOT NULL DEFAULT 0,
    created_at       INTEGER NOT NULL DEFAULT 0,
    updated_at       INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_device_links_pair
    ON device_links(lan_device_id, tailnet_device_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_device_links_active_lan
    ON device_links(lan_device_id) WHERE manual_blocked = 0;
CREATE UNIQUE INDEX IF NOT EXISTS idx_device_links_active_tailnet
    ON device_links(tailnet_device_id) WHERE manual_blocked = 0;
CREATE INDEX IF NOT EXISTS idx_device_links_tailnet
    ON device_links(tailnet_device_id);

ALTER TABLE devices ADD COLUMN cur_addr TEXT NOT NULL DEFAULT '';
