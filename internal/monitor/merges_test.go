package monitor

import (
	"context"
	"testing"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

func seedMergeSnapshot(t *testing.T, st *store.Store) (ipadReal, ipadRand, macReal, macRand, singleRand, gateway scanner.Device) {
	t.Helper()
	ctx := context.Background()
	var err error
	ipadReal, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:03:93:00:00:01", IP: "192.168.1.108", Hostname: "myipad",
		Name: "ipad pro", Vendor: "Apple", Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 100, LastSeen: 900,
	})
	if err != nil {
		t.Fatal(err)
	}
	ipadRand, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "02:aa:bb:cc:dd:41", IP: "192.168.1.106", Hostname: "myipad",
		Vendor: scanner.RandomMACVendor, Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 200, LastSeen: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	macReal, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:03:93:00:00:04", IP: "192.168.1.49", Hostname: "demacbook-air",
		Vendor: "Apple", Model: "Mac14,2", Type: scanner.TypePhone, Online: true,
		Services: []string{"raop", "airplay", "companion-link", "asquic"}, FirstSeen: 300, LastSeen: 900,
	})
	if err != nil {
		t.Fatal(err)
	}
	macRand, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.114", Hostname: "demacbook-air",
		Vendor: scanner.RandomMACVendor, Model: "0,1,2", Type: scanner.TypePhone,
		Services: []string{"raop", "airplay", "companion-link", "asquic"}, FirstSeen: 400, LastSeen: 500,
	})
	if err != nil {
		t.Fatal(err)
	}
	singleRand, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "02:aa:bb:cc:dd:52", IP: "192.168.1.110", Hostname: "ipad-4",
		Vendor: scanner.RandomMACVendor, Model: "J407AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 500, LastSeen: 600,
	})
	if err != nil {
		t.Fatal(err)
	}
	gateway, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "Huawei IGD",
		Vendor: "Huawei", Model: "Huawei EchoLife Series", IsGateway: true,
		Type: scanner.TypeRouter, Online: true, Services: []string{"igd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestRecomputeMergesAutoGroupsAndSSE(t *testing.T) {
	ft := &fakeTailnet{}
	svc, st, center := newTailnetTestService(t, ft)
	ctx := context.Background()
	ipadReal, ipadRand, macReal, macRand, singleRand, gateway := seedMergeSnapshot(t, st)
	ch, cancel := center.Subscribe()
	defer cancel()

	if err := svc.RecomputeMerges(ctx); err != nil {
		t.Fatal(err)
	}
	active, err := st.ListActiveDeviceMerges(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("active merges = %+v err=%v", active, err)
	}
	byPair := map[[2]int64]store.DeviceMerge{}
	for _, m := range active {
		byPair[[2]int64{m.PrimaryDeviceID, m.MergedDeviceID}] = m
	}
	ipad, ok := byPair[[2]int64{ipadReal.ID, ipadRand.ID}]
	if !ok || ipad.Source != scanner.MergeSourceAutoModelHostname || ipad.Confidence != scanner.MergeConfidenceStrong {
		t.Errorf("ipad merge = %+v", ipad)
	}
	mac, ok := byPair[[2]int64{macReal.ID, macRand.ID}]
	if !ok || mac.Source != scanner.MergeSourceAutoHostnameServices || mac.Confidence != scanner.MergeConfidenceStrong {
		t.Errorf("macbook merge = %+v", mac)
	}
	for _, m := range active {
		if m.PrimaryDeviceID == gateway.ID || m.MergedDeviceID == gateway.ID {
			t.Errorf("gateway merged: %+v", m)
		}
		if m.PrimaryDeviceID == singleRand.ID || m.MergedDeviceID == singleRand.ID {
			t.Errorf("single random device merged: %+v", m)
		}
	}
	// Device views and SSE reason merge_change.
	p, _ := st.GetDevice(ctx, ipadReal.ID)
	s, _ := st.GetDevice(ctx, ipadRand.ID)
	if len(p.MergedDevices) != 1 || p.MergedDevices[0].ID != ipadRand.ID || s.MergedInto != ipadReal.ID {
		t.Errorf("views primary=%+v secondary=%+v", p, s)
	}
	// The macbook group has an online member, so group_online is true on both.
	ms, _ := st.GetDevice(ctx, macRand.ID)
	if !ms.GroupOnline {
		t.Errorf("macbook group_online should be true via online primary: %+v", ms)
	}
	if p.GroupOnline || s.GroupOnline {
		t.Errorf("offline ipad group_online should be false: p=%v s=%v", p.GroupOnline, s.GroupOnline)
	}
	saw := map[int64]bool{}
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type != notify.EventDevice {
			continue
		}
		if pm, ok := ev.Payload.(map[string]any); ok && pm["reason"] == "merge_change" {
			if _, hasDevice := pm["device"]; hasDevice {
				if id, ok := pm["id"].(int64); ok {
					saw[id] = true
				}
			}
		}
	}
	for _, id := range []int64{ipadReal.ID, ipadRand.ID, macReal.ID, macRand.ID} {
		if !saw[id] {
			t.Errorf("missing merge_change SSE for device %d (saw=%v)", id, saw)
		}
	}

	// Second recompute is a no-op (no extra rows, no SSE).
	if err := svc.RecomputeMerges(ctx); err != nil {
		t.Fatal(err)
	}
	active2, _ := st.ListActiveDeviceMerges(ctx)
	if len(active2) != 2 || active2[0].ID != active[0].ID {
		t.Errorf("idempotent recompute changed rows: %+v", active2)
	}
	for len(ch) > 0 {
		<-ch
	}
	if err := svc.RecomputeMerges(ctx); err != nil {
		t.Fatal(err)
	}
	for len(ch) > 0 {
		ev := <-ch
		if pm, ok := ev.Payload.(map[string]any); ok && pm["reason"] == "merge_change" {
			t.Errorf("unchanged recompute broadcast merge_change: %+v", pm)
		}
	}
}

