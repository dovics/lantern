package monitor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
)

type fakeSecurityObserver struct {
	mu        sync.Mutex
	neighbors [][]scanner.NeighborEntry
	ipmacs    []string
}

func (f *fakeSecurityObserver) ObserveNeighbors(entries []scanner.NeighborEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.neighbors = append(f.neighbors, entries)
}

func (f *fakeSecurityObserver) ObserveIPMAC(ip, mac, source string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ipmacs = append(f.ipmacs, ip+"|"+mac+"|"+source)
}

func (f *fakeSecurityObserver) ipmacList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ipmacs...)
}

func (f *fakeSecurityObserver) neighborCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.neighbors)
}

func TestSecurityObserverReceivesIngestObservations(t *testing.T) {
	svc, _, _ := newTestService(t)
	obs := &fakeSecurityObserver{}
	svc.opts.Security = obs
	ctx := context.Background()
	svc.policy.BeginBaseline()

	// A long-lived device goes online -> IP/MAC fed to the observer.
	res := &scanResult{}
	for i := 0; i < 2; i++ {
		if err := svc.ingest(ctx, scanner.Observation{
			MAC: "aa:bb:cc:00:00:07", IP: "192.168.1.89", Confirmed: true, Source: "neighbor",
		}, res, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Incomplete/invalid observations never reach the observer.
	_ = svc.ingest(ctx, scanner.Observation{MAC: "ff:ff:ff:ff:ff:ff", IP: "192.168.1.89", Confirmed: true, Source: "arp"}, res, nil)
	got := obs.ipmacList()
	if len(got) != 2 {
		t.Fatalf("observer ipmac calls = %v", got)
	}
	for _, g := range got {
		if g != "192.168.1.89|aa:bb:cc:00:00:07|neighbor" {
			t.Errorf("observer call = %q", g)
		}
	}

	// Confirmed probe (applyConfirm) and offline transitions are also fed.
	d, _ := svc.opts.Store.GetDeviceByMAC(ctx, "aa:bb:cc:00:00:07")
	svc.applyConfirm(ctx, d, "icmp", time.Now())
	foundProbe := false
	for _, g := range obs.ipmacList() {
		if g == "192.168.1.89|aa:bb:cc:00:00:07|probe" {
			foundProbe = true
		}
	}
	if !foundProbe {
		t.Errorf("applyConfirm did not feed observer: %v", obs.ipmacList())
	}
}

func TestDeviceEventsCarryReasonsForWebhooks(t *testing.T) {
	svc, st, center := newTestService(t)
	ctx := context.Background()
	ch, cancel := center.Subscribe()
	defer cancel()
	svc.policy.EndBaseline()

	// New device in baseline: created but reason "" (not a "create" reason).
	svc.policy.BeginBaseline()
	res := &scanResult{}
	if err := svc.ingest(ctx, scanner.Observation{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.79", Confirmed: true, Source: "neighbor"}, res, nil); err != nil {
		t.Fatal(err)
	}
	drain(ch)
	svc.policy.EndBaseline()

	// Online transition -> reason online (start from an offline device).
	d0, _ := st.GetDeviceByMAC(ctx, "aa:bb:cc:00:00:01")
	if _, _, err := st.SetOnline(ctx, d0.ID, false, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	d, _ := st.GetDeviceByMAC(ctx, "aa:bb:cc:00:00:01")
	svc.applyConfirm(ctx, d, "icmp", time.Now())
	reasons := drainDeviceReasons(ch)
	if len(reasons) != 1 || reasons[0] != "online" {
		t.Fatalf("online reasons = %v", reasons)
	}

	// IP change -> the follow-up broadcast carries reason ip_change.
	if err := svc.ingest(ctx, scanner.Observation{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.85", Confirmed: true, Source: "neighbor"}, res, nil); err != nil {
		t.Fatal(err)
	}
	reasons = drainDeviceReasons(ch)
	sawIPChange := false
	for _, r := range reasons {
		if r == "ip_change" {
			sawIPChange = true
		}
	}
	if !sawIPChange {
		t.Errorf("ip change reasons = %v", reasons)
	}
}

func drain(ch <-chan notify.Event) {
	for len(ch) > 0 {
		<-ch
	}
}

func drainDeviceReasons(ch <-chan notify.Event) []string {
	var out []string
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type != notify.EventDevice {
			continue
		}
		if p, ok := ev.Payload.(map[string]any); ok {
			if r, ok := p["reason"].(string); ok {
				out = append(out, r)
			}
		}
	}
	return out
}
