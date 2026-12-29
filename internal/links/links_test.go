package links

import (
	"reflect"
	"testing"
)

func lan(id int64, ip, hostname, mac string, online bool) Device {
	return Device{ID: id, Network: "lan", IP: ip, Hostname: hostname, MAC: mac, Online: online}
}

func tailnet(id int64, hostname, dnsName, curAddr string, online bool) Device {
	return Device{ID: id, Network: "tailnet", Hostname: hostname, TailnetDNSName: dnsName, CurAddr: curAddr, Online: online}
}

func findMatch(p Plan, lanID, tnID int64) (Match, bool) {
	for _, m := range p.Matches {
		if m.LanDeviceID == lanID && m.TailnetDeviceID == tnID {
			return m, true
		}
	}
	return Match{}, false
}

func TestNormalizeName(t *testing.T) {
	cases := map[string]string{
		"MacBook-Air":                   "macbookair",
		"macbook-air.example-tailnet.ts.net": "macbookair",
		"macbook-air.local":             "macbookair",
		"my-ipad":                    "myipad",
		"myipad":                      "myipad",
		"  Windows_Desktop  ":                 "windowsdesktop",
		"":                                    "",
		"...":                                 "",
		"我的MacBook Air":                  "我的macbookair",
		"Host.Example.COM":                    "host",
	}
	for in, want := range cases {
		if got := NormalizeName(in); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHostnameUsable(t *testing.T) {
	usable := []string{"dev-tm1604", "workstation", "Desktop", "myipad", "ab12"}
	unusable := []string{
		"", "abc", "localhost", "LOCALHOST", "12345678", "0000000000",
		"66666666222243338444555555555555", // UUID without hyphens
		"00fa00000004",                     // 12 hex chars (MAC-like)
		"aa:bb:cc:dd:ee:ff",
	}
	for _, s := range usable {
		if !HostnameUsable(NormalizeName(s)) {
			t.Errorf("HostnameUsable(%q) = false, want true", s)
		}
	}
	for _, s := range unusable {
		if HostnameUsable(NormalizeName(s)) {
			t.Errorf("HostnameUsable(%q) = true, want false (norm=%q)", s, NormalizeName(s))
		}
	}
}

func TestLANIPFromCurAddr(t *testing.T) {
	ok := map[string]string{
		"192.168.1.49:41641": "192.168.1.49",
		"10.0.0.5:41641":     "10.0.0.5",
		"172.16.4.9:41641":   "172.16.4.9",
		"172.31.255.1:1":     "172.31.255.1",
		"192.168.1.49":       "192.168.1.49",
	}
	for in, want := range ok {
		if got := LANIPFromCurAddr(in); got != want {
			t.Errorf("LANIPFromCurAddr(%q) = %q, want %q", in, got, want)
		}
	}
	bad := []string{
		"", "100.64.0.107:41641", "100.64.0.101", "8.8.8.8:41641", "203.0.113.11:2048",
		"172.15.0.1:1", "172.32.0.1:1", "127.0.0.1:41641", "169.254.1.1:1",
		"nue", "192.168.1.49:notaport", "[fd7a::1]:41641", "not-an-ip",
	}
	for _, in := range bad {
		if got := LANIPFromCurAddr(in); got != "" {
			t.Errorf("LANIPFromCurAddr(%q) = %q, want empty", in, got)
		}
	}
}

func TestComputeCurAddrStrongWins(t *testing.T) {
	devs := []Device{
		lan(22, "192.168.1.49", "demacbook-air", "00:03:93:00:00:03", true),
		lan(9, "192.168.1.114", "demacbook-air", "02:aa:bb:cc:dd:37", false),
		tailnet(17, "我的MacBook Air", "macbook-air.example-tailnet.ts.net", "192.168.1.49:41641", true),
	}
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 1 {
		t.Fatalf("matches = %+v, want 1", p.Matches)
	}
	m := p.Matches[0]
	if m.LanDeviceID != 22 || m.TailnetDeviceID != 17 || m.Source != SourceAutoCurAddr || m.Confidence != ConfidenceStrong {
		t.Errorf("match = %+v", m)
	}
	if m.Reason != "Tailscale 直连地址 192.168.1.49 与局域网 IP 一致" {
		t.Errorf("reason = %q", m.Reason)
	}
}

func TestComputeCurAddrIgnoresGatewayAndCGNAT(t *testing.T) {
	devs := []Device{
		{ID: 1, Network: "lan", IP: "192.168.1.1", Hostname: "router", IsGateway: true},
		lan(2, "192.168.1.59", "pc", "aa:bb:cc:00:00:02", true),
		tailnet(10, "router", "router.ts.net", "192.168.1.1:41641", true),
		tailnet(11, "pc", "pc.ts.net", "100.64.0.5:41641", true),
	}
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 0 {
		t.Fatalf("matches = %+v, want none (gateway excluded, CGNAT not LAN)", p.Matches)
	}
}

func TestComputeHostnameExactAndNormalization(t *testing.T) {
	devs := []Device{
		lan(5, "192.168.1.115", "dev-tm1604", "00:02:b3:00:00:01", true),
		lan(6, "192.168.1.108", "My-iPad", "00:03:93:00:00:01", false),
		tailnet(13, "dev-tm1604", "dev-tm1604.example-tailnet.ts.net", "", true),
		tailnet(18, "localhost", "myipad.example-tailnet.ts.net", "", false),
	}
	p := Compute(devs, nil, nil)
	m, ok := findMatch(p, 5, 13)
	if !ok || m.Source != SourceAutoHostname || m.Confidence != ConfidenceStrong {
		t.Fatalf("dev1 match = %+v ok=%v", m, ok)
	}
	if m.Reason != "主机名一致（dev-tm1604）" {
		t.Errorf("reason = %q", m.Reason)
	}
	// "localhost" HostName is ignored; DNSName label myipad matches
	// the LAN "My-iPad" after normalization.
	m2, ok := findMatch(p, 6, 18)
	if !ok || m2.Source != SourceAutoHostname {
		t.Fatalf("ipad match = %+v ok=%v", m2, ok)
	}
	if p.Ambiguous != nil {
		t.Errorf("unexpected ambiguous: %+v", p.Ambiguous)
	}
}

func TestComputeHostnameIgnoresUUIDAndShortNames(t *testing.T) {
	devs := []Device{
		lan(2, "192.168.1.116", "11111111-2222-4333-8444-555555555555", "02:aa:bb:cc:dd:61", true),
		lan(3, "192.168.1.117", "pc", "aa:bb:cc:00:00:03", true),
		tailnet(10, "11111111222243338444555555555555", "", "", false),
		tailnet(11, "PC", "pc.ts.net", "", true),
	}
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 0 {
		t.Fatalf("matches = %+v, want none (UUID and short name unusable)", p.Matches)
	}
}

func TestComputeAmbiguousHostnamePicksRealOnlineAndLeavesRest(t *testing.T) {
	// Two LAN devices share the hostname; one is a real OUI online device,
	// the other a random-MAC offline leftover.
	devs := []Device{
		lan(22, "192.168.1.49", "demacbook-air", "00:03:93:00:00:03", true),
		lan(9, "192.168.1.114", "demacbook-air", "02:aa:bb:cc:dd:37", false),
		tailnet(17, "demacbook-air", "demacbook-air.example-tailnet.ts.net", "", true),
	}
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 1 || p.Matches[0].LanDeviceID != 22 || p.Matches[0].TailnetDeviceID != 17 {
		t.Fatalf("matches = %+v, want LAN 22 <-> tailnet 17", p.Matches)
	}
	if p.Matches[0].Source != SourceAutoHostname {
		t.Errorf("source = %q", p.Matches[0].Source)
	}
	if p.Ambiguous != nil {
		t.Errorf("unexpected ambiguous: %+v", p.Ambiguous)
	}

	// If both candidates are indistinguishable (same random-ness, online,
	// last_seen) the tailnet node stays unlinked and is reported ambiguous.
	devs2 := []Device{
		lan(31, "192.168.1.125", "shared-host", "02:aa:bb:cc:dd:01", false),
		lan(32, "192.168.1.126", "shared-host", "02:aa:bb:cc:dd:02", false),
		tailnet(40, "shared-host", "", "", false),
	}
	p2 := Compute(devs2, nil, nil)
	if len(p2.Matches) != 0 {
		t.Fatalf("matches = %+v, want none for a true tie", p2.Matches)
	}
	if len(p2.Ambiguous) != 1 || p2.Ambiguous[0].TailnetDeviceID != 40 || p2.Ambiguous[0].Kind != SourceAutoHostname {
		t.Fatalf("ambiguous = %+v", p2.Ambiguous)
	}
	if !reflect.DeepEqual(p2.Ambiguous[0].CandidateIDs, []int64{31, 32}) {
		t.Errorf("candidates = %v", p2.Ambiguous[0].CandidateIDs)
	}
}

func TestComputeSimilarConservative(t *testing.T) {
	// Positive: shorter normalized len >= 6 and token-boundary prefix/suffix.
	if !SimilarNames("workstation-desktop", "workstation") {
		t.Error("workstation-desktop ~ workstation should be similar")
	}
	if !SimilarNames("Windows Desktop", "Desktop") {
		t.Error("Windows Desktop ~ Desktop should be similar")
	}
	if !SimilarNames("remote-work-lab", "work-lab") {
		t.Error("suffix token match should be similar")
	}
	// Negative: too short, no boundary, pure substring.
	for _, c := range [][2]string{
		{"workstation-desktop", "arch"},
		{"ipad-pro-11-4th-gen-wifi", "ipad-4"}, // shorter norm "ipad4" len 5 < 6
		{"ipad-pro-11-4th-gen-wifi", "ipad"},
		{"myiphone", "iphone-13-pro"}, // not a boundary prefix/suffix
		{"hello-world", "worldpeace"},
		{"hello-world", "hello-world"}, // equal is not "similar"
		{"Desktop", "top"},             // too short
		{"MacBookPro", "BookPro"},      // not token boundary (no separator)
	} {
		if SimilarNames(c[0], c[1]) {
			t.Errorf("SimilarNames(%q, %q) = true, want false", c[0], c[1])
		}
	}
}

func TestComputeWeakSimilarEndToEnd(t *testing.T) {
	devs := []Device{
		lan(7, "192.168.1.112", "workstation", "aa:bb:cc:00:00:07", true),
		tailnet(14, "workstation-desktop", "workstation-desktop.example-tailnet.ts.net", "203.0.113.11:2048", true),
	}
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 1 {
		t.Fatalf("matches = %+v", p.Matches)
	}
	m := p.Matches[0]
	if m.LanDeviceID != 7 || m.TailnetDeviceID != 14 || m.Source != SourceAutoSimilar || m.Confidence != ConfidenceWeak {
		t.Errorf("match = %+v", m)
	}
	// Ambiguous similar candidates: two LANs both match; both online, real
	// MACs, same last_seen -> no match.
	devs2 := []Device{
		lan(70, "192.168.1.112", "workstation", "aa:bb:cc:00:00:70", true),
		lan(71, "192.168.1.113", "workstation", "aa:bb:cc:00:00:71", true),
		tailnet(140, "workstation", "workstation-desktop.ts.net", "", true),
	}
	p2 := Compute(devs2, nil, nil)
	if len(p2.Matches) != 0 {
		t.Fatalf("matches = %+v, want none for tied similar candidates", p2.Matches)
	}
}

func TestComputeOneToOneAndTailnetCompetition(t *testing.T) {
	// Two tailnet nodes claim the same LAN IP; the online/most recent wins,
	// the other stays unlinked. Also one tailnet node with two LAN IP matches
	// links only one LAN device.
	devs := []Device{
		{ID: 1, Network: "lan", IP: "192.168.1.102", Hostname: "box", MAC: "aa:bb:cc:00:00:01", Online: true, LastSeen: 100},
		{ID: 2, Network: "lan", IP: "192.168.1.103", Hostname: "box2", MAC: "aa:bb:cc:00:00:02", Online: true, LastSeen: 100},
		{ID: 3, Network: "lan", IP: "192.168.1.104", Hostname: "box3", MAC: "aa:bb:cc:00:00:03", Online: true, LastSeen: 100},
		{ID: 10, Network: "tailnet", IP: "100.64.0.10", Hostname: "t-old", CurAddr: "192.168.1.102:41641", Online: false, LastSeen: 50},
		{ID: 11, Network: "tailnet", IP: "100.64.0.11", Hostname: "t-new", CurAddr: "192.168.1.102:41641", Online: true, LastSeen: 900},
		{ID: 12, Network: "tailnet", IP: "100.64.0.12", Hostname: "t-dup", CurAddr: "192.168.1.103:41641", Online: true, LastSeen: 10},
	}
	// Give tailnet 12 a second (hostname) candidate too: box2 unique.
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 2 {
		t.Fatalf("matches = %+v, want 2", p.Matches)
	}
	if _, ok := findMatch(p, 1, 11); !ok {
		t.Errorf("LAN 1 should link to newer online tailnet 11: %+v", p.Matches)
	}
	if _, ok := findMatch(p, 1, 10); ok {
		t.Errorf("LAN 1 must not link tailnet 10 too: %+v", p.Matches)
	}
	// Only one LAN per tailnet: manually pretend tailnet 12 claims both 2 and 3
	// is impossible by construction; verify one tailnet with two LAN matches
	// picks exactly one.
	devs3 := []Device{
		lan(4, "192.168.1.107", "twin", "00:03:93:00:00:01", true),
		lan(5, "192.168.1.108", "twin", "02:aa:bb:cc:dd:05", false),
		tailnet(20, "twin", "", "", true),
	}
	p3 := Compute(devs3, nil, nil)
	if len(p3.Matches) != 1 || p3.Matches[0].LanDeviceID != 4 {
		t.Fatalf("matches = %+v, want exactly 1 (real OUI MAC wins the tie)", p3.Matches)
	}
}

func TestComputeManualAndBlocked(t *testing.T) {
	devs := []Device{
		lan(1, "192.168.1.49", "mac", "00:03:93:00:00:03", true),
		lan(2, "192.168.1.53", "pc", "aa:bb:cc:00:00:02", true),
		tailnet(10, "mac", "mac.ts.net", "192.168.1.49:41641", true),
		tailnet(11, "pc", "pc.ts.net", "192.168.1.53:41641", true),
	}
	// Manual link 2 <-> 10 pins both endpoints: auto must not touch them, and
	// 1 <-> 10 cannot form. 11 can still auto-link to 1? cur_addr says 13 (LAN 2), taken -> no.
	p := Compute(devs, []ManualLink{{LanDeviceID: 2, TailnetDeviceID: 10}}, nil)
	if len(p.Matches) != 0 {
		t.Fatalf("matches = %+v, want none (manual endpoints pinned)", p.Matches)
	}
	// Blocked pair 1 <-> 10 prevents auto even with strong cur_addr.
	p2 := Compute(devs, nil, []BlockedPair{{LanDeviceID: 1, TailnetDeviceID: 10}})
	if _, ok := findMatch(p2, 1, 10); ok {
		t.Errorf("blocked pair was auto-linked: %+v", p2.Matches)
	}
	if _, ok := findMatch(p2, 2, 11); !ok {
		t.Errorf("unblocked pair should still auto-link: %+v", p2.Matches)
	}
}

func TestComputeIsDeterministic(t *testing.T) {
	devs := []Device{
		lan(5, "192.168.1.115", "dev-tm1604", "00:02:b3:00:00:01", true),
		lan(22, "192.168.1.49", "demacbook-air", "00:03:93:00:00:03", true),
		tailnet(13, "dev-tm1604", "dev-tm1604.ts.net", "", true),
		tailnet(17, "我的MacBook Air", "macbook-air.ts.net", "192.168.1.49:41641", true),
	}
	a := Compute(devs, nil, nil)
	rev := append([]Device(nil), devs...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	b := Compute(rev, nil, nil)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("Compute depends on input order:\n%+v\n%+v", a, b)
	}
}

func TestComputeX99RealSnapshot(t *testing.T) {
	// Real x99 data snapshot (2026-12-27): 7 tailnet peers and the LAN devices
	// that matter. Expected: LAN 22 <-> tailnet 17 via cur_addr, LAN 5 <->
	// tailnet 13 via hostname; everything else unlinked.
	devs := []Device{
		{ID: 7, Network: "lan", IP: "192.168.1.1", Hostname: "Huawei IGD", MAC: "00:e0:fc:00:00:01", Online: true, IsGateway: true},
		lan(22, "192.168.1.49", "demacbook-air", "00:03:93:00:00:03", true),
		lan(8, "192.168.1.17", "", "00:e0:fc:00:00:02", true),
		lan(1, "192.168.1.89", "", "00:fa:00:00:00:02", true),
		lan(4, "192.168.1.18", "win-desktop-01", "00:fa:00:00:00:03", true),
		lan(21, "192.168.1.106", "myipad", "02:aa:bb:cc:dd:41", false),
		lan(3, "192.168.1.108", "myipad", "00:03:93:00:00:01", false),
		lan(6, "192.168.1.110", "ipad-4", "02:aa:bb:cc:dd:52", true),
		lan(9, "192.168.1.114", "demacbook-air", "02:aa:bb:cc:dd:37", false),
		lan(5, "192.168.1.115", "dev-tm1604", "00:02:b3:00:00:01", true),
		lan(2, "192.168.1.116", "11111111-2222-4333-8444-555555555555", "02:aa:bb:cc:dd:61", true),
		lan(10, "192.168.1.117", "myiphone", "00:03:93:00:00:02", true),
		lan(20, "192.168.1.119", "myiphone", "02:aa:bb:cc:dd:62", false),
		lan(11, "192.168.1.120", "", "02:aa:bb:cc:dd:63", true),
		lan(12, "192.168.1.122", "", "00:fa:00:00:00:04", true),
		{ID: 17, Network: "tailnet", IP: "100.64.0.104", Hostname: "我的MacBook Air", TailnetDNSName: "macbook-air.example-tailnet.ts.net", CurAddr: "192.168.1.49:41641", Online: true},
		{ID: 18, Network: "tailnet", IP: "100.64.0.108", Hostname: "ipad-pro-11-4th-gen-wifi", TailnetDNSName: "ipad-pro-11-4th-gen-wifi.example-tailnet.ts.net", Online: false},
		{ID: 19, Network: "tailnet", IP: "100.64.0.109", Hostname: "Desktop", TailnetDNSName: "desktop.example-tailnet.ts.net", Online: true},
		{ID: 13, Network: "tailnet", IP: "100.64.0.107", Hostname: "dev-tm1604", TailnetDNSName: "dev-tm1604.example-tailnet.ts.net", Online: true},
		{ID: 14, Network: "tailnet", IP: "100.64.0.106", Hostname: "workstation", TailnetDNSName: "workstation-desktop.example-tailnet.ts.net", CurAddr: "203.0.113.11:2048", Online: true},
		{ID: 16, Network: "tailnet", IP: "100.64.0.103", Hostname: "cloud-host-1", TailnetDNSName: "cloud-host-1.example-tailnet.ts.net", Online: true},
		{ID: 15, Network: "tailnet", IP: "100.64.0.105", Hostname: "iphone-13-pro", TailnetDNSName: "iphone-13-pro.example-tailnet.ts.net", Online: true},
	}
	p := Compute(devs, nil, nil)
	if len(p.Matches) != 2 {
		t.Fatalf("matches = %+v, want exactly 2", p.Matches)
	}
	m1, ok := findMatch(p, 22, 17)
	if !ok || m1.Source != SourceAutoCurAddr || m1.Confidence != ConfidenceStrong {
		t.Errorf("macbook match = %+v ok=%v", m1, ok)
	}
	m2, ok := findMatch(p, 5, 13)
	if !ok || m2.Source != SourceAutoHostname || m2.Confidence != ConfidenceStrong {
		t.Errorf("dev1 match = %+v ok=%v", m2, ok)
	}
	if len(p.Ambiguous) != 0 {
		t.Errorf("ambiguous = %+v, want none", p.Ambiguous)
	}
}

func TestSelfPairIsForcedAndIsolated(t *testing.T) {
	selfLan := Device{ID: 50, Network: "lan", IP: "192.168.1.59", MAC: "00:fa:00:00:00:01", Hostname: "lantern-host", Online: true, IsSelf: true}
	selfTN := Device{ID: 60, Network: "tailnet", IP: "100.64.0.101", Hostname: "lantern-host", TailnetDNSName: "lantern-host.tail.ts.net", Online: true, IsSelf: true}
	// A normal LAN device that would match the self tailnet node by cur_addr /
	// hostname, and a normal tailnet node that matches the self LAN device.
	lanOther := lan(5, "192.168.1.59", "lantern-host", "aa:bb:cc:00:00:05", true)
	tnOther := tailnet(13, "lantern-host", "lantern-host.tail.ts.net", "192.168.1.59:41641", true)
	devices := []Device{selfLan, selfTN, lanOther, tnOther}

	// Forced pairing even with a manual link / blocked pair pointing at self
	// endpoints and even though lanOther/tnOther have matching evidence.
	manual := []ManualLink{{LanDeviceID: lanOther.ID, TailnetDeviceID: selfTN.ID}}
	blocked := []BlockedPair{{LanDeviceID: selfLan.ID, TailnetDeviceID: selfTN.ID}}
	plan := Compute(devices, manual, blocked)
	got := map[[2]int64]Match{}
	for _, m := range plan.Matches {
		got[[2]int64{m.LanDeviceID, m.TailnetDeviceID}] = m
	}
	m, ok := got[[2]int64{selfLan.ID, selfTN.ID}]
	if !ok {
		t.Fatalf("self pair missing: %+v", plan.Matches)
	}
	if m.Source != SourceSelf || m.Confidence != ConfidenceStrong || m.Reason != "LANtern 本机（同一主机）" {
		t.Errorf("self match = %+v", m)
	}
	// The manual link referencing the self tailnet endpoint is ignored and the
	// self endpoints never appear in any other match; the two normal devices
	// still match each other by cur_addr.
	for _, mm := range plan.Matches {
		if (mm.LanDeviceID == selfLan.ID || mm.TailnetDeviceID == selfTN.ID) &&
			!(mm.LanDeviceID == selfLan.ID && mm.TailnetDeviceID == selfTN.ID) {
			t.Errorf("self endpoint matched elsewhere: %+v", mm)
		}
		if mm.LanDeviceID == lanOther.ID && mm.TailnetDeviceID == selfTN.ID {
			t.Errorf("manual link to self endpoint honored: %+v", mm)
		}
	}
	if len(plan.Matches) != 2 {
		t.Errorf("matches = %+v, want self + lanOther/tnOther", plan.Matches)
	}
	if len(plan.Ambiguous) != 0 {
		t.Errorf("unexpected ambiguous: %+v", plan.Ambiguous)
	}
	// The normal LAN/tailnet pair is not forced together: conflicting hostname
	// with two LAN candidates (selfLan is excluded), plus self IS an
	// association candidate? No: self rows are excluded from matching entirely,
	// so tnOther matches lanOther unambiguously by hostname/cur_addr.
	plan2 := Compute([]Device{selfLan, selfTN, lanOther, tnOther}, nil, nil)
	got2 := map[[2]int64]Match{}
	for _, m := range plan2.Matches {
		got2[[2]int64{m.LanDeviceID, m.TailnetDeviceID}] = m
	}
	if _, ok := got2[[2]int64{selfLan.ID, selfTN.ID}]; !ok {
		t.Fatalf("self pair missing without manual: %+v", plan2.Matches)
	}
	if len(plan2.Matches) != 2 {
		t.Fatalf("matches = %+v, want self + lanOther/tnOther", plan2.Matches)
	}
	// The non-self match is not a self source.
	for _, m := range plan2.Matches {
		if m.LanDeviceID == lanOther.ID && m.TailnetDeviceID == tnOther.ID {
			if m.Source == SourceSelf {
				t.Errorf("non-self pair got source self: %+v", m)
			}
		}
	}
}

func TestSelfOnlyOneSideNoCrash(t *testing.T) {
	// Only a LAN self row (Tailscale unavailable): no self match and the self
	// row is not matched to other tailnet nodes.
	selfLan := Device{ID: 50, Network: "lan", IP: "192.168.1.59", MAC: "00:fa:00:00:00:01", Hostname: "lantern-host", Online: true, IsSelf: true}
	tnOther := tailnet(13, "lantern-host", "lantern-host.tail.ts.net", "192.168.1.59:41641", true)
	plan := Compute([]Device{selfLan, tnOther}, nil, nil)
	if len(plan.Matches) != 0 {
		t.Errorf("self lan matched a normal tailnet node: %+v", plan.Matches)
	}
	// Only a tailnet self row: same.
	selfTN := Device{ID: 60, Network: "tailnet", IP: "100.64.0.101", Hostname: "lantern-host", Online: true, IsSelf: true}
	lanOther := lan(5, "192.168.1.59", "lantern-host", "aa:bb:cc:00:00:05", true)
	plan2 := Compute([]Device{selfTN, lanOther}, nil, nil)
	if len(plan2.Matches) != 0 {
		t.Errorf("self tailnet matched a normal LAN node: %+v", plan2.Matches)
	}
}
