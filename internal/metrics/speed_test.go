package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
)

// bigBody serves n bytes, honouring Range when rangeOK is true.
func bigBody(n int64, rangeOK bool, written *int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := int64(0)
		end := n - 1
		if rangeOK {
			rng := r.Header.Get("Range")
			if rng != "" {
				var a, b int64
				if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &a, &b); err == nil && a >= 0 && b >= a {
					start, end = a, b
					if end >= n {
						end = n - 1
					}
				}
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, n))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", end-start+1))
			w.WriteHeader(http.StatusPartialContent)
		}
		chunk := make([]byte, 32*1024)
		remaining := end - start + 1
		for remaining > 0 {
			m := int64(len(chunk))
			if remaining < m {
				m = remaining
			}
			k, err := w.Write(chunk[:m])
			remaining -= int64(k)
			if written != nil {
				atomic.AddInt64(written, int64(k))
			}
			if err != nil || m == 0 {
				return
			}
		}
	}
}

func TestSpeedRunnerRangeAndNoRange(t *testing.T) {
	cases := []struct {
		name     string
		rangeOK  bool
		wantRead int64
	}{
		{"range supported 206", true, 1000},
		{"server ignores range 200", false, 1000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var served int64
			srv := httptest.NewServer(bigBody(50000, c.rangeOK, &served))
			defer srv.Close()
			res := httpSpeedRunner{}.Run(context.Background(), srv.URL+"/file", c.wantRead, 3*time.Second)
			if !res.OK || res.Error != "" {
				t.Fatalf("result = %+v", res)
			}
			if res.Bytes != c.wantRead {
				t.Errorf("bytes = %d, want %d", res.Bytes, c.wantRead)
			}
			if res.TTFBMS <= 0 || res.DurationMS <= 0 || res.Mbps <= 0 {
				t.Errorf("metrics = %+v", res)
			}
			// mbps sanity: bytes*8/duration_s/1e6.
			want := float64(res.Bytes) * 8 / (res.DurationMS / 1000) / 1e6
			if diff := res.Mbps - want; diff > want*0.05+0.2 || diff < -want*0.05-0.2 {
				t.Errorf("mbps = %v, approx %v", res.Mbps, want)
			}
			// The server must not have been drained past the Range window
			// when it supports ranges; when it ignores range the client stops
			// reading after maxBytes (server may have buffered more).
			if c.rangeOK && served > c.wantRead+64*1024 {
				t.Errorf("server sent %d bytes for a %d-byte range request", served, c.wantRead)
			}
		})
	}
}

func TestSpeedRunnerErrors(t *testing.T) {
	// Non-2xx.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	res := httpSpeedRunner{}.Run(context.Background(), srv.URL, 100, time.Second)
	srv.Close()
	if res.OK || res.Error != "HTTP 404" || res.Mbps != 0 {
		t.Errorf("404 result = %+v", res)
	}
	// Timeout: server stalls headers.
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	start := time.Now()
	res = httpSpeedRunner{}.Run(context.Background(), stall.URL, 100, 150*time.Millisecond)
	stall.Close()
	if res.OK || res.Error == "" {
		t.Errorf("timeout result = %+v", res)
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Errorf("timeout not honoured: %s", time.Since(start))
	}
	// Empty body.
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	res = httpSpeedRunner{}.Run(context.Background(), empty.URL, 100, time.Second)
	empty.Close()
	if res.OK || res.Error != "empty response body" {
		t.Errorf("empty result = %+v", res)
	}
	// Cross-host redirect is refused.
	other := httptest.NewServer(bigBody(1000, true, nil))
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/x", http.StatusFound)
	}))
	res = httpSpeedRunner{}.Run(context.Background(), redir.URL, 100, time.Second)
	redir.Close()
	other.Close()
	if res.OK || res.Error == "" {
		t.Errorf("cross-host redirect result = %+v", res)
	}
}

