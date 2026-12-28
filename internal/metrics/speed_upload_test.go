package metrics

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/store"
)

func TestUploadRunnerPostsBytesAndMeasuresThroughput(t *testing.T) {
	var gotMethod, gotType, gotUA string
	var gotLen int64
	received := make(chan int64, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotType = r.Header.Get("Content-Type")
		gotUA = r.Header.Get("User-Agent")
		gotLen = r.ContentLength
		n, _ := io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		select {
		case received <- n:
		default:
		}
	}))
	defer srv.Close()

	const want = int64(200000)
	res := httpUploadRunner{}.RunUpload(context.Background(), srv.URL+"/__up", want, 3*time.Second)
	if !res.OK || res.Error != "" {
		t.Fatalf("result = %+v", res)
	}
	if res.Bytes != want {
		t.Errorf("bytes = %d, want %d", res.Bytes, want)
	}
	if res.DurationMS <= 0 || res.TTFBMS <= 0 || res.Mbps <= 0 {
		t.Errorf("metrics = %+v", res)
	}
	wantMbps := float64(res.Bytes) * 8 / (res.DurationMS / 1000) / 1e6
	if diff := res.Mbps - wantMbps; diff > wantMbps*0.05+0.2 || diff < -wantMbps*0.05-0.2 {
		t.Errorf("mbps = %v, approx %v", res.Mbps, wantMbps)
	}
	if gotMethod != http.MethodPost || gotType != "application/octet-stream" || gotUA != "LANtern/1.0 (speedtest)" {
		t.Errorf("request = method %q type %q ua %q", gotMethod, gotType, gotUA)
	}
	if gotLen != want {
		t.Errorf("Content-Length = %d, want %d", gotLen, want)
	}
	select {
	case n := <-received:
		if n != want {
			t.Errorf("server received %d bytes, want %d", n, want)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not receive body")
	}
}

func TestUploadRunnerAcceptedStatusesAndDefaults(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(code)
		}))
		res := httpUploadRunner{}.RunUpload(context.Background(), srv.URL, 1024, time.Second)
		srv.Close()
		if !res.OK || res.Error != "" || res.Bytes != 1024 {
			t.Errorf("status %d accepted wrongly: %+v", code, res)
		}
	}
	// bytes <= 0 uses DefaultSpeedUploadBytes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != DefaultSpeedUploadBytes {
			t.Errorf("Content-Length = %d, want default %d", r.ContentLength, DefaultSpeedUploadBytes)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	res := httpUploadRunner{}.RunUpload(context.Background(), srv.URL, 0, 3*time.Second)
	srv.Close()
	if !res.OK || res.Bytes != DefaultSpeedUploadBytes {
		t.Errorf("default bytes result = %+v", res)
	}
}

func TestUploadRunnerErrors(t *testing.T) {
	// Non-2xx.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	res := httpUploadRunner{}.RunUpload(context.Background(), srv.URL, 1000, time.Second)
	srv.Close()
	if res.OK || res.Error != "HTTP 500" || res.Mbps != 0 || res.Bytes != 0 {
		t.Errorf("500 result = %+v", res)
	}
	// Connection refused (closed server).
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL + "/__up"
	closed.Close()
	res = httpUploadRunner{}.RunUpload(context.Background(), closedURL, 1000, time.Second)
	if res.OK || res.Error == "" || res.Mbps != 0 {
		t.Errorf("refused result = %+v", res)
	}
	// Timeout: server never reads the body / stalls headers.
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	start := time.Now()
	res = httpUploadRunner{}.RunUpload(context.Background(), stall.URL, 1<<20, 150*time.Millisecond)
	elapsed := time.Since(start)
	stall.Close()
	if res.OK || res.Error == "" || res.Mbps != 0 || res.Bytes != 0 {
		t.Errorf("timeout result = %+v", res)
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("timeout not honoured: %s", elapsed)
	}
	// Cross-host redirect is refused.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/x", http.StatusTemporaryRedirect)
	}))
	res = httpUploadRunner{}.RunUpload(context.Background(), redir.URL, 1000, time.Second)
	redir.Close()
	other.Close()
	if res.OK || !strings.Contains(res.Error, "redirect") {
		t.Errorf("cross-host redirect result = %+v", res)
	}
	// Invalid URL.
	if res := (httpUploadRunner{}).RunUpload(context.Background(), "://bad", 10, time.Second); res.OK || res.Error == "" {
		t.Errorf("bad url result = %+v", res)
	}
}

