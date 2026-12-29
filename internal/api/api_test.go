package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

func scannerDevice(mac, ip string, online bool) scanner.Device {
	return scanner.Device{MAC: mac, IP: ip, Online: online}
}

func strp(s string) *string { return &s }

func strconvItoa(v int64) string { return strconv.FormatInt(v, 10) }

func newTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv, err := New(Options{AuthDisabled: true, Store: st, Center: notify.NewCenter(st)})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return srv, st
}

func doJSON(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rbody *strings.Reader
	if body != "" {
		rbody = strings.NewReader(body)
	} else {
		rbody = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rbody)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHealthWithoutMonitor(t *testing.T) {
	srv, _ := newTestServer(t)
	rec := doJSON(t, srv.Handler(), "GET", "/api/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "ok" || resp.Service != "lantern" || resp.DB != "ok" {
		t.Errorf("health: %+v", resp)
	}
	// Existing fields intact.
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	for _, k := range []string{"status", "service", "db", "uptime_sec", "subscribers", "time", "capabilities", "degraded"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("health response missing key %q", k)
		}
	}
	caps, _ := raw["capabilities"].(map[string]any)
	for _, k := range []string{"arp", "icmp", "neighbor", "mdns", "ssdp"} {
		if _, ok := caps[k]; !ok {
			t.Errorf("capabilities missing %q", k)
		}
	}
}

