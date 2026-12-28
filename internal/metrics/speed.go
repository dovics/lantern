package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/store"
)

// Default speed test parameters.
const (
	DefaultSpeedInterval      = 1800 * time.Second
	DefaultSpeedURL           = "http://mirrors.aliyun.com/ubuntu/ls-lR.gz"
	DefaultSpeedBytes         = int64(5000000)
	DefaultSpeedTimeout       = 20 * time.Second
	DefaultSpeedRetain        = 90 * 24 * time.Hour
	DefaultSpeedUploadURL     = "https://speed.cloudflare.com/__up"
	DefaultSpeedUploadBytes   = int64(5000000)
	DefaultSpeedUploadTimeout = 20 * time.Second
)

// SpeedResult is the outcome of one speed test run (download and, optionally,
// upload).
type SpeedResult struct {
	TS         int64   `json:"ts"`
	Bytes      int64   `json:"bytes"`
	DurationMS float64 `json:"duration_ms"`
	TTFBMS     float64 `json:"ttfb_ms"`
	Mbps       float64 `json:"mbps"`
	OK         bool    `json:"ok"`
	Error      string  `json:"error"`
	// Upload measurement (filled by UploadRunner / runOnce for mode=both).
	UpBytes      int64   `json:"up_bytes"`
	UpDurationMS float64 `json:"up_duration_ms"`
	UpTTFBMS     float64 `json:"up_ttfb_ms"`
	UpMbps       float64 `json:"up_mbps"`
	UpOK         bool    `json:"up_ok"`
	UpError      string  `json:"up_error"`
}

// SpeedRunner performs the actual download measurement.
type SpeedRunner interface {
	Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult
}

// UploadRunner performs the upload measurement. Implementations return
// SpeedResult with Bytes/DurationMS/TTFBMS/Mbps/OK/Error set and the Up*
// fields copied from them by the caller (or left zero).
type UploadRunner interface {
	RunUpload(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult
}

// zeroReader is an infinite stream of zero bytes; combined with io.LimitReader
// it yields an upload body of any size without allocating it in memory.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// httpUploadRunner POSTs a zero-byte body and measures upload throughput.
type httpUploadRunner struct{}

func (httpUploadRunner) RunUpload(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult {
	res := SpeedResult{}
	if bytes <= 0 {
		bytes = DefaultSpeedUploadBytes
	}
	if timeout <= 0 {
		timeout = DefaultSpeedUploadTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// io.LimitReader around a GetBody-capable stream: Content-Length is set
	// explicitly so the server sees the exact body size without chunking.
	body := io.NopCloser(io.LimitReader(zeroReader{}, bytes))
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, url, body)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.ContentLength = bytes
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(io.LimitReader(zeroReader{}, bytes)), nil
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", "LANtern/1.0 (speedtest)")
	// Same constraints as the download runner: direct path (no proxy), no
	// keep-alive reuse, at most 2 same-host redirects.
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Host != via[0].URL.Host {
				return fmt.Errorf("redirect to another host: %s", req.URL.Host)
			}
			return nil
		},
		Transport: &http.Transport{
			DisableKeepAlives: true,
			Proxy:             nil,
			// Default transport settings; the request context bounds the time.
		},
	}
	start := time.Now()
	// client.Do writes the full request body before returning response headers.
	resp, err := client.Do(req)
	ttfb := time.Since(start)
	if err != nil {
		// net/http does not expose how many body bytes left the client before
		// the error, so a failed upload reports 0 bytes (unknown).
		res.Bytes = 0
		res.DurationMS = round2(float64(time.Since(start).Microseconds()) / 1000.0)
		res.Error = trimSpeedError(err)
		return res
	}
	defer resp.Body.Close()
	res.TTFBMS = round2(float64(ttfb.Microseconds()) / 1000.0)
	// Drain a bounded amount of the response body to confirm completion.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	elapsed := time.Since(start)
	res.Bytes = bytes
	res.DurationMS = round2(float64(elapsed.Microseconds()) / 1000.0)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.Bytes = 0
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}
	// Throughput over the full request duration (includes TTFB), same formula
	// as the download runner.
	secs := elapsed.Seconds()
	if secs <= 0 {
		secs = 0.000001
	}
	res.Mbps = round2(float64(bytes) * 8 / secs / 1e6)
	res.OK = true
	return res
}

