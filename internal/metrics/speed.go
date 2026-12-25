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
	DefaultSpeedInterval = 1800 * time.Second
	DefaultSpeedURL      = "http://mirrors.aliyun.com/ubuntu/ls-lR.gz"
	DefaultSpeedBytes    = int64(5000000)
	DefaultSpeedTimeout  = 20 * time.Second
	DefaultSpeedRetain   = 90 * 24 * time.Hour
)

// SpeedResult is the outcome of one speed test run.
type SpeedResult struct {
	TS         int64   `json:"ts"`
	Bytes      int64   `json:"bytes"`
	DurationMS float64 `json:"duration_ms"`
	TTFBMS     float64 `json:"ttfb_ms"`
	Mbps       float64 `json:"mbps"`
	OK         bool    `json:"ok"`
	Error      string  `json:"error"`
}

// SpeedRunner performs the actual download measurement.
type SpeedRunner interface {
	Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult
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

// TriggerAsync starts an asynchronous speed test. It returns ErrBusy when a
// test is already running. The download runs on the service lifetime context
// (never the HTTP request context, which is canceled when the handler
// returns) so the test completes even though POST /test returns 202 at once.
func (sp *SpeedService) TriggerAsync(_ context.Context) error {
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
		sp.runOnce(sp.svc.runCtx())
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
	sp.runOnce(ctx)
}

// runOnce performs the test, persists the result and broadcasts. The caller
// must hold the running flag.
func (sp *SpeedService) runOnce(ctx context.Context) {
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
	if res.TS == 0 {
		res.TS = ts
	}
	if err := sp.store.InsertSpeedSample(ctx, store.SpeedSample{
		TS: res.TS, URL: sp.opts.SpeedURL, Bytes: res.Bytes, DurationMS: res.DurationMS,
		TTFBMS: res.TTFBMS, Mbps: res.Mbps, OK: res.OK, Error: res.Error,
	}); err != nil {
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
type SpeedLatest struct {
	TS         int64   `json:"ts"`
	Mbps       float64 `json:"mbps"`
	TTFBMS     float64 `json:"ttfb_ms"`
	DurationMS float64 `json:"duration_ms"`
	Bytes      int64   `json:"bytes"`
	OK         bool    `json:"ok"`
	Error      string  `json:"error"`
}

// SpeedPoint is one point of the speed series (same shape as latest).
type SpeedPoint = SpeedLatest

// SpeedSummary aggregates successful samples in range.
type SpeedSummary struct {
	AvgMbps float64 `json:"avg_mbps"`
	MaxMbps float64 `json:"max_mbps"`
	MinMbps float64 `json:"min_mbps"`
	Samples int     `json:"samples"`
}

// SpeedResponse is the response of GET /api/metrics/speed.
type SpeedResponse struct {
	Range       string       `json:"range"`
	From        int64        `json:"from"`
	To          int64        `json:"to"`
	URL         string       `json:"url"`
	IntervalSec int64        `json:"interval_sec"`
	Running     bool         `json:"running"`
	LastRunAt   int64        `json:"last_run_at"`
	LastError   string       `json:"last_error"`
	Latest      *SpeedLatest `json:"latest"`
	Series      []SpeedPoint `json:"series"`
	Summary     SpeedSummary `json:"summary"`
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
		IntervalSec: int64(sp.opts.SpeedInterval / time.Second),
		Running:     running, LastRunAt: lastRunAt, LastError: lastError,
		Series: make([]SpeedPoint, 0, len(samples)),
	}
	var okCount int
	var sumMbps float64
	for _, s := range samples {
		pt := SpeedPoint{TS: s.TS, Mbps: s.Mbps, TTFBMS: s.TTFBMS, DurationMS: s.DurationMS, Bytes: s.Bytes, OK: s.OK, Error: s.Error}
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
	}
	resp.Summary.Samples = okCount
	if okCount > 0 {
		resp.Summary.AvgMbps = round2(sumMbps / float64(okCount))
	}
	// latest: newest sample overall (even outside the range if none inside).
	if latest, ok, lerr := sp.store.LatestSpeedSample(ctx); lerr == nil && ok {
		resp.Latest = &SpeedLatest{TS: latest.TS, Mbps: latest.Mbps, TTFBMS: latest.TTFBMS,
			DurationMS: latest.DurationMS, Bytes: latest.Bytes, OK: latest.OK, Error: latest.Error}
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
