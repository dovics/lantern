-- 0011_device_merges: automatic + manual LAN duplicate-device merge groups.
--
-- Append-only migration; 0001-0010 are never modified. Existing databases
-- upgrade in place: device_merges is created empty (no merges until the first
-- monitor recompute).
--
-- LAN devices are still keyed by MAC and every row is kept (ARP/probe/history
-- continues per MAC). A merge group is a star: one primary_device_id with one
-- or more merged_device_id rows. Active rows (manual_blocked = 0) are unique
-- on merged_device_id (a device belongs to at most one group) and on the
-- ordered pair (primary_device_id, merged_device_id); primary_device_id and
-- merged_device_id must differ.
--
-- A manual "unlink" is stored as a manual_blocked = 1 row for the exact
-- (primary_device_id, merged_device_id) pair given by the user: it forbids
-- the automatic matcher from merging that pair again while leaving both
-- devices free to merge with other devices. The matcher treats a blocked row
-- as an unordered pair (either orientation).
--
-- source:     auto_model_hostname | auto_hostname_services |
--             auto_model_services | auto_hostname | manual
-- confidence: strong | weak
CREATE TABLE IF NOT EXISTS device_merges (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    primary_device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    merged_device_id  INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    source            TEXT    NOT NULL,
    confidence        TEXT    NOT NULL,
    reason            TEXT    NOT NULL DEFAULT '',
    manual_blocked    INTEGER NOT NULL DEFAULT 0,
    created_at        INTEGER NOT NULL DEFAULT 0,
    updated_at        INTEGER NOT NULL DEFAULT 0,
    CHECK (primary_device_id <> merged_device_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_device_merges_pair
    ON device_merges(primary_device_id, merged_device_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_device_merges_active_merged
    ON device_merges(merged_device_id) WHERE manual_blocked = 0;
CREATE INDEX IF NOT EXISTS idx_device_merges_active_primary
    ON device_merges(primary_device_id) WHERE manual_blocked = 0;
CREATE INDEX IF NOT EXISTS idx_device_merges_merged
    ON device_merges(merged_device_id);
