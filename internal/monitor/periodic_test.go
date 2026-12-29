package monitor

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// fakeScanRecorder records calls made through Service.scanFn.
type fakeScanRecorder struct {
	mu      sync.Mutex
	calls   []string
	started chan string
	block   chan struct{} // when non-nil, scanFn waits for it (or ctx)
}

func (f *fakeScanRecorder) fn(ctx context.Context, trigger string) (scanResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, trigger)
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- trigger:
		default:
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return scanResult{}, ctx.Err()
		}
	}
	return scanResult{Found: 3, Known: 2, New: 1, Duration: time.Millisecond}, nil
}

func (f *fakeScanRecorder) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func TestPeriodicScanFiresAfterInterval(t *testing.T) {
	svc, _, _ := newTestService(t)
	rec := &fakeScanRecorder{started: make(chan string, 8)}
	svc.scanFn = rec.fn
	svc.opts.ScanInterval = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.periodicScanLoop(ctx)

	for i := 0; i < 2; i++ {
		select {
		case trig := <-rec.started:
			if trig != ScanTriggerScheduled {
				t.Fatalf("trigger = %q, want %q", trig, ScanTriggerScheduled)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("periodic scan did not fire (call %d); calls=%v", i+1, rec.snapshot())
		}
	}
	// ScanStatus reports the next scheduled time while the loop is running.
	if st := svc.ScanStatus(); st.NextScanAt == nil {
		t.Errorf("NextScanAt should be set while the periodic loop is running")
	}
}

func TestPeriodicScanSkipsWhileScanRunning(t *testing.T) {
	svc, _, _ := newTestService(t)
	var calls int32
	svc.scanFn = func(ctx context.Context, trigger string) (scanResult, error) {
		atomic.AddInt32(&calls, 1)
		return scanResult{}, nil
	}
	svc.opts.ScanInterval = time.Hour

	// Simulate another scan (manual or startup) already running.
	svc.scanMu.Lock()
	svc.scan.Running = true
	svc.scanMu.Unlock()

	svc.runScheduledScan(context.Background())
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("periodic scan ran while another scan was running: %d calls", got)
	}

	// Once the other scan finishes, the next tick runs.
	svc.scanMu.Lock()
	svc.scan.Running = false
	svc.scanMu.Unlock()
	svc.runScheduledScan(context.Background())
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("periodic scan did not run after the other scan finished: %d calls", got)
	}
}

func TestPeriodicScanSkipsOnErrScanRunning(t *testing.T) {
	svc, _, _ := newTestService(t)
	var calls int32
	svc.scanFn = func(ctx context.Context, trigger string) (scanResult, error) {
		atomic.AddInt32(&calls, 1)
		return scanResult{}, ErrScanRunning
	}
	svc.runScheduledScan(context.Background())
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
	// ErrScanRunning is treated as a skip: ScanStatus must not record an error.
	if st := svc.ScanStatus(); st.LastError != "" {
		t.Errorf("LastError = %q, want empty after skipped scan", st.LastError)
	}
}

func TestPeriodicScanStopsOnContextCancel(t *testing.T) {
	svc, _, _ := newTestService(t)
	rec := &fakeScanRecorder{started: make(chan string, 8)}
	svc.scanFn = rec.fn
	svc.opts.ScanInterval = 15 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.periodicScanLoop(ctx)
	}()

	select {
	case <-rec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic scan did not fire before cancel")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("periodicScanLoop did not exit on context cancel")
	}
	n := len(rec.snapshot())
	time.Sleep(60 * time.Millisecond)
	if after := len(rec.snapshot()); after != n {
		t.Errorf("periodic scan fired after cancel: %d -> %d calls", n, after)
	}
	if st := svc.ScanStatus(); st.NextScanAt != nil {
		t.Errorf("NextScanAt = %v, want nil after cancel", st.NextScanAt)
	}
}

func TestPeriodicScanWaitsForStartupDone(t *testing.T) {
	svc, _, _ := newTestService(t)
	rec := &fakeScanRecorder{started: make(chan string, 4)}
	svc.scanFn = rec.fn
	svc.opts.ScanInterval = 10 * time.Millisecond
	svc.startupDone = make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.periodicScanLoop(ctx)

	select {
	case <-rec.started:
		t.Fatal("periodic scan fired before the startup scan/baseline finished")
	case <-time.After(80 * time.Millisecond):
	}
	close(svc.startupDone)
	select {
	case <-rec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic scan did not fire after startupDone closed")
	}
}

func TestPeriodicScanNotSuppressedByBaseline(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()

	// Startup baseline is still active (e.g. long baseline hold): a scheduled
	// scan must end it and new devices must still alert, like a manual scan.
	svc.policy.BeginBaseline()
	if _, err := svc.runScan(ctx, ScanTriggerScheduled); err != nil {
		t.Fatalf("scheduled runScan: %v", err)
	}
	if svc.policy.InBaseline() {
		t.Error("scheduled scan must end the startup baseline")
	}

	res := &scanResult{}
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "aa:bb:cc:00:00:09", IP: "192.168.1.93", Confirmed: true, Source: "arp",
	}, res, nil); err != nil {
		t.Fatal(err)
	}
	if res.New != 1 {
		t.Fatalf("res.New = %d, want 1", res.New)
	}
	if n := countNewDeviceNotifications(t, st); n != 1 {
		t.Fatalf("new device notifications after scheduled scan = %d, want 1", n)
	}
}

func TestScanStatusReportsIntervalZeroWhenDisabled(t *testing.T) {
	svc, _, _ := newTestService(t)
	st := svc.ScanStatus()
	if st.ScanIntervalSec != 0 || st.NextScanAt != nil {
		t.Errorf("disabled scan status = interval %d next %v, want 0/nil", st.ScanIntervalSec, st.NextScanAt)
	}
}
