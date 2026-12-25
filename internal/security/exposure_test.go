package security

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
)

// fakeUPnP is a scripted UPnPProvider.
type fakeUPnP struct {
	mappings  []MappingView
	available bool
	reason    string
	publicIP  string
}

func (f *fakeUPnP) ExposureMappings(ctx context.Context) ([]MappingView, bool, string) {
	return f.mappings, f.available, f.reason
}
func (f *fakeUPnP) PublicIP(ctx context.Context) string { return f.publicIP }

// writeProcFiles writes synthetic /proc/net/{tcp,tcp6,udp,udp6} files using
// addresses already encoded in the parsed (Bind, Port) form via helper rows.
func writeProcDir(t *testing.T, tcp, tcp6, udp, udp6 string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"tcp": tcp, "tcp6": tcp6, "udp": udp, "udp6": udp6} {
		if body == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const procHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

// tcpRow builds a /proc/net/tcp row for an IPv4 bind in host byte order hex.
func tcpRow(bindHex string, port int, state string) string {
	return "   0: " + bindHex + ":" + hexPort(port) + " 00000000:0000 " + state + " 00000000:00000000 00:00000000 00000000     0        0 1\n"
}

func hexPort(p int) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[(p>>12)&0xf], digits[(p>>8)&0xf], digits[(p>>4)&0xf], digits[p&0xf]})
}

func TestParseProcNetIPv4AndIPv6(t *testing.T) {
	// 0100007F = 127.0.0.1 (filtered), 00000000 = 0.0.0.0, 3B01A8C0 = 192.168.1.59.
	content := procHeader +
		tcpRow("00000000", 22, "0A") + // 0.0.0.0:22 LISTEN
		tcpRow("0100007F", 631, "0A") + // loopback: filtered
		tcpRow("3B01A8C0", 8123, "0A") + // 192.168.1.59:8123
		tcpRow("00000000", 8080, "01") + // ESTABLISHED: filtered
		"   4: 00000000:1F90 00000000:0000 0A 0 0 0 0 0 0 0\n" // malformed short row still parsed
	got := ParseProcNet(content, "tcp", "0A")
	want := []ProcSocket{
		{Proto: "tcp", Bind: "0.0.0.0", Port: 22},
		{Proto: "tcp", Bind: "192.168.1.59", Port: 8123},
		{Proto: "tcp", Bind: "0.0.0.0", Port: 8080}, // 0x1F90 = 8080
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseProcNet tcp = %+v, want %+v", got, want)
	}

	// IPv6: /proc prints each 32-bit word in host byte order (byte-swapped
	// per 4-byte group). :: is all zeros; ::ffff:192.168.1.59 maps to IPv4.
	v6 := procHeader +
		tcpRow("00000000000000000000000000000000", 443, "0A") +
		tcpRow("0000000000000000FFFF00003B01A8C0", 9000, "0A") +
		tcpRow("00000000000000000000000001000000", 631, "0A") // ::1 loopback filtered
	got6 := ParseProcNet(v6, "tcp", "0A")
	want6 := []ProcSocket{
		{Proto: "tcp", Bind: "::", Port: 443},
		{Proto: "tcp", Bind: "192.168.1.59", Port: 9000},
	}
	if !reflect.DeepEqual(got6, want6) {
		t.Errorf("ParseProcNet tcp6 = %+v, want %+v", got6, want6)
	}
}

func TestReadProcListenersAndLocalListeners(t *testing.T) {
	dir := writeProcDir(t,
		procHeader+tcpRow("00000000", 22, "0A")+tcpRow("3B01A8C0", 8123, "0A"),
		procHeader+tcpRow("00000000000000000000000000000000", 18080, "0A")+tcpRow("00000000000000000000000000000000", 8080, "0A"),
		procHeader+tcpRow("00000000", 53, "07"),
		"",
	)
	// Add a filler so total count is deterministic; dedup UDP/TCP by proto.
	got := ReadProcListeners(dir, os.ReadFile)
	if len(got) != 5 {
		t.Fatalf("listeners = %+v", got)
	}
	ll, sens := localListeners(got)
	// Only wildcard binds are listed (specific 192.168.1.59:8123 is not).
	for _, l := range ll {
		if l.Bind == "192.168.1.59" {
			t.Errorf("non-wildcard listener listed: %+v", l)
		}
	}
	// Sensitive ports: 22 (tcp), 8080 (http-alt), 18080 (lantern). 53 (udp
	// DNS) is wildcard-listed but not on the sensitive local list.
	wantSens := []int{22, 8080, 18080}
	if !reflect.DeepEqual(sens, wantSens) {
		t.Errorf("sensitive ports = %v, want %v", sens, wantSens)
	}
	foundSSH := false
	for _, l := range ll {
		if l.Port == 22 && l.Sensitive && l.Service == "ssh" && strings.Contains(l.Note, "光猫") {
			foundSSH = true
		}
	}
	if !foundSSH {
		t.Errorf("ssh listener missing: %+v", ll)
	}
}

