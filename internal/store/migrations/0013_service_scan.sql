-- 0013_service_scan: on-demand service rescan (ports_scanned_at) and mDNS SRV
-- service instances (mdns_services).
--
-- Append-only migration; 0001-0012 are never modified. Existing databases
-- upgrade in place: every existing row gets ports_scanned_at = 0 (never
-- port-scanned) and mdns_services = '[]'. Reopening is idempotent.
--
--   devices.ports_scanned_at  unix seconds of the last successful quick/full
--                             port fingerprint (0 = never scanned)
--   devices.mdns_services     JSON array of mDNS SRV service instances:
--                             [{"service":"ssh","port":22,"name":"..."}]
--                             (deduplicated, capped at 32; '[]' when none)
ALTER TABLE devices ADD COLUMN ports_scanned_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN mdns_services TEXT NOT NULL DEFAULT '[]';
