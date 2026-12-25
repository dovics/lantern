//go:build integration

// UPnP integration tests run against the real home router (Huawei optical
// modem on 192.168.1.1) from the x99 host or the LANtern container:
//
//	go test -tags integration -v -run TestIntegrationUPnP ./internal/upnp/
//
// They are read-only unless LANTERN_UPNP_WRITE_TEST=1 is set, in which case a
// single test mapping (TCP 45690, lease 60, description "lantern: it-test") is
// created, verified and deleted again, and the mapping table is asserted to be
// restored exactly. The tests require host networking so SSDP reaches the LAN.
package upnp

import (
	"context"
	"os"
	"sort"
	"testing"
	"time"
)

func integrationIGD(t *testing.T) *GoupnpIGD {
	t.Helper()
	g := NewGoupnpIGD("", nil)
	g.DiscoverTimeout = 5 * time.Second
	g.SOAPTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := g.Discover(ctx)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	t.Logf("IGD: name=%q control=%s udn=%s", info.FriendlyName, info.ControlURL, info.UDN)
	return g
}

func TestIntegrationUPnPDiscoverAndList(t *testing.T) {
	g := integrationIGD(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	entries, err := g.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(entries) > CapacityEstimate {
		t.Errorf("more than capacity entries: %d", len(entries))
	}
	for _, e := range entries {
		t.Logf("  %s %d -> %s:%d lease=%d desc=%q enabled=%v", e.Protocol, e.ExternalPort, e.InternalIP, e.InternalPort, e.LeaseDuration, e.Description, e.Enabled)
	}
	ip, err := g.ExternalIP(ctx)
	if err != nil {
		t.Fatalf("external ip: %v", err)
	}
	if !isUsablePublicIP(ip) {
		t.Errorf("external ip = %q", ip)
	}
	t.Logf("external ip: %s", ip)
}

func TestIntegrationUPnPWriteCycle(t *testing.T) {
	if os.Getenv("LANTERN_UPNP_WRITE_TEST") != "1" {
		t.Skip("set LANTERN_UPNP_WRITE_TEST=1 to create/delete a temporary mapping")
	}
	g := integrationIGD(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	entries, err := g.List(ctx)
	if err != nil {
		t.Fatalf("baseline list: %v", err)
	}
	baseline := canonical(entries)
	if len(baseline) >= CapacityEstimate-1 {
		t.Skipf("table nearly full (%d entries); refusing to write", len(baseline))
	}
	const port = 45690
	if _, err := g.GetSpecific(ctx, "TCP", port); err == nil {
		t.Skipf("test port %d is already in use; refusing to touch it", port)
	}
	m := RouterMapping{Protocol: "TCP", ExternalPort: port, InternalPort: port,
		InternalIP: "192.168.1.59", Description: OwnedDescription("it-test"), Enabled: true, LeaseDuration: 60}
	if err := g.Add(ctx, m); err != nil {
		t.Fatalf("add: %v", err)
	}
	defer func() {
		if err := g.Delete(ctx, "TCP", port); err != nil && !IsNoSuchEntry(err) {
			t.Errorf("cleanup delete: %v", err)
		}
		after, err := g.List(ctx)
		if err != nil {
			t.Fatalf("final list: %v", err)
		}
		if got := canonical(after); !equalSlices(got, baseline) {
			t.Errorf("baseline not restored:\nbefore=%v\nafter=%v", baseline, got)
		} else {
			t.Logf("baseline restored exactly (%d entries)", len(baseline))
		}
	}()
	got, err := g.GetSpecific(ctx, "TCP", port)
	if err != nil {
		t.Fatalf("readback: %v", err)
	}
	if got.Description != "lantern: it-test" || got.InternalPort != port || got.LeaseDuration != 60 {
		t.Errorf("readback = %+v", got)
	}
	listed, err := g.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range listed {
		if e.Protocol == "TCP" && e.ExternalPort == port {
			found = true
		}
	}
	if !found {
		t.Error("new mapping not in enumeration")
	}
}

func canonical(ms []RouterMapping) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, MappingKey(m.Protocol, m.ExternalPort)+"|"+m.InternalIP+"|"+itoa(m.InternalPort)+"|"+m.Description+"|"+itoa(m.LeaseDuration))
	}
	sort.Strings(out)
	return out
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