func TestExposureSelfCheckWithUPnP(t *testing.T) {
	// Local listeners: 0.0.0.0:41641/udp (tailscale), 0.0.0.0:22/tcp, 0.0.0.0:8123/tcp.
	dir := writeProcDir(t,
		procHeader+tcpRow("00000000", 22, "0A")+tcpRow("00000000", 8123, "0A"),
		"",
		procHeader+tcpRow("00000000", 41641, "07"),
		"",
	)
	up := &fakeUPnP{
		available: true,
		publicIP:  "203.0.113.10",
		mappings: []MappingView{
			{Protocol: "UDP", ExternalPort: 30399, InternalPort: 41641, InternalIP: "192.168.1.59", Description: "tailscale-portmap"},
			{Protocol: "TCP", ExternalPort: 8123, InternalPort: 8123, InternalIP: "192.168.1.59", Description: "lantern: hass", Owned: true},
			{Protocol: "TCP", ExternalPort: 9999, InternalPort: 7000, InternalIP: "192.168.1.59", Description: "stale"},
			{Protocol: "TCP", ExternalPort: 3389, InternalPort: 3389, InternalIP: "192.168.1.18", Description: "rdp"},
		},
	}
	e := newSecEnv(t, func(o *Options) {
		o.ProcNetDir = dir
		o.UPnP = up
	})
	ch, cancel := e.center.Subscribe()
	defer cancel()

	snap, err := e.svc.CheckExposure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Available || !snap.UPnPAvailable || snap.Reason != "" || snap.PublicIP != "203.0.113.10" {
		t.Errorf("header = %+v", snap)
	}
	if snap.CheckedAt != e.clock.Now().Unix() {
		t.Errorf("checked_at = %d", snap.CheckedAt)
	}
	if len(snap.Mappings) != 4 {
		t.Fatalf("mappings = %d", len(snap.Mappings))
	}
	m := snap.Mappings
	// 1. tailscale UDP mapping: listening (wildcard udp/41641), tool-owned, low.
	if !m[0].Listening || !m[0].ToolOwned || m[0].Risk != RiskLow || m[0].Owned || len(m[0].Notes) == 0 {
		t.Errorf("tailscale mapping = %+v", m[0])
	}
	if !strings.Contains(strings.Join(m[0].Notes, "|"), "Tailscale/ZeroTier") {
		t.Errorf("missing tool note: %v", m[0].Notes)
	}
	// 2. owned hass mapping on non-sensitive port: known listener → low.
	if !m[1].Listening || !m[1].Owned || m[1].Risk != RiskLow {
		t.Errorf("hass mapping = %+v", m[1])
	}
	// 3. stale mapping (local target, no listener) → medium + recommendation.
	if m[2].Listening || m[2].Risk != RiskMedium || m[2].Recommendation == "" {
		t.Errorf("stale mapping = %+v", m[2])
	}
	// 4. external target 3389 (sensitive) on non-local IP → high; the local
	// host cannot confirm the listener.
	if !strings.Contains(strings.Join(m[3].Notes, "|"), "不是本机") {
		t.Errorf("external target note missing: %+v", m[3])
	}
	if m[3].Risk != RiskHigh || !strings.Contains(m[3].Recommendation, "风险高") {
		t.Errorf("rdp mapping = %+v", m[3])
	}
	// VM counts.
	if snap.VM.UPnPEntries != 4 || snap.VM.ExposedEntries != 4 || snap.VM.HighRisk != 1 || snap.VM.MediumRisk != 1 || snap.VM.ToolOwned != 1 {
		t.Errorf("vm = %+v", snap.VM)
	}
	// Local listeners include the wildcard sockets and the sensitive port list.
	if len(snap.LocalListeners) != 3 {
		t.Errorf("local listeners = %+v", snap.LocalListeners)
	}
	if !reflect.DeepEqual(snap.Summary.SensitiveLocalPorts, []int{22}) {
		t.Errorf("sensitive local = %v", snap.Summary.SensitiveLocalPorts)
	}
	// Score: high 40 + medium 15 + low 2 + low 2 = 59 → medium (>=25, <60).
	if snap.Summary.Score != 59 || snap.Summary.Risk != RiskMedium {
		t.Errorf("summary = %+v", snap.Summary)
	}
	if len(snap.Summary.Recommendations) == 0 || len(snap.Notes) == 0 {
		t.Errorf("recs/notes missing: %+v %+v", snap.Summary.Recommendations, snap.Notes)
	}
	joined := strings.Join(snap.Notes, "|")
	if !strings.Contains(joined, "本地视角") {
		t.Errorf("notes should state local perspective: %v", snap.Notes)
	}
	// Persisted and returned by Exposure without re-running.
	persisted, err := e.svc.Exposure(context.Background())
	if err != nil || persisted.CheckedAt != snap.CheckedAt || len(persisted.Mappings) != 4 {
		t.Errorf("Exposure() = %+v err=%v", persisted, err)
	}
	// Status embeds the exposure summary and takes the higher risk.
	st, err := e.svc.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Exposure.Risk != RiskMedium || st.Exposure.Score != 59 || st.Exposure.CheckedAt != snap.CheckedAt {
		t.Errorf("status exposure = %+v", st.Exposure)
	}
	if st.Risk != RiskMedium {
		t.Errorf("status risk = %s, want medium from exposure", st.Risk)
	}
	if len(ch) != 0 {
		t.Errorf("first check should not broadcast risk change: %+v", <-ch)
	}

	// Risk change: remove the high mapping and the stale one → low; SSE
	// exposure_risk_changed is broadcast.
	up.mappings = up.mappings[:2]
	if _, err := e.svc.CheckExposure(context.Background()); err != nil {
		t.Fatal(err)
	}
	saw := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type == notify.EventSecurity {
			if p, ok := ev.Payload.(map[string]any); ok && p["kind"] == KindExposureRiskChange && p["prev_risk"] == RiskMedium && p["risk"] == RiskLow {
				saw = true
			}
		}
	}
	if !saw {
		t.Error("expected exposure_risk_changed SSE broadcast on risk change")
	}
}

