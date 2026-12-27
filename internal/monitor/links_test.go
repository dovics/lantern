package monitor

import (
	"context"
	"testing"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

func TestTailnetSyncCapturesCurAddrAndAutoLinksLAN(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "nMac", HostName: "我的MacBook Air", DNSName: "macbook-air.example-tailnet.ts.net",
			OS: "macOS", IPv4: "100.64.0.104", CurAddr: "192.168.1.49:41641", Online: true},
		tailnet.Node{ID: "nDev1", HostName: "dev-tm1604", DNSName: "dev-tm1604.example-tailnet.ts.net",
			OS: "linux", IPv4: "100.64.0.107", CurAddr: "", Online: true},
	), nil)
	svc, st, center := newTailnetTestService(t, ft)
	ctx := context.Background()

	// Seed two LAN devices: one matches by IP (cur_addr) + hostname, one by
	// hostname only.
	lanMac, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:03:93:00:00:04", IP: "192.168.1.49", Hostname: "macbook-air",
		Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lanDev1, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604",
		Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := center.Subscribe()
	defer cancel()

	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	mac, err := st.GetDeviceByTailnetID(ctx, "nMac")
	if err != nil || mac.CurAddr != "192.168.1.49:41641" {
		t.Fatalf("mac tailnet cur_addr = %q err=%v", mac.CurAddr, err)
	}
	dev1, err := st.GetDeviceByTailnetID(ctx, "nDev1")
	if err != nil || dev1.CurAddr != "" {
		t.Fatalf("dev1 tailnet cur_addr = %q err=%v", dev1.CurAddr, err)
	}
	links, err := st.ListActiveDeviceLinks(ctx)
	if err != nil || len(links) != 2 {
		t.Fatalf("active links = %+v err=%v", links, err)
	}
	byTN := map[int64]int64{}
	for _, l := range links {
		byTN[l.TailnetDeviceID] = l.LanDeviceID
		switch l.TailnetDeviceID {
		case mac.ID:
			if l.LanDeviceID != lanMac.ID || l.Source != scanner.LinkSourceAutoCurAddr || l.Confidence != scanner.LinkConfidenceStrong {
				t.Errorf("mac link = %+v", l)
			}
		case dev1.ID:
			if l.LanDeviceID != lanDev1.ID || l.Source != scanner.LinkSourceAutoHostname || l.Confidence != scanner.LinkConfidenceStrong {
				t.Errorf("dev1 link = %+v", l)
			}
		}
	}
	if len(byTN) != 2 {
		t.Errorf("links by tailnet = %v", byTN)
	}
	// Device views carry the link (and SSE broadcasts happened with reason
	// link_change for the changed devices).
	gl, _ := st.GetDevice(ctx, lanMac.ID)
	if gl.Link == nil || gl.Link.Source != scanner.LinkSourceAutoCurAddr || gl.Link.LinkedDevice.ID != mac.ID ||
		gl.Link.LinkedDevice.OS != "macOS" || gl.Link.LinkedDevice.Network != "tailnet" {
		t.Errorf("lan mac link view = %+v", gl.Link)
	}
	gt, _ := st.GetDevice(ctx, mac.ID)
	if gt.Link == nil || gt.Link.LinkedDeviceID != lanMac.ID || gt.Link.LinkedDevice.MAC != "00:03:93:00:00:04" {
		t.Errorf("tailnet mac link view = %+v", gt.Link)
	}
	sawLinkChange := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type != notify.EventDevice {
			continue
		}
		if pm, ok := ev.Payload.(map[string]any); ok {
			if pm["reason"] == "link_change" {
				if _, hasDevice := pm["device"]; hasDevice {
					sawLinkChange = true
				}
			}
		}
	}
	if !sawLinkChange {
		t.Error("expected SSE device event with reason link_change after auto-linking")
	}

	// CurAddr disappears (relay fallback): the strong hostname association
	// survives because the tailnet DNSName label "macbook-air"
	// normalizes to the LAN hostname "macbook-air" (source downgrades
	// from auto_cur_addr to auto_hostname, confidence stays strong).
	ft.set(tailnetStatus(
		tailnet.Node{ID: "nMac", HostName: "我的MacBook Air", DNSName: "macbook-air.example-tailnet.ts.net",
			OS: "macOS", IPv4: "100.64.0.104", CurAddr: "", Online: true},
		tailnet.Node{ID: "nDev1", HostName: "dev-tm1604", DNSName: "dev-tm1604.example-tailnet.ts.net",
			OS: "linux", IPv4: "100.64.0.107", CurAddr: "", Online: true},
	), nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	mac, _ = st.GetDeviceByTailnetID(ctx, "nMac")
	if mac.CurAddr != "" {
		t.Errorf("cur_addr not cleared on relay fallback: %q", mac.CurAddr)
	}
	link, err := st.GetActiveLinkForDevice(ctx, mac.ID)
	if err != nil {
		t.Fatalf("link lost after cur_addr disappeared: %v", err)
	}
	if link.Source != scanner.LinkSourceAutoHostname || link.Confidence != scanner.LinkConfidenceStrong {
		t.Errorf("fallback link = %+v, want auto_hostname strong", link)
	}
}

