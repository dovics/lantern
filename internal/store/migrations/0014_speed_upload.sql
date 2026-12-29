-- 0014_speed_upload: upload (上行) speed test columns on speed_samples.
--
-- Append-only migration; 0001-0013 are never modified. Existing databases
-- upgrade in place: every existing row gets 0/''/0 defaults, which the API
-- reports as "up_ok": null (upload not measured for this sample). A tested
-- upload always has up_ok = 1 or a non-empty up_error (or partial bytes /
-- duration > 0 when it failed mid-transfer).
--
--   speed_samples.up_bytes        bytes actually uploaded
--   speed_samples.up_duration_ms  full upload request duration (includes TTFB)
--   speed_samples.up_ttfb_ms      time until response headers
--   speed_samples.up_mbps         upload throughput = up_bytes*8/duration/1e6
--   speed_samples.up_ok           1 = upload succeeded
--   speed_samples.up_error        failure reason ('' on success / not tested)
ALTER TABLE speed_samples ADD COLUMN up_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_duration_ms REAL NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_ttfb_ms REAL NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_mbps REAL NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_ok INTEGER NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_error TEXT NOT NULL DEFAULT '';