func TestExposureRiskScoring(t *testing.T) {
	mk := func(risk string) ExposureMapping { return ExposureMapping{Risk: risk} }
	cases := []struct {
		mappings []ExposureMapping
		score    int
		risk     string
	}{
		{nil, 0, RiskNone},
		{[]ExposureMapping{mk(RiskLow)}, 2, RiskLow},
		{[]ExposureMapping{mk(RiskMedium), mk(RiskLow)}, 17, RiskLow},
		{[]ExposureMapping{mk(RiskMedium), mk(RiskMedium)}, 30, RiskMedium},
		{[]ExposureMapping{mk(RiskHigh)}, 40, RiskMedium},
		{[]ExposureMapping{mk(RiskHigh), mk(RiskMedium)}, 55, RiskMedium},
		{[]ExposureMapping{mk(RiskHigh), mk(RiskHigh)}, 80, RiskHigh},
		{[]ExposureMapping{mk(RiskHigh), mk(RiskHigh), mk(RiskHigh), mk(RiskHigh)}, 100, RiskHigh},
	}
	for _, tc := range cases {
		score, risk := scoreExposure(tc.mappings)
		if score != tc.score || risk != tc.risk {
			t.Errorf("scoreExposure(%d mappings) = %d/%s, want %d/%s", len(tc.mappings), score, risk, tc.score, tc.risk)
		}
	}
}

