package api

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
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
	srv, err := New(Options{Store: st, Center: notify.NewCenter(st)})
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
	for _, k := range []string{"online_since", "disconnects", "uptime_seconds", "current_uptime_seconds"} {
		if _, ok := list.Devices[0][k]; !ok {
			t.Errorf("device missing stat field %q", k)
		}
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
	for _, col := range []string{"mac", "ip", "hostname", "name", "note", "vendor", "type", "online", "is_gateway", "services", "first_seen", "last_seen", "online_since", "disconnects", "uptime_seconds", "current_uptime_seconds"} {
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
