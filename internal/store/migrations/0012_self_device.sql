-- 0012_self_device: the host running LANtern as a first-class "本机" device.
--
-- Append-only migration; 0001-0011 are never modified. Existing databases
-- upgrade in place: devices gets is_self = 0 on every existing row (data is
-- untouched) and two partial unique indexes guarantee at most one self row per
-- network ("lan" = the host's LAN interface, "tailnet" = Tailscale Self).
-- Reopening is idempotent (the monitor upserts the self rows on startup).
--
-- is_self: 1 for the LANtern host itself (LAN row: mac = interface MAC,
-- network = 'lan'; Tailscale Self row: tailnet_id = Self.ID, network =
-- 'tailnet'). Self rows are never deletable, never WOL-able, never merged and
-- their LAN<->tailnet association is forced (source = 'self').
ALTER TABLE devices ADD COLUMN is_self INTEGER NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_self_lan
    ON devices(network) WHERE is_self = 1 AND network = 'lan';
CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_self_tailnet
    ON devices(network) WHERE is_self = 1 AND network = 'tailnet';