// uploadedBytes is kept out of the runner: net/http does not expose the write
// offset, so mid-transfer failures report 0 bytes.

// speedMode selects which direction(s) a run measures.
type speedMode string

const (
	speedModeBoth speedMode = "both"
	speedModeDown speedMode = "down"
)

// ParseSpeedMode validates the optional mode of POST /api/metrics/speed/test.
// Empty means "both"; only "both" and "down" are supported.
func ParseSpeedMode(raw string) (string, bool) {
	switch raw {
	case "", "both":
		return string(speedModeBoth), true
	case "down":
		return string(speedModeDown), true
	default:
		return "", false
	}
}

// httpSpeedRunner downloads url with a Range request and measures throughput.
type httpSpeedRunner struct{}

func (httpSpeedRunner) Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
	res := SpeedResult{}
	if maxBytes <= 0 {
		maxBytes = DefaultSpeedBytes
	}
	if timeout <= 0 {
		timeout = DefaultSpeedTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, url, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", maxBytes-1))
	req.Header.Set("User-Agent", "LANtern/1.0 (speedtest)")
	// No proxy, no keep-alive, no redirects to other hosts: a speed test
	// should measure the direct path. Follow up to 2 same-host redirects.
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Host != via[0].URL.Host {
				return fmt.Errorf("redirect to another host: %s", req.URL.Host)
			}
			return nil
		},
		Transport: &http.Transport{
			DisableKeepAlives: true,
			Proxy:             nil,
			// Default transport settings; the request context bounds the time.
		},
	}
	start := time.Now()
	resp, err := client.Do(req)
	ttfb := time.Since(start)
	if err != nil {
		res.DurationMS = round2(float64(time.Since(start).Microseconds()) / 1000.0)
		res.Error = trimSpeedError(err)
		return res
	}
	defer resp.Body.Close()
	res.TTFBMS = round2(float64(ttfb.Microseconds()) / 1000.0)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.DurationMS = round2(float64(time.Since(start).Microseconds()) / 1000.0)
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}
	// Read at most maxBytes even when the server ignores Range and replies 200.
	n, rerr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxBytes))
	elapsed := time.Since(start)
	res.Bytes = n
	res.DurationMS = round2(float64(elapsed.Microseconds()) / 1000.0)
	if rerr != nil && n == 0 {
		res.Error = trimSpeedError(rerr)
		return res
	}
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		// Keep whatever was read before the error; mark as failed.
		res.Error = trimSpeedError(rerr)
	}
	if n <= 0 {
		if res.Error == "" {
			res.Error = "empty response body"
		}
		return res
	}
	// Throughput over the full request duration (includes TTFB).
	secs := elapsed.Seconds()
	if secs <= 0 {
		secs = 0.000001
	}
	res.Mbps = round2(float64(n) * 8 / secs / 1e6)
	res.OK = res.Error == ""
	if !res.OK {
		res.Mbps = 0
	}
	return res
}

func trimSpeedError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 240 {
		msg = msg[:240]
	}
	return msg
}

// SpeedService schedules periodic speed tests and serves the speed API.
type SpeedService struct {
	svc   *Service
	store *store.Store
	log   *slog.Logger
	now   func() time.Time
	opts  Options
	run   SpeedRunner
	up    UploadRunner

	mu        sync.Mutex
	running   bool
	lastRunAt int64
	lastError string
	triggerCh chan struct{}
	doneCh    chan struct{} // closed when a run finishes (tests)
	startWG   sync.WaitGroup
}

func newSpeedService(s *Service) *SpeedService {
	sp := &SpeedService{
		svc: s, store: s.store, log: s.log, now: s.now, opts: s.opts,
		triggerCh: make(chan struct{}, 1),
	}
	if s.opts.SpeedRunner != nil {
		sp.run = s.opts.SpeedRunner
	} else {
		sp.run = httpSpeedRunner{}
	}
	if s.opts.SpeedUploadRunner != nil {
		sp.up = s.opts.SpeedUploadRunner
	} else {
		sp.up = httpUploadRunner{}
	}
	// Restore last run metadata from the database.
	if latest, ok, err := s.store.LatestSpeedSample(context.Background()); err == nil && ok {
		sp.lastRunAt = latest.TS
		sp.lastError = latest.Error
	}
	return sp
}