func TestParseSpeedMode(t *testing.T) {
	for _, raw := range []string{"", "both"} {
		if m, ok := ParseSpeedMode(raw); !ok || m != "both" {
			t.Errorf("ParseSpeedMode(%q) = %q %v", raw, m, ok)
		}
	}
	if m, ok := ParseSpeedMode("down"); !ok || m != "down" {
		t.Errorf("down = %q %v", m, ok)
	}
	for _, raw := range []string{"up", "BOTH", "download", "both,down"} {
		if _, ok := ParseSpeedMode(raw); ok {
			t.Errorf("ParseSpeedMode(%q) should be rejected", raw)
		}
	}
}

type uploadRunnerFunc func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult

func (f uploadRunnerFunc) RunUpload(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
	return f(ctx, url, bytes, timeout)
}

func storeSpeedSample(ts int64, mbps float64, ok bool) store.SpeedSample {
	return store.SpeedSample{TS: ts, URL: "http://example.test/down", Bytes: 5000000, DurationMS: 500, TTFBMS: 10, Mbps: mbps, OK: ok}
}

func waitSpeedIdle(t *testing.T, svc *Service) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for svc.Speed().Running() {
		if time.Now().After(deadline) {
			t.Fatal("speed test did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSpeedRunOnceBothPersistsUploadAndSummary(t *testing.T) {
	var downCalls, upCalls atomic.Int32
	var upURL string
	var upBytes int64
	upRunner := uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
		upCalls.Add(1)
		upURL = url
		upBytes = bytes
		return SpeedResult{Bytes: bytes, DurationMS: 1600, TTFBMS: 12, Mbps: 25, OK: true}
	})
	svc, st, _ := newTestMetrics(t, func(o *Options) {
		o.SpeedRunner = runnerFunc(func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
			downCalls.Add(1)
			return SpeedResult{TS: time.Now().Unix(), Bytes: maxBytes, DurationMS: 400, TTFBMS: 10, Mbps: 80, OK: true}
		})
		o.SpeedURL = "http://example.test/down"
		o.SpeedUploadURL = "http://example.test/up"
		o.SpeedUploadBytes = 123456
		o.SpeedUploadTimeout = 7 * time.Second
		o.SpeedUploadRunner = upRunner
	})
	ctx := context.Background()
	if err := svc.Speed().TriggerAsync(ctx); err != nil {
		t.Fatal(err)
	}
	waitSpeedIdle(t, svc)
	if downCalls.Load() != 1 || upCalls.Load() != 1 {
		t.Fatalf("calls down=%d up=%d", downCalls.Load(), upCalls.Load())
	}
	if upURL != "http://example.test/up" || upBytes != 123456 {
		t.Errorf("upload args url=%q bytes=%d", upURL, upBytes)
	}
	resp, err := svc.Speed().Series(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if resp.UploadURL != "http://example.test/up" || resp.UploadBytes != 123456 || resp.UploadTimeoutMS != 7000 {
		t.Errorf("response upload config = %q %d %d", resp.UploadURL, resp.UploadBytes, resp.UploadTimeoutMS)
	}
	lat := resp.Latest
	if lat == nil || !lat.OK || lat.Mbps != 80 {
		t.Fatalf("latest = %+v", lat)
	}
	if lat.UpOK == nil || !*lat.UpOK || lat.UpMbps != 25 || lat.UpBytes != 123456 ||
		lat.UpDurationMS != 1600 || lat.UpTTFBMS != 12 || lat.UpError != "" {
		t.Errorf("latest upload = %+v", lat)
	}
	if resp.Summary.Samples != 1 || resp.Summary.UpSamples != 1 || resp.Summary.UpAvgMbps != 25 ||
		resp.Summary.UpMaxMbps != 25 || resp.Summary.UpMinMbps != 25 {
		t.Errorf("summary = %+v", resp.Summary)
	}
	if len(resp.Series) != 1 || resp.Series[0].UpOK == nil || !*resp.Series[0].UpOK || resp.Series[0].UpMbps != 25 {
		t.Errorf("series = %+v", resp.Series)
	}
	// JSON shape: upload fields present with exact names and types.
	b, _ := json.Marshal(resp)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	for _, k := range []string{"upload_url", "upload_bytes", "upload_timeout_ms"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("response JSON missing %q", k)
		}
	}
	latestRaw := raw["latest"].(map[string]any)
	for _, k := range []string{"up_mbps", "up_bytes", "up_duration_ms", "up_ttfb_ms", "up_ok", "up_error"} {
		if _, ok := latestRaw[k]; !ok {
			t.Errorf("latest JSON missing %q", k)
		}
	}
	if latestRaw["up_ok"] != true {
		t.Errorf("latest up_ok = %v", latestRaw["up_ok"])
	}
	sumRaw := raw["summary"].(map[string]any)
	for _, k := range []string{"up_avg_mbps", "up_max_mbps", "up_min_mbps", "up_samples"} {
		if _, ok := sumRaw[k]; !ok {
			t.Errorf("summary JSON missing %q", k)
		}
	}
	// Persisted row has the upload columns.
	row, ok, err := st.LatestSpeedSample(ctx)
	if err != nil || !ok || !row.UpOK || row.UpBytes != 123456 || row.UpMbps != 25 || row.UpDurationMS != 1600 {
		t.Errorf("stored row = %+v ok=%v err=%v", row, ok, err)
	}
}

