-- 0008_topology_boards: user-defined topology boards (custom canvases).
--
-- Append-only migration; 0001-0007 are never modified. Existing databases
-- upgrade in place: topology_boards is created empty and all existing rows
-- are untouched.
--
-- positions is a JSON object mapping device id (decimal string, e.g. "7")
-- to canvas coordinates {"x": number, "y": number}. Unknown device ids are
-- preserved as-is; the frontend filters them against the current device list.
CREATE TABLE IF NOT EXISTS topology_boards (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  positions TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