func TestSpeedServiceBusyAndPersistence(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var runs atomic.Int32
	runner := runnerFunc(func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
		started <- struct{}{}
		<-release
		n := runs.Add(1)
		return SpeedResult{TS: time.Now().Unix(), Bytes: maxBytes, DurationMS: 250, TTFBMS: 10, Mbps: float64(n) * 100, OK: true}
	})
	svc, st, center := newTestMetrics(t, func(o *Options) {
		o.SpeedRunner = runner
		o.SpeedURL = "http://example.test/file"
		o.SpeedInterval = 1800 * time.Second
	})
	ctx := context.Background()
	events, cancel := center.Subscribe()
	defer cancel()

	// Trigger twice: second returns ErrBusy while the first is in flight.
	if err := svc.Speed().TriggerAsync(ctx); err != nil {
		t.Fatalf("first trigger: %v", err)
	}
	<-started
	if !svc.Speed().Running() {
		t.Errorf("running should be true during a test")
	}
	if err := svc.Speed().TriggerAsync(ctx); err != ErrBusy {
		t.Errorf("second trigger err = %v, want ErrBusy", err)
	}
	// The GET response while running reports running=true.
	resp, err := svc.Speed().Series(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Running || resp.URL != "http://example.test/file" || resp.IntervalSec != 1800 {
		t.Errorf("running response = %+v", resp)
	}
	close(release)
	// Wait for completion via SSE event.
	deadline := time.After(3 * time.Second)
	for svc.Speed().Running() {
		select {
		case <-deadline:
			t.Fatal("speed test did not finish")
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case ev := <-events:
		if ev.Type != notify.EventMetrics {
			t.Errorf("event type = %q", ev.Type)
		}
		m, _ := ev.Payload.(map[string]any)
		if m["kind"] != "speed" {
			t.Errorf("payload = %v", ev.Payload)
		}
	default:
		t.Errorf("missing metrics SSE event")
	}
	resp, err = svc.Speed().Series(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Running || resp.Latest == nil || resp.Latest.Mbps != 100 || !resp.Latest.OK || resp.Latest.Bytes != DefaultSpeedBytes {
		t.Errorf("after run = %+v latest=%+v", resp, resp.Latest)
	}
	if len(resp.Series) != 1 || resp.Summary.Samples != 1 || resp.Summary.AvgMbps != 100 || resp.Summary.MaxMbps != 100 || resp.Summary.MinMbps != 100 {
		t.Errorf("series/summary = %+v / %+v", resp.Series, resp.Summary)
	}
	if resp.LastError != "" || resp.LastRunAt == 0 {
		t.Errorf("last_error=%q last_run_at=%d", resp.LastError, resp.LastRunAt)
	}
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM speed_samples`).Scan(&n)
	if n != 1 {
		t.Fatalf("speed samples = %d", n)
	}
	// JSON keys.
	b, _ := json.Marshal(resp)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	for _, k := range []string{"range", "from", "to", "url", "interval_sec", "running", "last_run_at", "last_error", "latest", "series", "summary"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("speed JSON missing %q", k)
		}
	}
	latest := raw["latest"].(map[string]any)
	for _, k := range []string{"ts", "mbps", "ttfb_ms", "duration_ms", "bytes", "ok", "error"} {
		if _, ok := latest[k]; !ok {
			t.Errorf("latest JSON missing %q", k)
		}
	}
	sum := raw["summary"].(map[string]any)
	for _, k := range []string{"avg_mbps", "max_mbps", "min_mbps", "samples"} {
		if _, ok := sum[k]; !ok {
			t.Errorf("summary JSON missing %q", k)
		}
	}
}

func TestSpeedErrorRecordedAndSummaryIgnoresFailures(t *testing.T) {
	fail := runnerFunc(func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
		return SpeedResult{TS: time.Now().Unix(), Error: "connection refused", OK: false}
	})
	svc, st, _ := newTestMetrics(t, func(o *Options) { o.SpeedRunner = fail })
	ctx := context.Background()
	if err := svc.Speed().TriggerAsync(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && svc.Speed().Running(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	resp, err := svc.Speed().Series(ctx, "30d")
	if err != nil {
		t.Fatal(err)
	}
	if resp.LastError != "connection refused" || resp.Latest == nil || resp.Latest.OK || resp.Latest.Error != "connection refused" {
		t.Errorf("error response = %+v latest=%+v", resp, resp.Latest)
	}
	if resp.Summary.Samples != 0 || len(resp.Series) != 1 || resp.Series[0].OK {
		t.Errorf("failed sample should be in series but not summary: %+v / %+v", resp.Series, resp.Summary)
	}
	var ok int
	_ = st.DB().QueryRow(`SELECT ok FROM speed_samples`).Scan(&ok)
	if ok != 0 {
		t.Errorf("stored ok = %d", ok)
	}
}

func TestSpeedRangeAllowed(t *testing.T) {
	if r, ok := SpeedRangeAllowed(""); !ok || r != "7d" {
		t.Errorf("default = %s %v", r, ok)
	}
	for _, r := range []string{"1d", "7d", "30d"} {
		if got, ok := SpeedRangeAllowed(r); !ok || got != r {
			t.Errorf("%s rejected", r)
		}
	}
	if _, ok := SpeedRangeAllowed("6h"); ok {
		t.Errorf("6h should be rejected for speed")
	}
}

type runnerFunc func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult

func (f runnerFunc) Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
	return f(ctx, url, maxBytes, timeout)
}

var _ = io.EOF
var _ sync.Mutex
