// Package config loads LANtern runtime configuration from environment
// variables, falling back to local-development defaults.
package config

import (
	"os"
	"strings"
)

// Config is the resolved runtime configuration.
type Config struct {
	// Addr is the HTTP listen address (LANTERN_ADDR). Default ":8080".
	Addr string
	// DBPath is the SQLite database file path (LANTERN_DB).
	// Default "./data/lantern.db"; containers set LANTERN_DB=/data/lantern.db.
	DBPath string
	// DataDir is where LANtern keeps non-DB state such as config (LANTERN_DATA_DIR).
	DataDir string
}

// Load reads configuration from the process environment.
func Load() Config {
	db := envOr("LANTERN_DB", "./data/lantern.db")
	cfg := Config{
		Addr:   envOr("LANTERN_ADDR", ":8080"),
		DBPath: db,
	}
	// Default the data dir to the DB file's directory so that mounting /data
	// catches everything LANtern persists.
	if dir := os.Getenv("LANTERN_DATA_DIR"); dir != "" {
		cfg.DataDir = dir
	} else if i := strings.LastIndex(db, "/"); i > 0 {
		cfg.DataDir = db[:i]
	} else {
		cfg.DataDir = "."
	}
	return cfg
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
