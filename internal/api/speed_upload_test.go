package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/metrics"
)

type uploadRunnerFunc func(ctx context.Context, url string, bytes int64, timeout time.Duration) metrics.SpeedResult

func (f uploadRunnerFunc) RunUpload(ctx context.Context, url string, bytes int64, timeout time.Duration) metrics.SpeedResult {
	return f(ctx, url, bytes, timeout)
}

func waitSpeedDone(t *testing.T, srv *Server) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for srv.metrics.Speed().Running() {
		if time.Now().After(deadline) {
			t.Fatal("speed test did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSpeedAPIUploadBothAndDownModes(t *testing.T) {
	var upCalls int
	srv, _, _ := newMetricsTestServer(t, func(o *metrics.Options) {
		o.SpeedURL = "http://example.test/down"
		o.SpeedUploadURL = "http://example.test/up"
		o.SpeedUploadBytes = 5000000
		o.SpeedUploadTimeout = 15 * time.Second
		o.SpeedUploadRunner = uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) metrics.SpeedResult {
			upCalls++
			return metrics.SpeedResult{Bytes: bytes, DurationMS: 1632, TTFBMS: 12, Mbps: 24.5, OK: true}
		})
	})

	// Empty body = both.
	rec := doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST empty body = %d body=%s", rec.Code, rec.Body.String())
	}
	waitSpeedDone(t, srv)
	if upCalls != 1 {
		t.Fatalf("upload calls = %d, want 1", upCalls)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/speed?range=7d", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET speed = %d body=%s", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["upload_url"] != "http://example.test/up" || raw["upload_bytes"] != float64(5000000) || raw["upload_timeout_ms"] != float64(15000) {
		t.Errorf("top-level upload fields = %v %v %v", raw["upload_url"], raw["upload_bytes"], raw["upload_timeout_ms"])
	}
	latest := raw["latest"].(map[string]any)
	if latest["ok"] != true || latest["mbps"] != 77.7 || latest["up_ok"] != true ||
		latest["up_mbps"] != 24.5 || latest["up_bytes"] != float64(5000000) ||
		latest["up_duration_ms"] != float64(1632) || latest["up_ttfb_ms"] != float64(12) || latest["up_error"] != "" {
		t.Errorf("latest = %v", latest)
	}
	sum := raw["summary"].(map[string]any)
	if sum["up_samples"] != float64(1) || sum["up_avg_mbps"] != 24.5 || sum["up_max_mbps"] != 24.5 || sum["up_min_mbps"] != 24.5 {
		t.Errorf("summary = %v", sum)
	}

	// Explicit {"mode":"both"} also measures upload.
	rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", `{"mode":"both"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST both = %d", rec.Code)
	}
	waitSpeedDone(t, srv)
	if upCalls != 2 {
		t.Errorf("upload calls = %d, want 2", upCalls)
	}

	// {"mode":"down"} skips upload and leaves the upload fields null/untested.
	rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", `{"mode":"down"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST down = %d body=%s", rec.Code, rec.Body.String())
	}
	waitSpeedDone(t, srv)
	if upCalls != 2 {
		t.Errorf("mode=down called upload runner: calls=%d", upCalls)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/speed?range=7d", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	latest = raw["latest"].(map[string]any)
	if latest["ok"] != true || latest["up_ok"] != nil {
		t.Errorf("down-mode latest = %v", latest)
	}
	// Summary only counts the two upload successes.
	sum = raw["summary"].(map[string]any)
	if sum["up_samples"] != float64(2) || sum["up_avg_mbps"] != 24.5 {
		t.Errorf("summary after down = %v", sum)
	}

	// Unknown modes -> 400 with the specified message; "up" is not supported.
	for _, body := range []string{`{"mode":"up"}`, `{"mode":"sideways"}`, `{"mode":"BOTH"}`} {
		rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s = %d, want 400", body, rec.Code)
			continue
		}
		var e map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if e["error"] != "无效的 mode（可选 both 或 down）" {
			t.Errorf("POST %s error = %q", body, e["error"])
		}
	}
	// Malformed JSON -> 400.
	if rec := doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed body status = %d", rec.Code)
	}
}

func TestSpeedAPIUploadDisabled(t *testing.T) {
	srv, _, _ := newMetricsTestServer(t, func(o *metrics.Options) {
		o.SpeedUploadURL = ""
		o.SpeedUploadRunner = uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) metrics.SpeedResult {
			t.Errorf("upload runner called while disabled")
			return metrics.SpeedResult{}
		})
	})
	rec := doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST = %d", rec.Code)
	}
	waitSpeedDone(t, srv)
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/speed?range=7d", "")
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	if raw["upload_url"] != "" {
		t.Errorf("upload_url = %v, want empty", raw["upload_url"])
	}
	latest := raw["latest"].(map[string]any)
	if latest["ok"] != true || latest["up_ok"] != nil {
		t.Errorf("latest = %v", latest)
	}
	sum := raw["summary"].(map[string]any)
	if sum["up_samples"] != float64(0) {
		t.Errorf("summary = %v", sum)
	}
}