// loop schedules speed tests: first run after SpeedInitialDelay, then every
// SpeedInterval; manual triggers run immediately.
func (sp *SpeedService) loop(ctx context.Context) {
	if sp.opts.SpeedInterval <= 0 {
		<-ctx.Done()
		return
	}
	delay := sp.opts.SpeedInitialDelay
	if delay < 0 {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			sp.runSync(ctx)
			timer.Reset(sp.opts.SpeedInterval)
		case <-sp.triggerCh:
			timer.Stop()
			sp.runSync(ctx)
			timer.Reset(sp.opts.SpeedInterval)
		}
	}
}

// TriggerAsync starts an asynchronous speed test (download + upload). It
// returns ErrBusy when a test is already running. The test runs on the
// service lifetime context (never the HTTP request context, which is canceled
// when the handler returns) so it completes even though POST /test returns
// 202 at once.
func (sp *SpeedService) TriggerAsync(ctx context.Context) error {
	return sp.TriggerModeAsync(ctx, string(speedModeBoth))
}

// TriggerModeAsync starts an asynchronous speed test in mode "both" (default)
// or "down" (legacy: download only). The caller validates mode via
// ParseSpeedMode.
func (sp *SpeedService) TriggerModeAsync(_ context.Context, mode string) error {
	if mode == "" {
		mode = string(speedModeBoth)
	}
	sp.mu.Lock()
	if sp.running {
		sp.mu.Unlock()
		return ErrBusy
	}
	sp.running = true
	sp.mu.Unlock()
	sp.svc.wg.Add(1)
	go func() {
		defer sp.svc.wg.Done()
		sp.runOnce(sp.svc.runCtx(), mode)
	}()
	return nil
}

// ErrBusy is returned when a speed test is already in progress.
var ErrBusy = errors.New("测速进行中")

// runSync executes one speed test (used by the background loop, which already
// runs inside the service's WaitGroup).
func (sp *SpeedService) runSync(ctx context.Context) {
	sp.mu.Lock()
	if sp.running {
		sp.mu.Unlock()
		return
	}
	sp.running = true
	sp.mu.Unlock()
	sp.runOnce(ctx, string(speedModeBoth))
}

// runOnce performs the test, persists the result and broadcasts. The caller
// must hold the running flag. In "both" mode the download runs first and the
// upload second so the two measurements never compete for bandwidth. The two
// directions are recorded independently: ok/error describe the download only
// (backward compatible), up_ok/up_error describe the upload. An upload is only
// attempted when the upload URL is configured; otherwise (and in "down" mode)
// the sample is stored with the upload fields at their zero defaults, which
// the API reports as "up_ok": null (not measured).
func (sp *SpeedService) runOnce(ctx context.Context, mode string) {
	ts := sp.now().Unix()
	res := sp.run.Run(ctx, sp.opts.SpeedURL, sp.opts.SpeedBytes, sp.opts.SpeedTimeout)
	if ctx.Err() != nil {
		// Service stopping: release the busy flag without writing a bogus
		// "canceled" sample.
		sp.mu.Lock()
		sp.running = false
		sp.mu.Unlock()
		return
	}
	uploadTested := false
	if mode == string(speedModeBoth) && sp.opts.SpeedUploadURL != "" {
		up := sp.up.RunUpload(ctx, sp.opts.SpeedUploadURL, sp.opts.SpeedUploadBytes, sp.opts.SpeedUploadTimeout)
		if ctx.Err() != nil {
			sp.mu.Lock()
			sp.running = false
			sp.mu.Unlock()
			return
		}
		uploadTested = true
		res.UpBytes = up.Bytes
		res.UpDurationMS = up.DurationMS
		res.UpTTFBMS = up.TTFBMS
		res.UpMbps = up.Mbps
		res.UpOK = up.OK
		res.UpError = up.Error
		if !res.UpOK {
			res.UpMbps = 0
			if res.UpError == "" {
				res.UpError = "上传测速失败"
			}
		}
	}
	if res.TS == 0 {
		res.TS = ts
	}
	sample := store.SpeedSample{
		TS: res.TS, URL: sp.opts.SpeedURL, Bytes: res.Bytes, DurationMS: res.DurationMS,
		TTFBMS: res.TTFBMS, Mbps: res.Mbps, OK: res.OK, Error: res.Error,
	}
	if uploadTested {
		sample.UpBytes = res.UpBytes
		sample.UpDurationMS = res.UpDurationMS
		sample.UpTTFBMS = res.UpTTFBMS
		sample.UpMbps = res.UpMbps
		sample.UpOK = res.UpOK
		sample.UpError = res.UpError
	}
	if err := sp.store.InsertSpeedSample(ctx, sample); err != nil {
		sp.log.Warn("metrics: insert speed sample", "err", err)
	}
	if cutoff := sp.now().Add(-sp.opts.SpeedRetention).Unix(); cutoff > 0 {
		_, _ = sp.store.PurgeSpeedSamplesBefore(ctx, cutoff)
	}
	sp.mu.Lock()
	sp.running = false
	sp.lastRunAt = res.TS
	sp.lastError = res.Error
	done := sp.doneCh
	sp.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		default:
			close(done)
		}
	}
	sp.svc.broadcast("speed", res.TS)
}

