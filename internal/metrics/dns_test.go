package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

func TestDNSRunRecordsPersistsAndBroadcasts(t *testing.T) {
	var mu sync.Mutex
	failing := true
	lookup := func(ctx context.Context, resolver, domain string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if domain == "bad.example" && failing {
			return nil, errors.New("no such host")
		}
		return []string{"1.1.1.1", "2.2.2.2", "3.3.3.3", "4.4.4.4", "5.5.5.5"}, nil
	}
	svc, st, center := newTestMetrics(t, func(o *Options) {
		o.DNSLookup = lookup
		o.DNSDomains = []string{"good.example", "bad.example"}
		o.DNSResolver = "192.168.1.1"
	})
	ctx := context.Background()
	events, cancel := center.Subscribe()
	defer cancel()

	resp := svc.DNS().Run(ctx, true)
	if resp.Resolver != "192.168.1.1" || resp.RanAt == 0 || len(resp.Results) != 2 {
		t.Fatalf("dns response = %+v", resp)
	}
	// Results sorted by domain.
	if resp.Results[0].Domain != "bad.example" || resp.Results[0].OK || resp.Results[0].Error == "" {
		t.Errorf("bad result = %+v", resp.Results[0])
	}
	good := resp.Results[1]
	if !good.OK || good.Error != "" || len(good.IPs) != dnsMaxIPs {
		t.Errorf("good result = %+v", good)
	}
	select {
	case ev := <-events:
		if ev.Type != notify.EventMetrics {
			t.Errorf("event type = %q", ev.Type)
		}
		m, _ := ev.Payload.(map[string]any)
		if m["kind"] != "dns" {
			t.Errorf("payload = %v", ev.Payload)
		}
	default:
		t.Fatal("missing metrics SSE event")
	}
	// Persisted: 2 samples.
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM dns_samples`).Scan(&n)
	if n != 2 {
		t.Fatalf("dns samples = %d, want 2", n)
	}
	var storeResolver string
	_ = st.DB().QueryRow(`SELECT resolver FROM dns_samples WHERE domain='good.example'`).Scan(&storeResolver)
	if storeResolver != "192.168.1.1" {
		t.Errorf("stored resolver = %q", storeResolver)
	}

	// Series: both domains present, summary stats.
	failing = false
	time.Sleep(5 * time.Millisecond)
	svc.DNS().Run(ctx, false)
	ser, err := svc.DNS().Series(ctx, "24h")
	if err != nil {
		t.Fatal(err)
	}
	if ser.Resolver != "192.168.1.1" || ser.IntervalSec != 0 || ser.LastRunAt == 0 || len(ser.Series) != 2 {
		t.Fatalf("dns series = %+v", ser)
	}
	// Configured order: good first, then bad.
	if ser.Series[0].Domain != "good.example" || ser.Series[1].Domain != "bad.example" {
		t.Errorf("series order = %s, %s", ser.Series[0].Domain, ser.Series[1].Domain)
	}
	goodSeries := ser.Series[0]
	if goodSeries.Summary.OKPct != 100 || goodSeries.Summary.Failures != 0 || !goodSeries.Summary.LastOK || len(goodSeries.Points) != 2 {
		t.Errorf("good series = %+v", goodSeries)
	}
	badSeries := ser.Series[1]
	if badSeries.Summary.Failures != 1 || badSeries.Summary.OKPct != 50 || !badSeries.Summary.LastOK || badSeries.Summary.LastError != "" {
		t.Errorf("bad series summary = %+v", badSeries.Summary)
	}
	// JSON keys.
	b, _ := json.Marshal(ser)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	for _, k := range []string{"range", "from", "to", "resolver", "interval_sec", "last_run_at", "series"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("dns series JSON missing %q", k)
		}
	}
	firstSeries := raw["series"].([]any)[0].(map[string]any)
	pt := firstSeries["points"].([]any)[0].(map[string]any)
	for _, k := range []string{"ts", "ok", "duration_ms"} {
		if _, ok := pt[k]; !ok {
			t.Errorf("dns point JSON missing %q", k)
		}
	}
	sum := firstSeries["summary"].(map[string]any)
	for _, k := range []string{"ok_pct", "avg_ms", "p95_ms", "failures", "last_ok", "last_error"} {
		if _, ok := sum[k]; !ok {
			t.Errorf("dns summary JSON missing %q", k)
		}
	}
}

func TestDNSTimeoutAndResolverLabel(t *testing.T) {
	blocking := func(ctx context.Context, resolver, domain string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	svc, _, _ := newTestMetrics(t, func(o *Options) {
		o.DNSLookup = blocking
		o.DNSDomains = []string{"slow.example"}
		o.DNSRoundTimeout = 80 * time.Millisecond
	})
	ctx := context.Background()
	start := time.Now()
	resp := svc.DNS().Run(ctx, true)
	if time.Since(start) > 2*time.Second {
		t.Errorf("round did not honour round timeout: %s", time.Since(start))
	}
	if resp.Resolver != "system" {
		t.Errorf("resolver label = %q, want system", resp.Resolver)
	}
	if len(resp.Results) != 1 || resp.Results[0].OK || resp.Results[0].Error != "timeout" {
		t.Errorf("timeout result = %+v", resp.Results)
	}
}

func TestDownsampleDNS(t *testing.T) {
	samples := make([]store.DNSSample, 1500)
	for i := range samples {
		ok := i%10 != 0
		samples[i] = store.DNSSample{TS: int64(1000 + i*60), Domain: "x", OK: ok, DurationMS: float64(10 + i%5)}
	}
	pts := downsampleDNS(samples)
	if len(pts) > maxSeriesPoints {
		t.Fatalf("dns downsample points = %d, want <= %d", len(pts), maxSeriesPoints)
	}
	if pts[0].OK {
		t.Errorf("first bucket has a failure so ok must be false")
	}
	if pts[0].DurationMS <= 0 {
		t.Errorf("duration = %v", pts[0].DurationMS)
	}
	// Small input passes through.
	small := downsampleDNS(samples[:5])
	if len(small) != 5 || !small[1].OK {
		t.Errorf("small downsample = %+v", small)
	}
}

func TestDNSRealLookupSystem(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real DNS lookup in short mode")
	}
	// realLookup with the system resolver is only exercised when the
	// environment allows it; failure is acceptable (no external dependency).
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	ips, err := realLookup(ctx, "", "localhost")
	if err == nil && len(ips) == 0 {
		t.Errorf("localhost lookup returned no IPs")
	}
	if err != nil && !strings.Contains(err.Error(), "no such host") && ctx.Err() == nil {
		t.Logf("system lookup error (tolerated): %v", err)
	}
}
