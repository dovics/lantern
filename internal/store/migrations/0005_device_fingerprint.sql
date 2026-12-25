-- 0005_device_fingerprint: device classification evidence and scan fingerprint.
--
-- Append-only migration; 0001-0004 are never modified. Runs after 0004_tailnet
-- (the table rebuild preserves these columns for databases that already have
-- them applied; fresh/0003 databases get them added here).
--   devices.type_reason  short Chinese explanation of the inferred type
--   devices.open_ports   JSON array of TCP ports found open during fingerprinting
--   devices.model        model name from UPnP/mDNS (e.g. "Huawei EchoLife Series")
--   devices.type_confidence  coarse 0..1 confidence of the inferred type

ALTER TABLE devices ADD COLUMN type_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN open_ports TEXT NOT NULL DEFAULT '[]';
ALTER TABLE devices ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN type_confidence REAL NOT NULL DEFAULT 0;
