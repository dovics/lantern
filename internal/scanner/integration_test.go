//go:build integration

// Integration tests exercise the real network primitives on the x99 host or
// inside the LANtern container:
//
//	go test -tags integration -v -run TestIntegration ./internal/scanner/
//	docker compose run --rm --entrypoint "" lantern ... (or exec into the running container)
//
// They are excluded from the default `go test ./...` because they require
// CAP_NET_RAW / root, host networking and a real LAN. Run them with the
// container's environment (LANTERN_IFACE / LANTERN_SUBNET optional).
package scanner

import (
	"context"
	"os"
	"testing"
	"time"
)

func integrationIface(t *testing.T) InterfaceInfo {
	t.Helper()
	info, err := DetectInterface(os.Getenv("LANTERN_IFACE"), os.Getenv("LANTERN_SUBNET"))
	if err != nil {
		t.Fatalf("DetectInterface: %v", err)
	}
	t.Logf("interface: name=%s ip=%s subnet=%s gw=%s mac=%s", info.Name, info.IP, info.Subnet, info.Gateway, info.MAC)
	if info.Name == "" || info.IP == "" {
		t.Fatalf("no interface detected")
	}
	return info
}

func TestIntegrationNeighborTable(t *testing.T) {
	info := integrationIface(t)
	tbl := NewNeighborTable()
	entries, err := tbl.Read(info.Name)
	if err != nil {
		t.Fatalf("neighbor table: %v", err)
	}
	t.Logf("neighbor entries on %s: %d", info.Name, len(entries))
	for _, e := range entries {
		t.Logf("  %s %s state=%s router=%v", e.IP, e.MAC, e.State, e.IsRouter)
	}
}

func TestIntegrationCapabilities(t *testing.T) {
	info := integrationIface(t)
	arp := NewARPScanner(info)
	icmp := NewICMPProber()
	arpErr := arp.CheckCapability()
	icmpErr := icmp.CheckCapability()
	t.Logf("ARP socket capability: err=%v", arpErr)
	t.Logf("ICMP raw socket capability: err=%v", icmpErr)
	if arpErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		obs, err := arp.Probe(ctx, []string{info.Gateway}, 2*time.Second)
		cancel()
		t.Logf("ARP single probe gateway %s: obs=%d err=%v", info.Gateway, len(obs), err)
		for _, o := range obs {
			t.Logf("  observed %s -> %s", o.IP, o.MAC)
		}
	}
	if icmpErr == nil && info.Gateway != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		res, err := icmp.Probe(ctx, info.Gateway)
		cancel()
		t.Logf("ICMP probe gateway %s: online=%v rtt=%s err=%v", info.Gateway, res.Online, res.RTT, err)
	}
}

func TestIntegrationMulticast(t *testing.T) {
	info := integrationIface(t)
	mdns := NewMDNS(info)
	if err := mdns.Start(); err != nil {
		t.Fatalf("mDNS start: %v", err)
	}
	defer mdns.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	sights, err := mdns.Query(ctx, 3*time.Second)
	cancel()
	if err != nil {
		t.Fatalf("mDNS query: %v", err)
	}
	t.Logf("mDNS sightings: %d", len(sights))
	for _, s := range sights {
		t.Logf("  mDNS %s host=%q services=%v", s.IP, s.Hostname, s.Services)
	}

	ssdp := NewSSDP(info)
	if err := ssdp.Start(); err != nil {
		t.Fatalf("SSDP start: %v", err)
	}
	defer ssdp.Close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 4*time.Second)
	sights2, err := ssdp.Query(ctx2, 3*time.Second)
	cancel2()
	if err != nil {
		t.Fatalf("SSDP query: %v", err)
	}
	t.Logf("SSDP sightings: %d", len(sights2))
	for _, s := range sights2 {
		t.Logf("  SSDP %s host=%q vendor=%q services=%v", s.IP, s.Hostname, s.Vendor, s.Services)
	}
}

func TestIntegrationARPScan(t *testing.T) {
	info := integrationIface(t)
	arp := NewARPScanner(info)
	if err := arp.CheckCapability(); err != nil {
		t.Skipf("ARP capability unavailable (degraded): %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	start := time.Now()
	obs, err := arp.Scan(ctx)
	cancel()
	if err != nil {
		t.Fatalf("ARP scan: %v", err)
	}
	t.Logf("ARP /24 scan: %d devices in %s", len(obs), time.Since(start).Round(time.Millisecond))
	for _, o := range obs {
		t.Logf("  arp %s %s", o.IP, o.MAC)
	}
}

func TestIntegrationWOLSend(t *testing.T) {
	info := integrationIface(t)
	sender := NewWOLSender(info)
	// Send a magic packet to a TEST-NET MAC (never a real device) and verify
	// the UDP send itself succeeds without error.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sent, err := sender.Wake(ctx, "02:00:00:00:00:01")
	if err != nil {
		t.Fatalf("WOL send failed: %v", err)
	}
	t.Logf("WOL magic packet sent to: %v", sent)
}