func TestSystemEndpoint(t *testing.T) {
	srv, _ := newTestServer(t)
	for _, path := range []string{"/api/system", "/api/status"} {
		rec := doJSON(t, srv.Handler(), "GET", path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		var resp systemResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Service != "lantern" {
			t.Errorf("%s service = %q", path, resp.Service)
		}
	}
}

func TestDevicesCRUDAndPartialPatch(t *testing.T) {
	srv, _ := newTestServer(t)
	rec := doJSON(t, srv.Handler(), "POST", "/api/devices",
		`{"mac":"00:E0:FC:00:00:01","ip":"192.168.1.1","hostname":"HG8145V5","is_gateway":true,"online":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var dev map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &dev)
	id := int64(dev["id"].(float64))
	if dev["mac"] != "00:e0:fc:00:00:01" {
		t.Errorf("mac not normalized: %v", dev["mac"])
	}
	if v, _ := dev["vendor"].(string); !strings.Contains(strings.ToLower(v), "huawei") {
		t.Errorf("vendor not auto-filled from OUI: %q", v)
	}

	// Full patch (how the current frontend sends name+note).
	rec = doJSON(t, srv.Handler(), "PATCH", "/api/devices/"+itoa(id), `{"name":"主路由","note":"客厅"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Partial patch: only name; note must be preserved.
	rec = doJSON(t, srv.Handler(), "PATCH", "/api/devices/"+itoa(id), `{"name":"光猫"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial patch status = %d", rec.Code)
	}
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["name"] != "光猫" || got["note"] != "客厅" {
		t.Errorf("partial patch cleared note: name=%v note=%v", got["name"], got["note"])
	}
	// Partial patch: only note.
	rec = doJSON(t, srv.Handler(), "PATCH", "/api/devices/"+itoa(id), `{"note":"弱电箱"}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["name"] != "光猫" || got["note"] != "弱电箱" {
		t.Errorf("note patch: name=%v note=%v", got["name"], got["note"])
	}
	// Type patch.
	rec = doJSON(t, srv.Handler(), "PATCH", "/api/devices/"+itoa(id), `{"type":"router"}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["type"] != "router" || got["type_source"] != "manual" {
		t.Errorf("type patch: type=%v source=%v", got["type"], got["type_source"])
	}
	// Invalid type.
	if rec := doJSON(t, srv.Handler(), "PATCH", "/api/devices/"+itoa(id), `{"type":"toaster"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid type status = %d, want 400", rec.Code)
	}
	// Unknown device.
	if rec := doJSON(t, srv.Handler(), "PATCH", "/api/devices/99999", `{"name":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("missing device status = %d, want 404", rec.Code)
	}

	// List includes stats fields.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices", "")
	var list struct {
		Devices []map[string]any `json:"devices"`
		Count   int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 1 {
		t.Fatalf("list count = %d", list.Count)
	}
	for _, k := range []string{"online_since", "disconnects", "uptime_seconds", "current_uptime_seconds", "open_ports"} {
		if _, ok := list.Devices[0][k]; !ok {
			t.Errorf("device missing stat field %q", k)
		}
	}
	if list.Devices[0]["type_reason"] != "手动指定" {
		t.Errorf("type_reason after manual pin = %v", list.Devices[0]["type_reason"])
	}

	// GET single device.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(id), "")
	if rec.Code != http.StatusOK {
		t.Errorf("get device status = %d", rec.Code)
	}
	// DELETE.
	if rec := doJSON(t, srv.Handler(), "DELETE", "/api/devices/"+itoa(id), ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete status = %d, want 204", rec.Code)
	}
	if rec := doJSON(t, srv.Handler(), "DELETE", "/api/devices/"+itoa(id), ""); rec.Code != http.StatusNotFound {
		t.Errorf("second delete status = %d, want 404", rec.Code)
	}
}

func TestDeviceEventsPaginationAPI(t *testing.T) {
	srv, st := newTestServer(t)
	ctx := t.Context()
	d, err := st.UpsertDevice(ctx, scannerDevice("aa:bb:cc:00:00:01", "192.168.1.34", true))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		_, _ = st.AddDeviceEventAt(ctx, d.ID, "online", "up", "", int64(1000+i))
	}
	rec := doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(d.ID)+"/events?limit=2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Events     []map[string]any `json:"events"`
		Count      int              `json:"count"`
		Total      int              `json:"total"`
		NextBefore int64            `json:"next_before"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Events) != 2 || resp.Total != 5 || resp.NextBefore == 0 {
		t.Fatalf("page1 = %+v", resp)
	}
	// Next page via before cursor.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(d.ID)+"/events?limit=2&before="+itoa(resp.NextBefore), "")
	var resp2 struct {
		Events []map[string]any `json:"events"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp2)
	if len(resp2.Events) != 2 {
		t.Errorf("page2 len = %d", len(resp2.Events))
	}
	// Offset pagination.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(d.ID)+"/events?limit=2&offset=2", "")
	var resp3 struct {
		Events []map[string]any `json:"events"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp3)
	if len(resp3.Events) != 2 || resp3.Events[0]["id"] != resp2.Events[0]["id"] {
		t.Errorf("offset page differs from cursor page")
	}
	// Unknown device -> 404.
	if rec := doJSON(t, srv.Handler(), "GET", "/api/devices/99999/events", ""); rec.Code != http.StatusNotFound {
		t.Errorf("missing device events status = %d, want 404", rec.Code)
	}
}

func TestDeviceIPHistoryAPI(t *testing.T) {
	srv, st := newTestServer(t)
	ctx := t.Context()
	d, _, err := st.InsertDeviceIfMissing(ctx, scannerDevice("02:aa:bb:cc:dd:37", "192.168.1.49", false))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = st.RecordIP(ctx, d.ID, "192.168.1.49", 100)
	_, _, _ = st.RecordIP(ctx, d.ID, "192.168.1.114", 200)
	rec := doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(d.ID)+"/ips", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp struct {
		IPs   []map[string]any `json:"ips"`
		Count int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Count != 2 || resp.IPs[0]["ip"] != "192.168.1.114" {
		t.Errorf("ips = %+v", resp)
	}
}

func TestExportDevices(t *testing.T) {
	srv, st := newTestServer(t)
	ctx := t.Context()
	d, err := st.UpsertDevice(ctx, scannerDevice("00:e0:fc:00:00:01", "192.168.1.1", true))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PatchDeviceMeta(ctx, d.ID, store.DeviceMetaPatch{Name: strp("主路由"), Note: strp("客厅, \"角落\"")}); err != nil {
		t.Fatal(err)
	}
	_, _, _ = st.RecordIP(ctx, d.ID, "192.168.1.1", 100)

	rec := doJSON(t, srv.Handler(), "GET", "/api/devices/export?format=csv", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("csv status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("csv content-type = %q", ct)
	}
	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("csv rows = %d, want header + 1", len(rows))
	}
	hdr := map[string]int{}
	for i, c := range rows[0] {
		hdr[c] = i
	}
	for _, col := range []string{"mac", "ip", "hostname", "name", "note", "vendor", "type", "online", "is_gateway", "services", "first_seen", "last_seen", "online_since", "disconnects", "uptime_seconds", "current_uptime_seconds", "type_reason", "model", "open_ports"} {
		if _, ok := hdr[col]; !ok {
			t.Errorf("csv missing column %q", col)
		}
	}
	row := rows[1]
	if row[hdr["mac"]] != "00:e0:fc:00:00:01" || row[hdr["name"]] != "主路由" || row[hdr["note"]] != `客厅, "角落"` {
		t.Errorf("csv row = %v", row)
	}

	// JSON export includes ip_history.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/export?format=json", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("json status = %d", rec.Code)
	}
	var exp struct {
		Count   int `json:"count"`
		Devices []struct {
			MAC       string           `json:"mac"`
			IPHistory []map[string]any `json:"ip_history"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	if exp.Count != 1 || len(exp.Devices[0].IPHistory) != 1 {
		t.Errorf("json export = %+v", exp)
	}
	// Invalid format.
	if rec := doJSON(t, srv.Handler(), "GET", "/api/devices/export?format=xml", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid format status = %d, want 400", rec.Code)
	}
}

func TestScanAndWOLWithoutMonitor(t *testing.T) {
	srv, st := newTestServer(t)
	if rec := doJSON(t, srv.Handler(), "POST", "/api/scan", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("scan without monitor status = %d, want 503", rec.Code)
	}
	d, err := st.UpsertDevice(t.Context(), scannerDevice("aa:bb:cc:00:00:55", "192.168.1.105", false))
	if err != nil {
		t.Fatal(err)
	}
	if rec := doJSON(t, srv.Handler(), "POST", "/api/devices/"+itoa(d.ID)+"/wol", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("wol without monitor status = %d, want 503", rec.Code)
	}
	if rec := doJSON(t, srv.Handler(), "POST", "/api/wol", `{"mac":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("wol bad mac status = %d, want 400", rec.Code)
	}
	if rec := doJSON(t, srv.Handler(), "POST", "/api/devices/99999/wol", ""); rec.Code != http.StatusNotFound {
		t.Errorf("wol missing device status = %d, want 404", rec.Code)
	}
}

func TestNotificationsAndSettings(t *testing.T) {
	srv, _ := newTestServer(t)
	// Create a notification via the center.
	center := notify.NewCenter(srv.store)
	if _, err := center.Notify(t.Context(), "new_device", "发现新设备", "x", nil); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, srv.Handler(), "GET", "/api/notifications", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("notifications status = %d", rec.Code)
	}
	var resp struct {
		Notifications []map[string]any `json:"notifications"`
		Unread        int              `json:"unread"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Notifications) != 1 || resp.Unread != 1 {
		t.Errorf("notifications = %+v", resp)
	}
	rec = doJSON(t, srv.Handler(), "PUT", "/api/settings/baseline_done", `{"value":"1"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("put setting status = %d", rec.Code)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/settings", "")
	if !strings.Contains(rec.Body.String(), "baseline_done") {
		t.Errorf("settings response = %s", rec.Body.String())
	}
}

func TestSSEHelloAndBroadcast(t *testing.T) {
	srv, _ := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("sse content-type = %q", ct)
	}
	// hello event is written immediately.
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	got := string(buf[:n])
	if !strings.Contains(got, "event: hello") {
		t.Errorf("first SSE chunk = %q", got)
	}
	// Broadcast a scan event and read it.
	srv.center.Broadcast(notify.Event{Type: notify.EventScan, Payload: map[string]any{"phase": "neighbor"}})
	n, _ = resp.Body.Read(buf)
	got = string(buf[:n])
	if !strings.Contains(got, "event: scan") {
		t.Errorf("scan event chunk = %q", got)
	}
}

func itoa(v int64) string {
	return strconvItoa(v)
}

func TestTailnetDeviceFieldsWOLAndExport(t *testing.T) {
	srv, st := newTestServer(t)
	ctx := t.Context()
	lan, err := st.UpsertDevice(ctx, scannerDevice("aa:bb:cc:00:00:02", "192.168.1.115", true))
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.107",
		Hostname: "dev-tm1604", TailnetDNSName: "dev-tm1604.tail.ts.net", OS: "linux",
		Type: scanner.TypeComputer, Online: true, Services: []string{"tailscale"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordIP(ctx, tn.ID, "100.64.0.107", 100); err != nil {
		t.Fatal(err)
	}

	rec := doJSON(t, srv.Handler(), "GET", "/api/devices", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	var list struct {
		Devices []map[string]any `json:"devices"`
		Count   int              `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 2 {
		t.Fatalf("count = %d, want 2 (lan + tailnet)", list.Count)
	}
	var lanRow, tnRow map[string]any
	for _, d := range list.Devices {
		switch d["network"] {
		case "lan":
			lanRow = d
		case "tailnet":
			tnRow = d
		}
	}
	if lanRow == nil || tnRow == nil {
		t.Fatalf("network field missing: %+v", list.Devices)
	}
	if lanRow["network"] != "lan" || lanRow["mac"] != "aa:bb:cc:00:00:02" {
		t.Errorf("lan row = %+v", lanRow)
	}
	if tnRow["network"] != "tailnet" || tnRow["tailnet_id"] != "nDev1" || tnRow["os"] != "linux" ||
		tnRow["tailnet_dns_name"] != "dev-tm1604.tail.ts.net" || tnRow["ip"] != "100.64.0.107" {
		t.Errorf("tailnet row = %+v", tnRow)
	}
	if _, hasMAC := tnRow["mac"]; !hasMAC || tnRow["mac"] != "" {
		t.Errorf("tailnet mac should be empty string, got %v", tnRow["mac"])
	}
	// Legacy fields stay present.
	for _, k := range []string{"id", "ip", "hostname", "name", "note", "vendor", "type", "online", "is_gateway", "services", "first_seen", "last_seen", "online_since", "disconnects", "uptime_seconds", "current_uptime_seconds"} {
		if _, ok := tnRow[k]; !ok {
			t.Errorf("tailnet row missing legacy key %q", k)
		}
	}

	// network filter.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices?network=tailnet", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 1 || list.Devices[0]["id"].(float64) != float64(tn.ID) {
		t.Errorf("filtered tailnet list = %+v", list)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices?network=lan", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 1 || list.Devices[0]["id"].(float64) != float64(lan.ID) {
		t.Errorf("filtered lan list = %+v", list)
	}

	// WOL for a tailnet device is rejected with a clear 400.
	rec = doJSON(t, srv.Handler(), "POST", "/api/devices/"+itoa(tn.ID)+"/wol", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("tailnet wol status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Tailscale") && !strings.Contains(rec.Body.String(), "tailnet") {
		t.Errorf("tailnet wol error not explicit: %s", rec.Body.String())
	}

	// CSV export carries network/os/tailnet columns for both rows.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/export?format=csv", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("csv export status = %d", rec.Code)
	}
	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	hdr := map[string]int{}
	for i, c := range rows[0] {
		hdr[c] = i
	}
	for _, col := range []string{"network", "tailnet_id", "tailnet_dns_name", "os", "exit_node", "tags"} {
		if _, ok := hdr[col]; !ok {
			t.Errorf("csv missing column %q", col)
		}
	}
	if len(rows) != 3 {
		t.Fatalf("csv rows = %d, want header + 2", len(rows))
	}
	sawTailnet := false
	for _, row := range rows[1:] {
		if row[hdr["network"]] == "tailnet" {
			sawTailnet = true
			if row[hdr["tailnet_id"]] != "nDev1" || row[hdr["os"]] != "linux" || row[hdr["mac"]] != "" {
				t.Errorf("tailnet csv row = %v", row)
			}
		}
	}
	if !sawTailnet {
		t.Error("csv export missing tailnet row")
	}
	// JSON export includes the tailnet fields and ip_history.
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/export?format=json", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("json export status = %d", rec.Code)
	}
	var exp struct {
		Devices []map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	foundTn := false
	for _, d := range exp.Devices {
		if d["network"] == "tailnet" {
			foundTn = true
			if d["os"] != "linux" || d["tailnet_id"] != "nDev1" {
				t.Errorf("json export tailnet = %+v", d)
			}
			if ips, _ := d["ip_history"].([]any); len(ips) != 1 {
				t.Errorf("json export tailnet ip_history = %v", d["ip_history"])
			}
		}
	}
	if !foundTn {
		t.Error("json export missing tailnet device")
	}
}

func TestHealthAndSystemTailscaleCapability(t *testing.T) {
	srv, _ := newTestServer(t)
	rec := doJSON(t, srv.Handler(), "GET", "/api/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	caps := raw["capabilities"].(map[string]any)
	ts, ok := caps["tailscale"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities.tailscale missing: %v", caps)
	}
	for _, k := range []string{"available", "node_count"} {
		if _, ok := ts[k]; !ok {
			t.Errorf("capabilities.tailscale missing %q: %v", k, ts)
		}
	}
	if ts["available"] != false {
		t.Errorf("tailscale should be unavailable without monitor: %v", ts)
	}
	// Without a monitor the /api/system tailscale block is omitted (nil).
	rec = doJSON(t, srv.Handler(), "GET", "/api/system", "")
	var sys map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &sys)
	if _, ok := sys["tailscale"]; ok {
		t.Errorf("system tailscale should be omitted when monitor is nil: %v", sys["tailscale"])
	}
}

// fakeTailnetStatuser is a tailnet provider for system API tests.
type fakeTailnetStatuser struct {
	st *tailnet.Status
}

func (f fakeTailnetStatuser) Status(context.Context) (*tailnet.Status, error) { return f.st, nil }

func TestSystemTailscaleStatusWithMonitor(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "api-ts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	ft := fakeTailnetStatuser{st: &tailnet.Status{
		BackendState: tailnet.BackendStateRunning, MagicDNSSuffix: "tail.ts.net",
		Self: tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", Online: true, IsSelf: true},
		Peers: []tailnet.Node{
			{ID: "n1", HostName: "desktop", DNSName: "desktop.tail.ts.net", OS: "windows", IPv4: "100.64.0.109", Online: true},
			{ID: "n2", HostName: "phone", DNSName: "phone.tail.ts.net", OS: "iOS", IPv4: "100.64.0.105", Online: false},
		},
	}}
	mon, err := monitor.New(monitor.Options{
		Store: st, Center: center, DisableActive: true, SkipFirstScan: true, BaselineHold: time.Millisecond,
		Tailnet: ft, TailnetRefresh: 60 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Trigger one sync by starting and stopping the monitor.
	ctx, cancel := context.WithCancel(context.Background())
	if err := mon.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// Wait briefly for the initial tailnet sync to land.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mon.TailscaleStatus().LastSyncAt > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	mon.Stop()

	srv, err := New(Options{AuthDisabled: true, Store: st, Center: center, Monitor: mon, Logger: nil})
	if err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, srv.Handler(), "GET", "/api/system", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("system status = %d", rec.Code)
	}
	var resp systemResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Tailscale == nil || !resp.Tailscale.Available {
		t.Fatalf("system tailscale = %+v", resp.Tailscale)
	}
	if resp.Tailscale.SelfIP != "100.64.0.101" || resp.Tailscale.PeerCount != 2 || resp.Tailscale.OnlineCount != 1 {
		t.Errorf("system tailscale = %+v", resp.Tailscale)
	}
	// Device rows: 2 peers + the self tailnet row (online). This monitor has
	// no LAN interface configured, so no LAN self row is created.
	if resp.DeviceCount != 3 || resp.OnlineCount != 2 {
		t.Errorf("device counts = %d/%d, want 3/2", resp.DeviceCount, resp.OnlineCount)
	}
	if !resp.Capabilities.Tailscale.Available || resp.Capabilities.Tailscale.NodeCount != 2 ||
		resp.Capabilities.Tailscale.Tailnet != "tail.ts.net" {
		t.Errorf("capabilities.tailscale = %+v", resp.Capabilities.Tailscale)
	}
	// Tailscale being available must not affect degraded.
	if resp.Degraded != resp.Capabilities.Degraded {
		t.Errorf("degraded mismatch: %v vs %v", resp.Degraded, resp.Capabilities.Degraded)
	}

	// /api/devices includes the synced tailnet devices plus the Tailscale Self
	// row (is_self: true).
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices?network=tailnet", "")
	var list struct {
		Count   int              `json:"count"`
		Devices []map[string]any `json:"devices"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 3 {
		t.Fatalf("tailnet devices = %d, want 3 (2 peers + self)", list.Count)
	}
	selfRows := 0
	for _, d := range list.Devices {
		if d["network"] != "tailnet" || d["os"] == "" {
			t.Errorf("tailnet device = %+v", d)
		}
		if d["is_self"] == true {
			selfRows++
		}
	}
	if selfRows != 1 {
		t.Errorf("tailnet self rows = %d, want 1", selfRows)
	}
}