func TestRecomputeLinksOnLANIPChangeAndOffline(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "laptop", DNSName: "laptop.tail.ts.net", OS: "linux", IPv4: "100.64.0.5",
			CurAddr: "192.168.1.88:41641", Online: true},
	), nil)
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	// LAN device appears later at the matching IP through ingest.
	svc.policy.EndBaseline()
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "aa:bb:cc:00:00:33", IP: "192.168.1.88", Hostname: "unrelated", Confirmed: true, Source: "arp",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	tn, _ := st.GetDeviceByTailnetID(ctx, "n1")
	link, err := st.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || link.Source != scanner.LinkSourceAutoCurAddr {
		t.Fatalf("link after LAN online = %+v err=%v", link, err)
	}
	lanDev, _ := st.GetDevice(ctx, link.LanDeviceID)

	// LAN device moves to another IP -> cur_addr evidence disappears and no
	// hostname matches -> link removed.
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: lanDev.MAC, IP: "192.168.1.97", Hostname: "unrelated", Confirmed: true, Source: "arp",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetActiveLinkForDevice(ctx, tn.ID); err == nil {
		t.Errorf("link should be removed after LAN IP changed away from cur_addr")
	}
}

func TestRecomputeLinksManualOverrideAndUnlinkBlock(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "dev-tm1604", DNSName: "dev-tm1604.tail.ts.net", OS: "linux", IPv4: "100.64.0.5",
			CurAddr: "192.168.1.115:41641", Online: true},
	), nil)
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	lan, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604", Online: true})
	other, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:99", IP: "192.168.1.128", Hostname: "other-box", Online: true})
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	tn, _ := st.GetDeviceByTailnetID(ctx, "n1")
	link, err := st.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || link.LanDeviceID != lan.ID || link.Source != scanner.LinkSourceAutoCurAddr {
		t.Fatalf("initial auto link = %+v err=%v", link, err)
	}

	// Manual relaxation to "other" survives recompute even though auto evidence
	// still points at lan.
	if _, _, err := st.SetManualLink(ctx, other.ID, tn.ID, "用户手动关联", 100); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeLinks(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || got.LanDeviceID != other.ID || got.Source != scanner.LinkSourceManual {
		t.Fatalf("manual link replaced by auto: %+v err=%v", got, err)
	}

	// Manual unlink records a block; recompute must not re-link the pair.
	if _, _, err := st.SetManualBlock(ctx, lan.ID, tn.ID, "", 200); err != nil {
		t.Fatal(err)
	}
	// Remove the manual link to other so auto would try again.
	if _, _, err := st.SetManualBlock(ctx, other.ID, tn.ID, "", 201); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeLinks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetActiveLinkForDevice(ctx, tn.ID); err == nil {
		t.Errorf("blocked pair or manual block was overridden by recompute")
	}
	d, _ := st.GetDevice(ctx, lan.ID)
	if d.LinkBlocked {
		// link_blocked is true because the pair was manually unlinked; the
		// device itself has no active link.
		if d.Link != nil {
			t.Errorf("blocked device has active link: %+v", d.Link)
		}
	}
}

func TestRecomputeDropsWeakSimilarLinkWhenEvidenceDisappears(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "workstation-desktop", DNSName: "workstation-desktop.tail.ts.net",
			OS: "linux", IPv4: "100.64.0.106", CurAddr: "203.0.113.11:2048", Online: true},
	), nil)
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	lan, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:14", IP: "192.168.1.112", Hostname: "workstation", Online: true})
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	tn, _ := st.GetDeviceByTailnetID(ctx, "n1")
	link, err := st.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || link.LanDeviceID != lan.ID || link.Source != scanner.LinkSourceAutoSimilar || link.Confidence != scanner.LinkConfidenceWeak {
		t.Fatalf("weak similar link = %+v err=%v", link, err)
	}
	// The LAN hostname changes so the similarity evidence disappears.
	if err := st.UpdateDeviceIdentity(ctx, lan.ID, storeDeviceIdentityHostname("mini-box")); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeLinks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetActiveLinkForDevice(ctx, tn.ID); err == nil {
		t.Errorf("weak link should be removed once the similarity evidence disappears")
	}
}

func storeDeviceIdentityHostname(h string) store.DeviceIdentity {
	return store.DeviceIdentity{Hostname: h}
}
