package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigration0014UpgradesV13DBWithData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v13.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Existing rows: one successful download-only sample (pre-upload era) and
	// one failed sample.
	if err := st.InsertSpeedSample(ctx, SpeedSample{
		TS: 100, URL: "http://mirrors.aliyun.com/x", Bytes: 5000000,
		DurationMS: 1500, TTFBMS: 20, Mbps: 26.6, OK: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertSpeedSample(ctx, SpeedSample{
		TS: 200, URL: "http://mirrors.aliyun.com/x", OK: false, Error: "HTTP 404",
	}); err != nil {
		t.Fatal(err)
	}
	// Roll back to v13: rebuild speed_samples without the 0014 columns.
	if _, err := st.DB().Exec(`CREATE TABLE speed_samples_v13 (
		id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, url TEXT NOT NULL DEFAULT '',
		bytes INTEGER NOT NULL DEFAULT 0, duration_ms REAL NOT NULL DEFAULT 0, ttfb_ms REAL NOT NULL DEFAULT 0,
		mbps REAL NOT NULL DEFAULT 0, ok INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO speed_samples_v13 (id, ts, url, bytes, duration_ms, ttfb_ms, mbps, ok, error)
		SELECT id, ts, url, bytes, duration_ms, ttfb_ms, mbps, ok, error FROM speed_samples`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE speed_samples`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`ALTER TABLE speed_samples_v13 RENAME TO speed_samples`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE INDEX IF NOT EXISTS idx_speed_samples_ts ON speed_samples(ts)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 14`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v13 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 15 {
		t.Fatalf("schema version = %d, want 15", version)
	}
	// Existing rows survive with zero upload columns: not tested.
	rows, err := st2.ListSpeedSamples(ctx, 0, 1000)
	if err != nil || len(rows) != 2 {
		t.Fatalf("samples after upgrade = %d err=%v", len(rows), err)
	}
	if rows[0].TS != 100 || rows[0].Mbps != 26.6 || !rows[0].OK || rows[0].Error != "" {
		t.Errorf("old sample changed: %+v", rows[0])
	}
	if rows[0].UploadTested() || rows[1].UploadTested() {
		t.Errorf("old rows must not look upload-tested: %+v %+v", rows[0], rows[1])
	}
	if rows[0].UpBytes != 0 || rows[0].UpMbps != 0 || rows[1].UpError != "" {
		t.Errorf("old rows upload defaults: %+v %+v", rows[0], rows[1])
	}
	// New upload columns are writable and readable both ways.
	if err := st2.InsertSpeedSample(ctx, SpeedSample{
		TS: 300, URL: "http://u", Bytes: 5000000, DurationMS: 900, TTFBMS: 10, Mbps: 44.4, OK: true,
		UpBytes: 5000000, UpDurationMS: 1600, UpTTFBMS: 15, UpMbps: 25, UpOK: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st2.InsertSpeedSample(ctx, SpeedSample{
		TS: 400, URL: "http://u", Bytes: 100, DurationMS: 10, Mbps: 1, OK: true,
		UpBytes: 0, UpDurationMS: 20000, UpTTFBMS: 0, UpMbps: 0, UpOK: false, UpError: "context deadline exceeded",
	}); err != nil {
		t.Fatal(err)
	}
	latest, ok, err := st2.LatestSpeedSample(ctx)
	if err != nil || !ok || latest.TS != 400 || latest.UpOK || latest.UpError != "context deadline exceeded" {
		t.Errorf("latest upload failure = %+v ok=%v err=%v", latest, ok, err)
	}
	if !latest.UploadTested() {
		t.Errorf("failed upload row must count as tested: %+v", latest)
	}
	rows, _ = st2.ListSpeedSamples(ctx, 300, 400)
	if len(rows) != 2 || rows[0].UpBytes != 5000000 || rows[0].UpDurationMS != 1600 || rows[0].UpTTFBMS != 15 ||
		rows[0].UpMbps != 25 || !rows[0].UpOK || rows[0].UpError != "" {
		t.Errorf("upload round trip = %+v", rows)
	}
	if rows[1].UpDurationMS != 20000 || rows[1].UpError != "context deadline exceeded" || rows[1].UpOK {
		t.Errorf("upload failure round trip = %+v", rows[1])
	}
	// Reopen idempotent.
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 14`).Scan(&n); err != nil || n != 1 {
		t.Errorf("migration 14 rows = %d err=%v", n, err)
	}
}