func TestSpeedRunOnceUploadFailureDoesNotAffectDownload(t *testing.T) {
	upRunner := uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
		return SpeedResult{Error: "context deadline exceeded", DurationMS: 20000}
	})
	svc, st, _ := newTestMetrics(t, func(o *Options) {
		o.SpeedUploadURL = "http://example.test/up"
		o.SpeedUploadRunner = upRunner
	})
	ctx := context.Background()
	if err := svc.Speed().TriggerAsync(ctx); err != nil {
		t.Fatal(err)
	}
	waitSpeedIdle(t, svc)
	resp, err := svc.Speed().Series(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	lat := resp.Latest
	if lat == nil || !lat.OK || lat.Error != "" {
		t.Fatalf("download should stay ok: %+v", lat)
	}
	if lat.UpOK == nil || *lat.UpOK || lat.UpError != "context deadline exceeded" || lat.UpMbps != 0 {
		t.Errorf("upload failure = %+v", lat)
	}
	// Failed uploads are not counted in the upload summary.
	if resp.Summary.UpSamples != 0 || resp.Summary.UpAvgMbps != 0 || resp.Summary.UpMaxMbps != 0 || resp.Summary.UpMinMbps != 0 {
		t.Errorf("summary should ignore failed upload: %+v", resp.Summary)
	}
	row, _, _ := st.LatestSpeedSample(ctx)
	if row.UpOK || row.UpError != "context deadline exceeded" || !row.UploadTested() {
		t.Errorf("stored failure row = %+v", row)
	}
}

func TestSpeedRunOnceUploadFailureWithEmptyErrorGetsFallback(t *testing.T) {
	upRunner := uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
		return SpeedResult{OK: false}
	})
	svc, _, _ := newTestMetrics(t, func(o *Options) {
		o.SpeedUploadURL = "http://example.test/up"
		o.SpeedUploadRunner = upRunner
	})
	ctx := context.Background()
	if err := svc.Speed().TriggerAsync(ctx); err != nil {
		t.Fatal(err)
	}
	waitSpeedIdle(t, svc)
	resp, _ := svc.Speed().Series(ctx, "7d")
	if resp.Latest == nil || resp.Latest.UpOK == nil || *resp.Latest.UpOK || resp.Latest.UpError == "" {
		t.Errorf("empty error should get fallback: %+v", resp.Latest)
	}
}

func TestSpeedRunOnceModeDownSkipsUpload(t *testing.T) {
	var upCalls atomic.Int32
	svc, _, _ := newTestMetrics(t, func(o *Options) {
		o.SpeedUploadURL = "http://example.test/up"
		o.SpeedUploadRunner = uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
			upCalls.Add(1)
			return SpeedResult{Bytes: bytes, Mbps: 10, OK: true}
		})
	})
	ctx := context.Background()
	if err := svc.Speed().TriggerModeAsync(ctx, "down"); err != nil {
		t.Fatal(err)
	}
	waitSpeedIdle(t, svc)
	if upCalls.Load() != 0 {
		t.Fatalf("mode=down called upload runner %d times", upCalls.Load())
	}
	resp, err := svc.Speed().Series(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Latest == nil || !resp.Latest.OK || resp.Latest.UpOK != nil {
		t.Errorf("down-mode sample: %+v", resp.Latest)
	}
	if resp.Summary.UpSamples != 0 {
		t.Errorf("summary = %+v", resp.Summary)
	}
	// JSON: up_ok is explicitly null for an untested sample.
	b, _ := json.Marshal(resp)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	latestRaw := raw["latest"].(map[string]any)
	v, ok := latestRaw["up_ok"]
	if !ok || v != nil {
		t.Errorf("untested up_ok = %v (present=%v), want null", v, ok)
	}
	seriesRaw := raw["series"].([]any)[0].(map[string]any)
	if v, ok := seriesRaw["up_ok"]; !ok || v != nil {
		t.Errorf("untested series up_ok = %v (present=%v), want null", v, ok)
	}
}