func TestExposureDegradesWithoutUPnPOrWithNil(t *testing.T) {
	dir := writeProcDir(t, procHeader+tcpRow("00000000", 22, "0A"), "", "", "")
	e := newSecEnv(t, func(o *Options) {
		o.ProcNetDir = dir
		o.UPnP = nil
	})
	snap, err := e.svc.CheckExposure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Available || snap.UPnPAvailable || snap.Reason == "" {
		t.Errorf("nil UPnP snapshot header = %+v", snap)
	}
	if snap.Summary.Risk != RiskNone || snap.Summary.Score != 0 || len(snap.Mappings) != 0 {
		t.Errorf("no mappings should score 0/none: %+v", snap.Summary)
	}
	if len(snap.LocalListeners) != 1 || !snap.LocalListeners[0].Sensitive {
		t.Errorf("local listeners = %+v", snap.LocalListeners)
	}
	if !reflect.DeepEqual(snap.Summary.SensitiveLocalPorts, []int{22}) {
		t.Errorf("sensitive = %v", snap.Summary.SensitiveLocalPorts)
	}

	// UPnP configured but router unavailable: degrade with reason, ledger
	// mappings (owned) still evaluated.
	up := &fakeUPnP{available: false, reason: "路由器 UPnP 不可用", mappings: []MappingView{
		{Protocol: "TCP", ExternalPort: 443, InternalPort: 443, InternalIP: "192.168.1.59", Description: "lantern: web", Owned: true},
	}}
	e2 := newSecEnv(t, func(o *Options) {
		o.ProcNetDir = dir
		o.UPnP = up
	})
	snap, err = e2.svc.CheckExposure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.UPnPAvailable || snap.Reason != "路由器 UPnP 不可用" || len(snap.Mappings) != 1 {
		t.Errorf("unavailable UPnP snapshot = %+v", snap)
	}
	if snap.Mappings[0].Risk != RiskHigh {
		t.Errorf("443 mapping should be high: %+v", snap.Mappings[0])
	}
	if snap.Summary.Risk != RiskMedium || snap.Summary.Score != 40 {
		t.Errorf("summary = %+v", snap.Summary)
	}
}

func TestExposureProbeOptional(t *testing.T) {
	var gotHit bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHit = true
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><head><title>Router Login</title></head></html>"))
	}))
	defer ts.Close()
	dir := writeProcDir(t, procHeader, "", "", "")
	// Without the probe URL no request is made.
	e := newSecEnv(t, func(o *Options) { o.ProcNetDir = dir })
	snap, _ := e.svc.CheckExposure(context.Background())
	if snap.Probe != nil || gotHit {
		t.Errorf("probe ran without config")
	}
	// With the probe URL the GET runs and the title is reported.
	e2 := newSecEnv(t, func(o *Options) {
		o.ProcNetDir = dir
		o.ExposureProbeURL = ts.URL + "/"
	})
	snap, _ = e2.svc.CheckExposure(context.Background())
	if snap.Probe == nil || snap.Probe.Status != 200 || snap.Probe.Title != "Router Login" {
		t.Errorf("probe = %+v", snap.Probe)
	}
	// Probe failure degrades to an error string, never fails the check.
	e3 := newSecEnv(t, func(o *Options) {
		o.ProcNetDir = dir
		o.ExposureProbeURL = "http://127.0.0.1:1/"
	})
	snap, err := e3.svc.CheckExposure(context.Background())
	if err != nil || snap.Probe == nil || snap.Probe.Error == "" {
		t.Errorf("failing probe = %+v err=%v", snap.Probe, err)
	}
}

func TestExposureSnapshotJSONShape(t *testing.T) {
	dir := writeProcDir(t, procHeader+tcpRow("00000000", 22, "0A"), "", "", "")
	e := newSecEnv(t, func(o *Options) { o.ProcNetDir = dir })
	snap, _ := e.svc.CheckExposure(context.Background())
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"available", "reason", "checked_at", "public_ip", "upnp_available", "vm", "mappings", "local_listeners", "summary", "notes"} {
		if _, ok := m[k]; !ok {
			t.Errorf("snapshot JSON missing %q", k)
		}
	}
	// Empty collections must serialize as [] not null.
	if string(m["mappings"]) != "[]" || string(m["local_listeners"]) == "null" || string(m["notes"]) == "null" {
		t.Errorf("collections = mappings:%s listeners:%s", m["mappings"], m["local_listeners"])
	}
	var sum map[string]json.RawMessage
	_ = json.Unmarshal(m["summary"], &sum)
	if string(sum["sensitive_local_ports"]) != "[22]" {
		t.Errorf("sensitive_local_ports = %s", sum["sensitive_local_ports"])
	}
}

func TestIsToolOwned(t *testing.T) {
	for desc, want := range map[string]bool{
		"tailscale-portmap": true, "ZeroTier": true, "random": false, "lantern: web": false, "": false,
	} {
		if got := isToolOwned(desc); got != want {
			t.Errorf("isToolOwned(%q) = %v, want %v", desc, got, want)
		}
	}
}

func TestExposureCheckContextCancelled(t *testing.T) {
	dir := writeProcDir(t, procHeader, "", "", "")
	e := newSecEnv(t, func(o *Options) { o.ProcNetDir = dir })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.svc.CheckExposure(ctx); err == nil {
		t.Error("cancelled context should return error")
	}
	_ = time.Now
}