func TestRecomputeMergesPreservesManualAndBlocked(t *testing.T) {
	ft := &fakeTailnet{}
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	ipadReal, ipadRand, macReal, macRand, singleRand, _ := seedMergeSnapshot(t, st)

	// Manual link: singleRand becomes a manual secondary of macReal (no
	// automatic evidence between them).
	if _, _, err := st.SetManualMerge(ctx, macReal.ID, singleRand.ID, "用户手动合并", 100); err != nil {
		t.Fatal(err)
	}
	// Manual unlink: block the ipad pair.
	if _, _, err := st.SetManualMergeBlock(ctx, ipadReal.ID, ipadRand.ID, "", 100); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeMerges(ctx); err != nil {
		t.Fatal(err)
	}
	active, err := st.ListActiveDeviceMerges(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[[2]int64]store.DeviceMerge{}
	for _, m := range active {
		got[[2]int64{m.PrimaryDeviceID, m.MergedDeviceID}] = m
	}
	if len(active) != 2 {
		t.Fatalf("active = %+v", active)
	}
	if m, ok := got[[2]int64{macReal.ID, singleRand.ID}]; !ok || m.Source != scanner.MergeSourceManual {
		t.Errorf("manual merge lost/changed: %+v", got)
	}
	if m, ok := got[[2]int64{macReal.ID, macRand.ID}]; !ok || m.Source != scanner.MergeSourceAutoHostnameServices {
		t.Errorf("automatic macbook merge missing: %+v", got)
	}
	for _, m := range active {
		if m.MergedDeviceID == ipadRand.ID {
			t.Errorf("blocked ipad pair was merged: %+v", m)
		}
	}
	all, _ := st.ListDeviceMerges(ctx)
	blockedCount := 0
	for _, m := range all {
		if m.ManualBlocked {
			blockedCount++
		}
	}
	if blockedCount != 1 {
		t.Errorf("manual block rows = %d, want 1 (%+v)", blockedCount, all)
	}
	// Blocked devices report merge_blocked.
	r, _ := st.GetDevice(ctx, ipadRand.ID)
	if !r.MergeBlocked || r.MergedInto != 0 {
		t.Errorf("blocked secondary view = %+v", r)
	}
}

func TestIngestNewRandomDeviceAutoMergesAndEnrichRecomputes(t *testing.T) {
	ft := &fakeTailnet{}
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	svc.policy.EndBaseline()
	realIPad, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:03:93:00:00:01", IP: "192.168.1.108", Hostname: "myipad",
		Vendor: "Apple", Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 100, LastSeen: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A new random MAC shows up with the same hostname/model via ingest.
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "02:aa:bb:cc:dd:41", IP: "192.168.1.106", Hostname: "myipad",
		Model: "J617AP", Services: []string{"companion-link"}, Confirmed: true, Source: "mdns",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	randDev, err := st.GetDeviceByMAC(ctx, "02:aa:bb:cc:dd:41")
	if err != nil {
		t.Fatal(err)
	}
	if randDev.MergedInto != realIPad.ID {
		t.Fatalf("ingest did not auto-merge new random device: %+v", randDev)
	}
	// After the device goes offline and comes back online, membership stays.
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "02:aa:bb:cc:dd:41", IP: "192.168.1.106", Hostname: "myipad",
		Model: "J617AP", Services: []string{"companion-link"}, Confirmed: true, Source: "arp",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	p, _ := st.GetDevice(ctx, realIPad.ID)
	if len(p.MergedDevices) != 1 || p.MergedDevices[0].ID != randDev.ID {
		t.Errorf("primary after second ingest = %+v", p.MergedDevices)
	}
}