// IntervalSec returns the configured speed test interval in seconds.
func (sp *SpeedService) IntervalSec() int64 { return int64(sp.opts.SpeedInterval / time.Second) }

// Running reports whether a speed test is in progress.
func (sp *SpeedService) Running() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.running
}

// SpeedLatest is the latest sample in the speed response.
//
// Upload fields describe the upload measurement of the same sample:
//   - UpOK == nil (JSON null): upload not measured (pre-0014 sample, disabled
//     upload URL, or mode "down");
//   - *UpOK == false with UpError set: upload attempted and failed;
//   - *UpOK == true: upload succeeded, UpMbps is its throughput.
type SpeedLatest struct {
	TS           int64   `json:"ts"`
	Mbps         float64 `json:"mbps"`
	TTFBMS       float64 `json:"ttfb_ms"`
	DurationMS   float64 `json:"duration_ms"`
	Bytes        int64   `json:"bytes"`
	OK           bool    `json:"ok"`
	Error        string  `json:"error"`
	UpMbps       float64 `json:"up_mbps"`
	UpBytes      int64   `json:"up_bytes"`
	UpDurationMS float64 `json:"up_duration_ms"`
	UpTTFBMS     float64 `json:"up_ttfb_ms"`
	UpOK         *bool   `json:"up_ok"`
	UpError      string  `json:"up_error"`
}

// SpeedPoint is one point of the speed series (same shape as latest).
type SpeedPoint = SpeedLatest

func speedLatestFromSample(s store.SpeedSample) *SpeedLatest {
	pt := &SpeedLatest{
		TS: s.TS, Mbps: s.Mbps, TTFBMS: s.TTFBMS, DurationMS: s.DurationMS,
		Bytes: s.Bytes, OK: s.OK, Error: s.Error,
	}
	if s.UploadTested() {
		upOK := s.UpOK
		pt.UpOK = &upOK
		pt.UpMbps = s.UpMbps
		pt.UpBytes = s.UpBytes
		pt.UpDurationMS = s.UpDurationMS
		pt.UpTTFBMS = s.UpTTFBMS
		pt.UpError = s.UpError
	}
	return pt
}

// SpeedSummary aggregates successful samples in range. The Up* fields
// aggregate only samples whose upload measurement succeeded (up_ok=true);
// all zero when there is no successful upload sample.
type SpeedSummary struct {
	AvgMbps   float64 `json:"avg_mbps"`
	MaxMbps   float64 `json:"max_mbps"`
	MinMbps   float64 `json:"min_mbps"`
	Samples   int     `json:"samples"`
	UpAvgMbps float64 `json:"up_avg_mbps"`
	UpMaxMbps float64 `json:"up_max_mbps"`
	UpMinMbps float64 `json:"up_min_mbps"`
	UpSamples int     `json:"up_samples"`
}

