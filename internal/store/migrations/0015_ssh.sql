-- 0015: SSH client backend — site login (auth_users/auth_sessions), saved SSH
-- connections (encrypted credentials) and device-to-device transfer records.
-- See docs/superpowers/specs/2026-12-29-ssh-client-design.md §3.

CREATE TABLE IF NOT EXISTS auth_users (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  password_hash TEXT    NOT NULL,
  kdf_salt      BLOB    NOT NULL,          -- 16 bytes, Argon2id salt (KEK derivation)
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_sessions (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  token_hash   TEXT    NOT NULL UNIQUE,    -- hex(SHA-256(token))
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires ON auth_sessions(expires_at);

CREATE TABLE IF NOT EXISTS ssh_connections (
  id                   INTEGER PRIMARY KEY AUTOINCREMENT,
  device_id            INTEGER REFERENCES devices(id) ON DELETE SET NULL, -- nullable: arbitrary host allowed
  name                 TEXT    NOT NULL,               -- display name
  host                 TEXT    NOT NULL,               -- empty = follow associated device
  port                 INTEGER NOT NULL DEFAULT 22,
  username             TEXT    NOT NULL DEFAULT '',
  auth_type            TEXT    NOT NULL DEFAULT 'password' CHECK (auth_type IN ('password','key')),
  secret               BLOB,                           -- AES-256-GCM nonce(12)||ciphertext||tag; NULL = no saved secret
  secret_hint          TEXT    NOT NULL DEFAULT '',    -- "password" or key type like "ed25519"
  host_key_fingerprint TEXT    NOT NULL DEFAULT '',    -- trusted SHA256 fingerprint ("SHA256:...")
  host_key_algo        TEXT    NOT NULL DEFAULT '',
  terminal_type        TEXT    NOT NULL DEFAULT 'xterm-256color',
  default_dir          TEXT    NOT NULL DEFAULT '',
  note                 TEXT    NOT NULL DEFAULT '',
  created_at           INTEGER NOT NULL,
  updated_at           INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ssh_connections_device ON ssh_connections(device_id);

CREATE TABLE IF NOT EXISTS ssh_transfers (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id     INTEGER REFERENCES ssh_connections(id) ON DELETE SET NULL,
  direction         TEXT    NOT NULL CHECK (direction IN ('upload','download','copy','move')),
  src_kind          TEXT    NOT NULL CHECK (src_kind IN ('host','sftp')),
  src_connection_id INTEGER,
  src_path          TEXT    NOT NULL DEFAULT '',
  dst_kind          TEXT    NOT NULL CHECK (dst_kind IN ('host','sftp')),
  dst_connection_id INTEGER,
  dst_path          TEXT    NOT NULL DEFAULT '',
  kind              TEXT    NOT NULL DEFAULT 'file' CHECK (kind IN ('file','dir')),
  total_bytes       INTEGER NOT NULL DEFAULT 0,
  transferred_bytes INTEGER NOT NULL DEFAULT 0,
  status            TEXT    NOT NULL DEFAULT 'running' CHECK (status IN ('running','done','failed','canceled')),
  error             TEXT    NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL,
  finished_at       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ssh_transfers_created ON ssh_transfers(created_at DESC);
