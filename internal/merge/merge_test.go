package merge

import (
	"reflect"
	"testing"
)

func dev(id int64, mac, hostname, vendor, model string, services ...string) Device {
	if services == nil {
		services = []string{}
	}
	return Device{ID: id, Network: "lan", MAC: mac, Hostname: hostname, Vendor: vendor, Model: model, Services: services, FirstSeen: 1000 + id}
}

func matches(m []Match) map[[2]int64]Match {
	out := map[[2]int64]Match{}
	for _, x := range m {
		out[[2]int64{x.PrimaryDeviceID, x.MergedDeviceID}] = x
	}
	return out
}

// The real x99 snapshot (2026-12-27) with its expected outcome.
func x99Snapshot() []Device {
	return []Device{
		{ID: 1, Network: "lan", MAC: "00:fa:00:00:00:02", IP: "192.168.1.89", Online: true, FirstSeen: 1},
		{ID: 2, Network: "lan", MAC: "02:aa:bb:cc:dd:61", IP: "192.168.1.116", Hostname: "11111111-2222-4333-8444-555555555555", Vendor: "随机 MAC", Online: true, Services: []string{}, FirstSeen: 2},
		dev(3, "00:03:93:00:00:01", "myipad", "Apple", "J617AP", "companion-link"),
		{ID: 4, Network: "lan", MAC: "00:fa:00:00:00:03", IP: "192.168.1.18", Hostname: "33333333-4444-4555-8666-777777777777", Name: "Windows Desktop", Online: true, Services: []string{"win-desktop"}},
		{ID: 5, Network: "lan", MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604", Name: "DevLaptop", Vendor: "Intel Corporate", Online: true, Services: []string{"tailremote"}},
		dev(6, "02:aa:bb:cc:dd:52", "ipad-4", "随机 MAC", "J407AP", "companion-link"),
		{ID: 7, Network: "lan", MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "Huawei IGD", Vendor: "Huawei", Model: "Huawei EchoLife Series", IsGateway: true, Online: true, Services: []string{"layer3-forwarding", "wan-ip-connection", "igd"}},
		{ID: 8, Network: "lan", MAC: "00:e0:fc:00:00:02", IP: "192.168.1.17", Name: "子路由", Vendor: "Huawei Technologies", Online: true, Services: []string{"igd", "network-sync-service"}},
		dev(9, "02:aa:bb:cc:dd:37", "demacbook-air", "随机 MAC", "0,1,2", "raop", "airplay", "companion-link", "asquic"),
		dev(10, "00:03:93:00:00:02", "22222222-3333-4444-8555-666666666666", "Apple", "", "asquic"),
		dev(11, "02:aa:bb:cc:dd:63", "", "随机 MAC", ""),
		{ID: 12, Network: "lan", MAC: "00:fa:00:00:00:04", Online: false},
		dev(20, "02:aa:bb:cc:dd:62", "myiphone", "随机 MAC", "", "asquic"),
		dev(21, "02:aa:bb:cc:dd:41", "myipad", "随机 MAC", "J617AP", "companion-link"),
		dev(22, "00:03:93:00:00:04", "demacbook-air", "Apple", "Mac14,2", "raop", "airplay", "companion-link", "asquic"),
	}
}

func TestX99SnapshotMergesExactlyIPadAndMacBook(t *testing.T) {
	plan := Compute(x99Snapshot(), nil, nil)
	got := matches(plan.Merges)
	if len(got) != 2 {
		t.Fatalf("merges = %+v, want exactly 2", plan.Merges)
	}
	ipad, ok := got[[2]int64{3, 21}]
	if !ok || ipad.Source != SourceAutoModelHostname || ipad.Confidence != ConfidenceStrong {
		t.Errorf("ipad merge = %+v (all=%+v)", ipad, plan.Merges)
	}
	if ipad.Reason != "相同型号 J617AP 与主机名 myipad" {
		t.Errorf("ipad reason = %q", ipad.Reason)
	}
	macbook, ok := got[[2]int64{22, 9}]
	if !ok || macbook.Source != SourceAutoHostnameServices || macbook.Confidence != ConfidenceStrong {
		t.Errorf("macbook merge = %+v (all=%+v)", macbook, plan.Merges)
	}
	// Single random devices, gateways, UUID hostnames and id 20 are untouched.
	for _, id := range []int64{1, 2, 6, 10, 11, 20} {
		for _, m := range plan.Merges {
			if m.MergedDeviceID == id || m.PrimaryDeviceID == id {
				t.Errorf("device %d unexpectedly merged: %+v", id, m)
			}
		}
	}
	if len(plan.Ambiguous) != 0 {
		t.Errorf("ambiguous = %+v, want none", plan.Ambiguous)
	}
}

func TestComputeOrderIndependent(t *testing.T) {
	base := x99Snapshot()
	planA := Compute(base, nil, nil)
	// Reverse the input slice.
	rev := make([]Device, len(base))
	for i := range base {
		rev[i] = base[len(base)-1-i]
	}
	planB := Compute(rev, nil, nil)
	if !reflect.DeepEqual(planA, planB) {
		t.Errorf("order dependent:\nA=%+v\nB=%+v", planA, planB)
	}
}

func TestModelHostnameStrong(t *testing.T) {
	a := dev(1, "00:03:93:00:00:04", "my-ipad.local", "Apple", "J617AP", "companion-link")
	b := dev(2, "02:aa:bb:cc:dd:41", "My-iPad", "随机 MAC", "j617ap")
	ev := Evaluate(a, b)
	if !ev.OK || ev.Source != SourceAutoModelHostname || ev.Confidence != ConfidenceStrong {
		t.Fatalf("ev = %+v", ev)
	}
	// Non-Apple random device on the other side with Apple model + matching
	// hostname: model is Apple evidence, so it still merges.
	c := dev(3, "aa:bb:cc:dd:ee:ff", "my-ipad", "随机 MAC", "J617AP")
	if ev := Evaluate(c, a); !ev.OK || ev.Source != SourceAutoModelHostname {
		t.Errorf("unknown-vendor random + Apple peer ev = %+v", ev)
	}
}

func TestHostnameServicesStrongAndModelConflict(t *testing.T) {
	a := dev(1, "00:03:93:00:00:04", "demacbook-air", "Apple", "Mac14,2", "raop", "airplay", "companion-link", "asquic")
	b := dev(2, "02:aa:bb:cc:dd:37", "demacbook-air", "随机 MAC", "0,1,2", "raop", "airplay", "companion-link", "asquic")
	ev := Evaluate(a, b)
	if !ev.OK || ev.Source != SourceAutoHostnameServices || ev.Confidence != ConfidenceStrong {
		t.Fatalf("ev = %+v", ev)
	}
	// Both meaningful but different models: never merge even with same
	// hostname and shared services.
	c := dev(3, "02:aa:bb:cc:dd:38", "demacbook-air", "随机 MAC", "J617AP", "raop", "airplay")
	if ev := Evaluate(a, c); ev.OK {
		t.Errorf("conflicting meaningful models merged: %+v", ev)
	}
	// Same hostname without shared services and without model: weak.
	d := dev(4, "02:aa:bb:cc:dd:39", "demacbook-air", "随机 MAC", "")
	if ev := Evaluate(a, d); !ev.OK || ev.Source != SourceAutoHostname || ev.Confidence != ConfidenceWeak {
		t.Errorf("hostname-only ev = %+v", ev)
	}
}

func TestModelServicesWeak(t *testing.T) {
	a := dev(1, "00:03:93:00:00:04", "ipad-pro", "Apple", "J617AP", "companion-link")
	b := dev(2, "02:aa:bb:cc:dd:41", "other-name", "随机 MAC", "J617AP", "companion-link")
	ev := Evaluate(a, b)
	if !ev.OK || ev.Source != SourceAutoModelServices || ev.Confidence != ConfidenceWeak {
		t.Fatalf("ev = %+v", ev)
	}
	// Same model but no shared service and different hostname: no evidence.
	c := dev(3, "02:aa:bb:cc:dd:44", "other-name", "随机 MAC", "J617AP", "raop")
	if ev := Evaluate(a, c); ev.OK {
		t.Errorf("model without shared service merged: %+v", ev)
	}
}

func TestMeaninglessModelsAndHostnames(t *testing.T) {
	if ModelMeaningful("0,1,2") || ModelMeaningful("Huawei EchoLife Series") || ModelMeaningful("") || ModelMeaningful("12345") {
		t.Error("meaningless model accepted")
	}
	for _, m := range []string{"J617AP", "J407AP", "Mac14,2", "iPhone15,2", "iPad13,4"} {
		if !ModelMeaningful(m) || !IsAppleModel(m) {
			t.Errorf("apple model %q rejected", m)
		}
	}
	if IsAppleModel("0,1,2") {
		t.Error("0,1,2 treated as Apple model")
	}
	if NormalizeHostname("22222222-3333-4444-8555-666666666666") != "" {
		t.Error("UUID hostname should not be usable")
	}
	if NormalizeHostname("11111111-2222-4333-8444-555555555555") != "" {
		t.Error("UUID hostname should not be usable")
	}
	if NormalizeHostname("ipd") != "" {
		t.Error("short hostname should not be usable")
	}
}

func TestGatewaysAndNonAppleExcluded(t *testing.T) {
	gw := dev(1, "00:e0:fc:00:00:01", "myipad", "Huawei", "J617AP", "companion-link")
	gw.IsGateway = true
	apple := dev(2, "00:03:93:00:00:01", "myipad", "Apple", "J617AP", "companion-link")
	if ev := Evaluate(gw, apple); ev.OK {
		t.Errorf("gateway participated: %+v", ev)
	}
	rand := dev(3, "02:aa:bb:cc:dd:41", "myipad", "随机 MAC", "J617AP", "companion-link")
	plan := Compute([]Device{gw, apple, rand}, nil, nil)
	if len(plan.Merges) != 1 || plan.Merges[0].PrimaryDeviceID != 2 || plan.Merges[0].MergedDeviceID != 3 {
		t.Errorf("plan with gateway = %+v", plan.Merges)
	}
	// Two non-Apple devices (even with one random MAC) are not merged.
	x := dev(10, "02:aa:bb:cc:dd:45", "same-name", "随机 MAC", "X100", "smb")
	y := dev(11, "02:aa:bb:cc:dd:52", "same-name", "随机 MAC", "X100", "smb")
	if ev := Evaluate(x, y); ev.OK {
		t.Errorf("non-Apple pair merged: %+v", ev)
	}
	// Tailnet devices never participate.
	tn := dev(20, "", "myipad", "Apple", "J617AP", "companion-link")
	tn.Network = "tailnet"
	if ev := Evaluate(tn, apple); ev.OK {
		t.Errorf("tailnet device merged: %+v", ev)
	}
}

func TestRealOUIOnlyPairNeverMerges(t *testing.T) {
	a := dev(1, "00:03:93:00:00:01", "myipad", "Apple", "J617AP", "companion-link")
	b := dev(2, "00:03:93:00:00:04", "myipad", "Apple", "J617AP", "companion-link")
	if ev := Evaluate(a, b); ev.OK {
		t.Errorf("two real-OUI devices merged: %+v", ev)
	}
	if plan := Compute([]Device{a, b}, nil, nil); len(plan.Merges) != 0 {
		t.Errorf("real-OUI pair merged: %+v", plan.Merges)
	}
	// Manual merge of two real MACs is respected (preserved by caller, not
	// emitted as an automatic match).
	plan := Compute([]Device{a, b}, []ManualMerge{{PrimaryDeviceID: 1, MergedDeviceID: 2}}, nil)
	for _, m := range plan.Merges {
		if m.MergedDeviceID == 2 || m.MergedDeviceID == 1 {
			t.Errorf("manual-merged real device also auto-merged: %+v", m)
		}
	}
}

func TestMultipleRandomMACsOneGroup(t *testing.T) {
	real := dev(1, "00:03:93:00:00:04", "demacbook-air", "Apple", "Mac14,2", "raop", "airplay", "companion-link")
	r1 := dev(2, "02:aa:bb:cc:dd:37", "demacbook-air", "随机 MAC", "0,1,2", "raop", "airplay")
	r2 := dev(3, "02:aa:bb:cc:dd:38", "demacbook-air", "随机 MAC", "", "companion-link")
	r3 := dev(4, "02:aa:bb:cc:dd:39", "", "随机 MAC", "Mac14,2", "raop")
	plan := Compute([]Device{real, r1, r2, r3}, nil, nil)
	got := matches(plan.Merges)
	if len(got) != 3 {
		t.Fatalf("merges = %+v", plan.Merges)
	}
	for _, id := range []int64{2, 3, 4} {
		if m, ok := got[[2]int64{1, id}]; !ok {
			t.Errorf("missing merge 1<-%d: %+v", id, plan.Merges)
		} else if m.PrimaryDeviceID != 1 {
			t.Errorf("wrong primary for %d: %+v", id, m)
		}
	}
	// Primary preference: real OUI > user name > online > first_seen > id.
	a := dev(10, "02:aa:bb:cc:dd:41", "name", "随机 MAC", "J617AP")
	b := dev(11, "02:aa:bb:cc:dd:52", "name", "随机 MAC", "J617AP")
	a.FirstSeen, b.FirstSeen = 500, 500
	if !betterPrimary(a, b) || betterPrimary(b, a) {
		t.Error("smaller id should win a full tie")
	}
	a.Name = "custom"
	if !betterPrimary(a, b) {
		t.Error("user-named device should win")
	}
}

func TestAmbiguousTwoCoresNotMerged(t *testing.T) {
	// Two real-MAC Apple cores with the same hostname+model (e.g. two iPads
	// with the same default name) and one random MAC that matches both.
	coreA := dev(1, "00:03:93:00:00:01", "ipad", "Apple", "J617AP", "companion-link")
	coreA.Hostname = "shared-ipad"
	coreB := dev(2, "00:03:93:00:00:04", "shared-ipad", "Apple", "J617AP", "companion-link")
	coreB.Hostname = "shared-ipad"
	rand := dev(3, "02:aa:bb:cc:dd:41", "shared-ipad", "随机 MAC", "J617AP", "companion-link")
	plan := Compute([]Device{coreA, coreB, rand}, nil, nil)
	if len(plan.Merges) != 0 {
		t.Fatalf("ambiguous random device merged: %+v", plan.Merges)
	}
	if len(plan.Ambiguous) != 1 || plan.Ambiguous[0].DeviceID != 3 || len(plan.Ambiguous[0].CandidateIDs) != 2 {
		t.Errorf("ambiguous = %+v", plan.Ambiguous)
	}
	// If the two cores share a hostname but one has a conflicting meaningful
	// model, the random device matches only the compatible core.
	coreB.Model = "J407AP"
	plan = Compute([]Device{coreA, coreB, rand}, nil, nil)
	if len(plan.Merges) != 1 || plan.Merges[0].PrimaryDeviceID != 1 || plan.Merges[0].MergedDeviceID != 3 {
		t.Errorf("conflicting-model core should be skipped: %+v", plan.Merges)
	}
	// When the random device's model conflicts with BOTH cores, no candidate
	// remains: nothing merges (models differ -> no merge).
	rand2 := dev(4, "02:aa:bb:cc:dd:44", "shared-ipad", "随机 MAC", "J999AP", "companion-link")
	plan = Compute([]Device{coreA, coreB, rand2}, nil, nil)
	if len(plan.Merges) != 0 {
		t.Errorf("conflicting-model random merged: %+v", plan.Merges)
	}
	// If one core has a stronger evidence priority, the tie breaks by rank:
	// the random device merges with the unique strongest core.
	coreB.Model = "0,1,2"
	plan = Compute([]Device{coreA, coreB, rand}, nil, nil)
	if len(plan.Merges) != 1 || plan.Merges[0].PrimaryDeviceID != 1 || plan.Merges[0].MergedDeviceID != 3 {
		t.Errorf("rank tie-break failed: %+v (ambiguous=%+v)", plan.Merges, plan.Ambiguous)
	}
}

func TestNoTransitiveWrongMerge(t *testing.T) {
	// A is real Apple, B is random matching A (model+hostname). C is random
	// with the same hostname but a conflicting meaningful model: C has no
	// valid evidence with core A, and B (a random secondary) is not a core,
	// so C must not be attached transitively through B.
	a := dev(1, "00:03:93:00:00:01", "myipad", "Apple", "J617AP", "companion-link")
	b := dev(2, "02:aa:bb:cc:dd:41", "myipad", "随机 MAC", "J617AP", "companion-link")
	c := dev(3, "02:aa:bb:cc:dd:52", "myipad", "随机 MAC", "J407AP", "companion-link")
	plan := Compute([]Device{a, b, c}, nil, nil)
	got := matches(plan.Merges)
	if len(got) != 1 || got[[2]int64{1, 2}].MergedDeviceID != 2 {
		t.Fatalf("merges = %+v", plan.Merges)
	}
}

func TestRandomOnlyClusterStrongStar(t *testing.T) {
	// No real MAC seen yet: random-only devices with identical model+hostname
	// are merged into a star around the preferred hub.
	a := dev(5, "02:aa:bb:cc:dd:41", "myipad", "随机 MAC", "J617AP", "companion-link")
	b := dev(6, "02:aa:bb:cc:dd:52", "myipad", "随机 MAC", "J617AP", "companion-link")
	plan := Compute([]Device{a, b}, nil, nil)
	if len(plan.Merges) != 1 || plan.Merges[0].PrimaryDeviceID != 5 || plan.Merges[0].MergedDeviceID != 6 {
		t.Fatalf("random-only strong merge = %+v", plan.Merges)
	}
	// Weak hostname-only between random-only devices is not enough (both are
	// Apple via different Apple services, but they share no service/model).
	c := dev(7, "02:aa:bb:cc:dd:44", "myipad", "随机 MAC", "", "companion-link")
	d := dev(8, "02:aa:bb:cc:dd:53", "myipad", "随机 MAC", "", "asquic")
	plan = Compute([]Device{c, d}, nil, nil)
	if len(plan.Merges) != 0 {
		t.Errorf("random-only weak merge = %+v", plan.Merges)
	}
}

func TestManualAndBlockedHandling(t *testing.T) {
	a := dev(1, "00:03:93:00:00:01", "myipad", "Apple", "J617AP", "companion-link")
	b := dev(2, "02:aa:bb:cc:dd:41", "myipad", "随机 MAC", "J617AP", "companion-link")
	// Blocked pair never merges.
	plan := Compute([]Device{a, b}, nil, []BlockedPair{{DeviceA: 2, DeviceB: 1}})
	if len(plan.Merges) != 0 {
		t.Errorf("blocked pair merged: %+v", plan.Merges)
	}
	// Manual group: a is manual primary of a random device c that has NO
	// automatic evidence with a; auto evidence still attaches b to the same
	// manual root.
	c := dev(3, "02:aa:bb:cc:dd:52", "something-else", "随机 MAC", "")
	plan = Compute([]Device{a, b, c}, []ManualMerge{{PrimaryDeviceID: 1, MergedDeviceID: 3}}, nil)
	got := matches(plan.Merges)
	if len(got) != 1 {
		t.Fatalf("merges = %+v", plan.Merges)
	}
	if m, ok := got[[2]int64{1, 2}]; !ok || m.MergedDeviceID != 2 {
		t.Errorf("auto follower not attached to manual primary: %+v", plan.Merges)
	}
	// A manual primary with a random MAC can also serve as a core for another
	// random follower; the follower attaches to the manual root, not the child.
	r := dev(10, "02:aa:bb:cc:dd:41", "hub-ipad", "随机 MAC", "J617AP", "companion-link")
	child := dev(11, "02:aa:bb:cc:dd:52", "child-ipad", "随机 MAC", "")
	child.Name = "custom"
	f := dev(12, "02:aa:bb:cc:dd:62", "hub-ipad", "随机 MAC", "J617AP", "companion-link")
	plan = Compute([]Device{r, child, f}, []ManualMerge{{PrimaryDeviceID: 10, MergedDeviceID: 11}}, nil)
	if len(plan.Merges) != 1 || plan.Merges[0].PrimaryDeviceID != 10 || plan.Merges[0].MergedDeviceID != 12 {
		t.Errorf("follower under manual-primary = %+v", plan.Merges)
	}
	// Manual child is never auto-reassigned even if it matches another core.
	core := dev(20, "00:03:93:00:00:04", "child-ipad", "Apple", "J407AP", "raop")
	plan = Compute([]Device{r, child, core}, []ManualMerge{{PrimaryDeviceID: 10, MergedDeviceID: 11}}, nil)
	for _, m := range plan.Merges {
		if m.MergedDeviceID == 11 {
			t.Errorf("manual child re-merged: %+v", m)
		}
	}
}

func TestSelfDevicesNeverMerge(t *testing.T) {
	// The self LAN row has a real MAC and the host's name; it must never be a
	// merge core or candidate even if an Apple random-MAC device shares its
	// hostname/model/services.
	self := Device{
		ID: 50, Network: "lan", MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "myipad", Vendor: "LANtern 本机", Model: "J617AP",
		Services: []string{"companion-link"}, Online: true, IsSelf: true, FirstSeen: 1, LastSeen: 999,
	}
	rand := dev(21, "02:aa:bb:cc:dd:41", "myipad", "随机 MAC", "J617AP", "companion-link")
	selfRand := Device{
		ID: 51, Network: "lan", MAC: "62:aa:bb:cc:dd:ee", IP: "192.168.1.65",
		Hostname: "myipad", Vendor: "随机 MAC", Model: "J617AP",
		Services: []string{"companion-link"}, Online: true, IsSelf: true, FirstSeen: 1, LastSeen: 999,
	}
	// Even a manual merge naming a self device is ignored.
	manual := []ManualMerge{{PrimaryDeviceID: self.ID, MergedDeviceID: rand.ID}}
	plan := Compute([]Device{self, rand, selfRand}, manual, nil)
	if len(plan.Merges) != 0 {
		t.Errorf("self devices merged: %+v", plan.Merges)
	}
	// Evaluate rejects self directly too.
	if ev := Evaluate(self, rand); ev.OK {
		t.Errorf("Evaluate(self, rand) = %+v, want not OK", ev)
	}
	if ev := Evaluate(selfRand, rand); ev.OK {
		t.Errorf("Evaluate(selfRand, rand) = %+v, want not OK", ev)
	}
	// A normal real-MAC core + random follower still merges when a self device
	// is present in the input.
	real := dev(3, "00:03:93:00:00:01", "myipad", "Apple", "J617AP", "companion-link")
	plan2 := Compute([]Device{self, selfRand, real, rand}, nil, nil)
	if len(plan2.Merges) != 1 || plan2.Merges[0].PrimaryDeviceID != real.ID || plan2.Merges[0].MergedDeviceID != rand.ID {
		t.Errorf("normal merge broken by self presence: %+v", plan2.Merges)
	}
}