func TestSpeedUploadDisabledWhenURLEmpty(t *testing.T) {
	var upCalls atomic.Int32
	svc, st, _ := newTestMetrics(t, func(o *Options) {
		o.SpeedUploadURL = ""
		o.SpeedUploadRunner = uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
			upCalls.Add(1)
			return SpeedResult{Bytes: bytes, Mbps: 10, OK: true}
		})
	})
	ctx := context.Background()
	if err := svc.Speed().TriggerAsync(ctx); err != nil {
		t.Fatal(err)
	}
	waitSpeedIdle(t, svc)
	if upCalls.Load() != 0 {
		t.Fatalf("disabled upload called runner %d times", upCalls.Load())
	}
	resp, _ := svc.Speed().Series(ctx, "7d")
	if resp.UploadURL != "" {
		t.Errorf("upload_url = %q, want empty", resp.UploadURL)
	}
	if resp.Latest == nil || resp.Latest.UpOK != nil || !resp.Latest.OK {
		t.Errorf("latest = %+v", resp.Latest)
	}
	row, _, _ := st.LatestSpeedSample(ctx)
	if row.UploadTested() {
		t.Errorf("disabled upload row should not look tested: %+v", row)
	}
}

func TestSpeedUploadSummaryMixedSamples(t *testing.T) {
	// Insert a mix directly: upload ok 20, upload ok 30, upload failed,
	// legacy (not tested), and a legacy row with up_ok=0/error=''.
	svc, st, _ := newTestMetrics(t, func(o *Options) { o.SpeedUploadURL = "http://example.test/up" })
	ctx := context.Background()
	now := time.Now().Unix()
	samples := []struct {
		ts  int64
		up  bool
		err string
		ok  bool
	}{
		{now - 50, true, "", true},          // up 20
		{now - 40, true, "", true},          // up 30
		{now - 30, false, "HTTP 500", true}, // failed upload
		{now - 20, false, "", true},         // untested (down sample)
	}
	mbps := []float64{50, 60, 70, 80}
	for i, s := range samples {
		row := storeSpeedSample(s.ts, mbps[i], s.ok)
		if s.up || s.err != "" {
			row.UpOK = s.up
			row.UpError = s.err
			row.UpBytes = 5000000
			row.UpDurationMS = 1000
			row.UpTTFBMS = 10
			if s.up {
				row.UpMbps = 20
				if i == 1 {
					row.UpMbps = 30
				}
			}
		}
		if err := st.InsertSpeedSample(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := svc.Speed().Series(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	sum := resp.Summary
	if sum.Samples != 4 || sum.AvgMbps != 65 || sum.MaxMbps != 80 || sum.MinMbps != 50 {
		t.Errorf("download summary = %+v", sum)
	}
	if sum.UpSamples != 2 || sum.UpAvgMbps != 25 || sum.UpMaxMbps != 30 || sum.UpMinMbps != 20 {
		t.Errorf("upload summary = %+v", sum)
	}
	if len(resp.Series) != 4 {
		t.Fatalf("series len = %d", len(resp.Series))
	}
	// Tri-state in the series.
	if resp.Series[0].UpOK == nil || !*resp.Series[0].UpOK {
		t.Errorf("series[0] = %+v", resp.Series[0])
	}
	if resp.Series[1].UpOK == nil || !*resp.Series[1].UpOK || resp.Series[1].UpMbps != 30 {
		t.Errorf("series[1] = %+v", resp.Series[1])
	}
	if resp.Series[2].UpOK == nil || *resp.Series[2].UpOK || resp.Series[2].UpError != "HTTP 500" {
		t.Errorf("series[2] = %+v", resp.Series[2])
	}
	if resp.Series[3].UpOK != nil {
		t.Errorf("series[3] should be untested (nil): %+v", resp.Series[3])
	}
	// Latest is the untested sample.
	if resp.Latest == nil || resp.Latest.TS != now-20 || resp.Latest.UpOK != nil {
		t.Errorf("latest = %+v", resp.Latest)
	}
}

func TestSpeedRunOnceCancelDuringUploadWritesNoSample(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	svc, st, _ := newTestMetrics(t, func(o *Options) {
		o.SpeedUploadURL = "http://example.test/up"
		o.SpeedUploadRunner = uploadRunnerFunc(func(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
			started <- struct{}{}
			<-release
			return SpeedResult{Bytes: bytes, Mbps: 10, OK: true}
		})
	})
	// Service stopping cancels the service lifetime context passed to runOnce.
	ctx, cancel := context.WithCancel(context.Background())
	svc.Speed().mu.Lock()
	svc.Speed().running = true
	svc.Speed().mu.Unlock()
	done := make(chan struct{})
	go func() {
		svc.Speed().runOnce(ctx, "both")
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("upload did not start")
	}
	cancel()
	close(release)
	<-done
	if svc.Speed().Running() {
		t.Error("running flag not released on cancel")
	}
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM speed_samples`).Scan(&n)
	if n != 0 {
		t.Errorf("canceled run wrote %d samples, want 0", n)
	}
}
