package metrics

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// countingEndpoint counts health rounds.
type countingEndpoint struct{ n atomic.Int32 }

func (c *countingEndpoint) Probe(ctx context.Context, ip string, packets int) (ProbeOutcome, error) {
	c.n.Add(1)
	return ProbeOutcome{Source: "icmp", Sent: packets, RTTs: []float64{1}}, nil
}

func TestServiceStartStopLifecycle(t *testing.T) {
	ep := &countingEndpoint{}
	var speedRuns, v6Runs, dnsRuns atomic.Int32
	svc, st, center := newTestMetrics(t, func(o *Options) {
		o.HealthEndpoint = ep
		o.HealthInterval = 150 * time.Millisecond
		o.DNSInterval = 150 * time.Millisecond
		o.SpeedInterval = 150 * time.Millisecond
		o.SpeedInitialDelay = 50 * time.Millisecond
		o.IPv6Interval = 150 * time.Millisecond
		o.DNSLookup = func(ctx context.Context, resolver, domain string) ([]string, error) {
			dnsRuns.Add(1)
			return []string{"1.2.3.4"}, nil
		}
		o.SpeedRunner = speedRunnerFunc(func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
			speedRuns.Add(1)
			return SpeedResult{TS: time.Now().Unix(), Bytes: maxBytes, DurationMS: 100, TTFBMS: 5, Mbps: 50, OK: true}
		})
		o.IPv6Collector = countingCollector{&v6Runs}
	})
	// Seed a gateway so Start's initial target seeding creates a health target.
	_ = st // store used above
	gw, err := st.UpsertDevice(context.Background(), scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceHealthTargets(context.Background(), []int64{gw.ID}, 1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, unsub := center.Subscribe()
	defer unsub()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	// Drain SSE events continuously while waiting so the small subscriber
	// buffer never drops one under -race timing.
	kinds := map[string]bool{}
	drain := func() {
		for {
			select {
			case ev := <-events:
				if m, ok := ev.Payload.(map[string]any); ok {
					if k, ok := m["kind"].(string); ok {
						kinds[k] = true
					}
				}
			default:
				return
			}
		}
	}
	// Wait until every loop has run and broadcast its metrics event.
	deadline := time.Now().Add(4 * time.Second)
	for {
		drain()
		allKinds := kinds["health"] && kinds["dns"] && kinds["speed"] && kinds["ipv6"]
		if allKinds && ep.n.Load() > 0 && dnsRuns.Load() > 0 && speedRuns.Load() > 0 && v6Runs.Load() > 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("loops did not run: health=%d dns=%d speed=%d v6=%d kinds=%v", ep.n.Load(), dnsRuns.Load(), speedRuns.Load(), v6Runs.Load(), kinds)
		}
		time.Sleep(10 * time.Millisecond)
	}
	drain()
	for _, k := range []string{"health", "dns", "speed", "ipv6"} {
		if !kinds[k] {
			t.Errorf("missing metrics SSE kind %q (got %v)", k, kinds)
		}
	}
	done := make(chan struct{})
	go func() { svc.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
	// After Stop no new work should be running.
	if _, err := st.CountHealthTargets(context.Background()); err != nil {
		t.Fatalf("store after stop: %v", err)
	}
}

type countingCollector struct{ n *atomic.Int32 }

func (c countingCollector) Collect(ctx context.Context) IPv6Snapshot {
	n := c.n.Add(1)
	return IPv6Snapshot{Available: true, CheckedAt: 1000 + int64(n),
		Host:    IPv6Host{Addresses: []V6Address{}, GlobalIPs: []string{}, Listening: []V6Listener{}},
		Summary: IPv6Summary{ExposedRisk: "none"}}
}

type speedRunnerFunc func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult

func (f speedRunnerFunc) Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
	return f(ctx, url, maxBytes, timeout)
}