// SpeedResponse is the response of GET /api/metrics/speed.
type SpeedResponse struct {
	Range           string       `json:"range"`
	From            int64        `json:"from"`
	To              int64        `json:"to"`
	URL             string       `json:"url"`
	UploadURL       string       `json:"upload_url"`
	UploadBytes     int64        `json:"upload_bytes"`
	UploadTimeoutMS int64        `json:"upload_timeout_ms"`
	IntervalSec     int64        `json:"interval_sec"`
	Running         bool         `json:"running"`
	LastRunAt       int64        `json:"last_run_at"`
	LastError       string       `json:"last_error"`
	Latest          *SpeedLatest `json:"latest"`
	Series          []SpeedPoint `json:"series"`
	Summary         SpeedSummary `json:"summary"`
}

// Series returns the speed series and summary for rangeName.
func (sp *SpeedService) Series(ctx context.Context, rangeName string) (SpeedResponse, error) {
	now := sp.now()
	to := now.Unix()
	from := now.Add(-rangeDur(rangeName)).Unix()
	samples, err := sp.store.ListSpeedSamples(ctx, from, to)
	if err != nil {
		return SpeedResponse{}, err
	}
	sp.mu.Lock()
	running, lastRunAt, lastError := sp.running, sp.lastRunAt, sp.lastError
	sp.mu.Unlock()
	resp := SpeedResponse{
		Range: rangeName, From: from, To: to, URL: sp.opts.SpeedURL,
		UploadURL:       sp.opts.SpeedUploadURL,
		UploadBytes:     sp.opts.SpeedUploadBytes,
		UploadTimeoutMS: sp.opts.SpeedUploadTimeout.Milliseconds(),
		IntervalSec:     int64(sp.opts.SpeedInterval / time.Second),
		Running:         running, LastRunAt: lastRunAt, LastError: lastError,
		Series: make([]SpeedPoint, 0, len(samples)),
	}
	var okCount int
	var sumMbps float64
	var upCount int
	var sumUpMbps float64
	for _, s := range samples {
		pt := *speedLatestFromSample(s)
		resp.Series = append(resp.Series, pt)
		if s.OK {
			okCount++
			sumMbps += s.Mbps
			if resp.Summary.MaxMbps == 0 || s.Mbps > resp.Summary.MaxMbps {
				resp.Summary.MaxMbps = s.Mbps
			}
			if resp.Summary.MinMbps == 0 || s.Mbps < resp.Summary.MinMbps {
				resp.Summary.MinMbps = s.Mbps
			}
		}
		if s.UploadTested() && s.UpOK {
			upCount++
			sumUpMbps += s.UpMbps
			if resp.Summary.UpMaxMbps == 0 || s.UpMbps > resp.Summary.UpMaxMbps {
				resp.Summary.UpMaxMbps = s.UpMbps
			}
			if resp.Summary.UpMinMbps == 0 || s.UpMbps < resp.Summary.UpMinMbps {
				resp.Summary.UpMinMbps = s.UpMbps
			}
		}
	}
	resp.Summary.Samples = okCount
	if okCount > 0 {
		resp.Summary.AvgMbps = round2(sumMbps / float64(okCount))
	}
	resp.Summary.UpSamples = upCount
	if upCount > 0 {
		resp.Summary.UpAvgMbps = round2(sumUpMbps / float64(upCount))
	}
	// latest: newest sample overall (even outside the range if none inside).
	if latest, ok, lerr := sp.store.LatestSpeedSample(ctx); lerr == nil && ok {
		resp.Latest = speedLatestFromSample(latest)
		if resp.LastRunAt == 0 {
			resp.LastRunAt = latest.TS
			resp.LastError = latest.Error
		}
	}
	if resp.Latest == nil && len(resp.Series) > 0 {
		last := resp.Series[len(resp.Series)-1]
		resp.Latest = &last
	}
	return resp, nil
}

// SpeedRangeAllowed parses/validates the speed range parameter (1d|7d|30d).
func SpeedRangeAllowed(raw string) (string, bool) {
	name, _, ok := ParseRange(raw, "7d", "1d", "7d", "30d")
	return name, ok
}
