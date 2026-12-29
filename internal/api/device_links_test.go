package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

func newLinkTestServer(t *testing.T) (*Server, *store.Store, *notify.Center) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api-links-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	mon, err := monitor.New(monitor.Options{
		Store:         st,
		Center:        center,
		Iface:         scanner.InterfaceInfo{Name: "test0", IP: "192.168.1.59", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"},
		DisableActive: true,
		SkipFirstScan: true,
	})
	if err != nil {
		t.Fatalf("new monitor: %v", err)
	}
	srv, err := New(Options{AuthDisabled: true, Store: st, Center: center, Monitor: mon})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return srv, st, center
}

func seedLinkPair(t *testing.T, st *store.Store) (gw, lan scanner.Device, other scanner.Device, tn scanner.Device) {
	t.Helper()
	ctx := context.Background()
	var err error
	gw, err = st.UpsertDevice(ctx, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "router", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	lan, err = st.UpsertDevice(ctx, scanner.Device{MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604", Type: scanner.TypeComputer, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err = st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.102", Hostname: "box2", Type: scanner.TypeComputer, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err = st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.107",
		Hostname: "dev-tm1604", TailnetDNSName: "dev-tm1604.tail.ts.net", OS: "linux",
		Type: scanner.TypeComputer, Online: true, CurAddr: "192.168.1.115:41641",
	})
	if err != nil {
		t.Fatal(err)
	}
	return gw, lan, other, tn
}

func TestDeviceLinkAutoRunsAndDeviceJSONCarriesCurAddrAndLink(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	gw, lan, _, tn := seedLinkPair(t, st)

	if rec := doJSON(t, h, "POST", "/api/device-links", `{"action":"auto","tailnet_device_id":`+itoa(tn.ID)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("auto status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Device JSON: tailnet has cur_addr + link; LAN has link with tailnet summary.
	rec := doJSON(t, h, "GET", "/api/devices/"+itoa(tn.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get tailnet = %d", rec.Code)
	}
	var tnRow map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tnRow)
	if tnRow["cur_addr"] != "192.168.1.115:41641" {
		t.Errorf("cur_addr = %v", tnRow["cur_addr"])
	}
	link, ok := tnRow["link"].(map[string]any)
	if !ok {
		t.Fatalf("tailnet link missing: %v", tnRow)
	}
	if link["source"] != scanner.LinkSourceAutoCurAddr || link["confidence"] != scanner.LinkConfidenceStrong ||
		link["linked_device_id"].(float64) != float64(lan.ID) || link["reason"] != "Tailscale 直连地址 192.168.1.115 与局域网 IP 一致" {
		t.Errorf("tailnet link = %v", link)
	}
	ld := link["linked_device"].(map[string]any)
	if ld["id"].(float64) != float64(lan.ID) || ld["network"] != "lan" || ld["mac"] != "00:02:b3:00:00:01" ||
		ld["hostname"] != "dev-tm1604" || ld["ip"] != "192.168.1.115" || ld["online"] != true || ld["type"] != "computer" {
		t.Errorf("linked_device summary = %v", ld)
	}
	// Linked list includes both rows; LAN row has link and no cur_addr;
	// gateway row has neither.
	rec = doJSON(t, h, "GET", "/api/devices", "")
	var list struct {
		Devices []map[string]any `json:"devices"`
		Count   int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	byID := map[float64]map[string]any{}
	for _, d := range list.Devices {
		byID[d["id"].(float64)] = d
	}
	lanRow := byID[float64(lan.ID)]
	if _, hasCur := lanRow["cur_addr"]; hasCur {
		t.Errorf("LAN device must not carry cur_addr: %v", lanRow["cur_addr"])
	}
	ll, ok := lanRow["link"].(map[string]any)
	if !ok || ll["linked_device_id"].(float64) != float64(tn.ID) {
		t.Fatalf("LAN link = %v", lanRow["link"])
	}
	lld := ll["linked_device"].(map[string]any)
	if lld["network"] != "tailnet" || lld["os"] != "linux" || lld["ip"] != "100.64.0.107" {
		t.Errorf("LAN linked_device summary = %v", lld)
	}
	if _, hasLink := byID[float64(gw.ID)]["link"]; hasLink {
		t.Errorf("gateway must not be linked: %v", byID[float64(gw.ID)])
	}
	// GET /api/device-links lists the row.
	rec = doJSON(t, h, "GET", "/api/device-links", "")
	var links struct {
		Links []map[string]any `json:"links"`
		Count int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &links)
	if links.Count != 1 || len(links.Links) != 1 {
		t.Fatalf("links = %s", rec.Body.String())
	}
	l := links.Links[0]
	for _, k := range []string{"id", "lan_device_id", "tailnet_device_id", "source", "confidence", "reason", "manual_blocked", "created_at", "updated_at"} {
		if _, ok := l[k]; !ok {
			t.Errorf("device-link row missing %q: %v", k, l)
		}
	}
	if l["manual_blocked"] != false || l["lan_device_id"].(float64) != float64(lan.ID) {
		t.Errorf("link row = %v", l)
	}
}

func TestDeviceLinkManualLinkUnlinkAutoAndSSE(t *testing.T) {
	srv, st, center := newLinkTestServer(t)
	h := srv.Handler()
	gw, lan, other, tn := seedLinkPair(t, st)
	ch, cancel := center.Subscribe()
	defer cancel()
	drain := func() []notify.Event {
		var out []notify.Event
		for len(ch) > 0 {
			out = append(out, <-ch)
		}
		return out
	}

	// --- link (manual override replaces the auto link) ---
	rec := doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(other.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"link"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("manual link = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Link store.DeviceLink `json:"link"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Link.Source != scanner.LinkSourceManual || resp.Link.Confidence != scanner.LinkConfidenceStrong ||
		resp.Link.LanDeviceID != other.ID || resp.Link.TailnetDeviceID != tn.ID || resp.Link.Reason != "用户手动关联" {
		t.Errorf("manual link response = %+v", resp.Link)
	}
	events := drain()
	sawLinkSSE := false
	for _, ev := range events {
		if ev.Type == notify.EventDevice {
			if pm, ok := ev.Payload.(map[string]any); ok && pm["reason"] == "link_change" {
				if d, ok := pm["device"].(scanner.Device); ok && d.Link != nil && d.Link.Source == scanner.LinkSourceManual {
					sawLinkSSE = true
				}
			}
		}
	}
	if !sawLinkSSE {
		t.Errorf("manual link did not broadcast device SSE with link: %+v", events)
	}

	// Recompute must keep the manual link even though auto_cur_addr points at lan.
	if err := srv.monitor.RecomputeLinks(context.Background()); err != nil {
		t.Fatal(err)
	}
	gotRow := doJSON(t, h, "GET", "/api/devices/"+itoa(tn.ID), "")
	_ = json.Unmarshal(gotRow.Body.Bytes(), &resp)
	_ = resp
	var tnRow map[string]any
	_ = json.Unmarshal(gotRow.Body.Bytes(), &tnRow)
	link := tnRow["link"].(map[string]any)
	if link["source"] != scanner.LinkSourceManual || link["linked_device_id"].(float64) != float64(other.ID) {
		t.Fatalf("manual link not preserved by recompute: %v", link)
	}

	// --- unlink (manual block on an active pair) ---
	rec = doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(other.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"unlink"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unlink = %d %s", rec.Code, rec.Body.String())
	}
	var unlinkResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &unlinkResp)
	if unlinkResp["ok"] != true || unlinkResp["manual_blocked"] != true || unlinkResp["link"] != nil {
		t.Errorf("unlink response = %v", unlinkResp)
	}
	block := unlinkResp["block"].(map[string]any)
	if block["manual_blocked"] != true || block["lan_device_id"].(float64) != float64(other.ID) {
		t.Errorf("unlink block = %v", block)
	}
	drain()
	// Both devices now carry link_blocked and no link.
	for _, id := range []int64{other.ID, tn.ID} {
		rec = doJSON(t, h, "GET", "/api/devices/"+itoa(id), "")
		var d map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		if d["link"] != nil || d["link_blocked"] != true {
			t.Errorf("device %d after unlink: link=%v link_blocked=%v", id, d["link"], d["link_blocked"])
		}
	}
	// unlink for a pair that was never linked records a block directly.
	rec = doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(lan.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"unlink"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unlink unlinked pair = %d %s", rec.Code, rec.Body.String())
	}
	drain()
	// auto on the exact pair {other, tn} clears only that block and recomputes:
	// the lan <-> tn pair is still manually blocked, so tn stays unlinked.
	rec = doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(other.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"auto"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair auto = %d %s", rec.Code, rec.Body.String())
	}
	var autoResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &autoResp)
	if autoResp["ok"] != true || autoResp["link"] != nil {
		t.Errorf("pair auto response = %v (lan <-> tn is still blocked)", autoResp)
	}
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(tn.ID), "")
	var tnRow2 map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tnRow2)
	if tnRow2["link"] != nil {
		t.Errorf("blocked pair was auto-linked again: %v", tnRow2["link"])
	}
	drain()

	// --- auto on the exact pair clears the block and recomputes to auto_cur_addr ---
	rec = doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(lan.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"auto"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair auto = %d %s", rec.Code, rec.Body.String())
	}
	var pairAuto map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &pairAuto)
	pl, ok := pairAuto["link"].(map[string]any)
	if !ok || pl["source"] != scanner.LinkSourceAutoCurAddr || pl["lan_device_id"].(float64) != float64(lan.ID) {
		t.Fatalf("pair auto link = %v", pairAuto)
	}
	drain()

	// --- auto on a device clears ALL manual overrides for it then recomputes ---
	if _, _, err := st.SetManualLink(context.Background(), other.ID, tn.ID, "用户手动关联", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SetManualBlock(context.Background(), lan.ID, tn.ID, "", 1); err != nil {
		t.Fatal(err)
	}
	drain()
	rec = doJSON(t, h, "POST", "/api/device-links", `{"action":"auto","tailnet_device_id":`+itoa(tn.ID)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("device auto = %d %s", rec.Code, rec.Body.String())
	}
	var devAuto map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &devAuto)
	dl, ok := devAuto["link"].(map[string]any)
	if !ok || dl["source"] != scanner.LinkSourceAutoCurAddr {
		t.Fatalf("device auto link = %v", devAuto)
	}

	// GET /api/device-links shows no block rows and one active link.
	rec = doJSON(t, h, "GET", "/api/device-links", "")
	var links struct {
		Links []store.DeviceLink `json:"links"`
		Count int                `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &links)
	if links.Count != 1 || links.Links[0].ManualBlocked || links.Links[0].Source != scanner.LinkSourceAutoCurAddr {
		t.Errorf("final links = %+v", links.Links)
	}
	// gateway id must still be untouched.
	if _, err := st.GetActiveLinkForDevice(context.Background(), gw.ID); err == nil {
		t.Errorf("gateway got linked")
	}
}

func TestDeviceLinkValidationErrors(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	gw, lan, _, tn := seedLinkPair(t, st)
	// A second tailnet device, and a second LAN device.
	tn2, _, err := st.InsertDeviceIfMissing(context.Background(), scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nOther", IP: "100.64.0.9", Hostname: "other-ts", Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lan2, _ := st.UpsertDevice(context.Background(), scanner.Device{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.103", Hostname: "lan2", Online: true})

	cases := []struct {
		name, body string
		code       int
		wantErr    string
	}{
		{"invalid json", `{`, 400, "invalid JSON body"},
		{"missing action", `{"lan_device_id":1,"tailnet_device_id":2}`, 400, "action 必须是 link、unlink 或 auto"},
		{"bad action", `{"lan_device_id":1,"tailnet_device_id":2,"action":"merge"}`, 400, "action 必须是 link、unlink 或 auto"},
		{"missing lan id", `{"tailnet_device_id":` + itoa(tn.ID) + `,"action":"link"}`, 400, "lan_device_id 和 tailnet_device_id 均为必填正整数"},
		{"missing tn id", `{"lan_device_id":` + itoa(lan.ID) + `,"action":"unlink"}`, 400, "lan_device_id 和 tailnet_device_id 均为必填正整数"},
		{"zero id", `{"lan_device_id":0,"tailnet_device_id":` + itoa(tn.ID) + `,"action":"link"}`, 400, "lan_device_id 和 tailnet_device_id 均为必填正整数"},
		{"negative id", `{"lan_device_id":-1,"tailnet_device_id":` + itoa(tn.ID) + `,"action":"link"}`, 400, "lan_device_id 和 tailnet_device_id 均为必填正整数"},
		{"same id", `{"lan_device_id":` + itoa(lan.ID) + `,"tailnet_device_id":` + itoa(lan.ID) + `,"action":"link"}`, 400, "不能相同"},
		{"lan missing", `{"lan_device_id":99999,"tailnet_device_id":` + itoa(tn.ID) + `,"action":"link"}`, 404, "LAN 设备不存在"},
		{"tn missing", `{"lan_device_id":` + itoa(lan.ID) + `,"tailnet_device_id":99999,"action":"link"}`, 404, "Tailscale 设备不存在"},
		{"lan is tailnet", `{"lan_device_id":` + itoa(tn.ID) + `,"tailnet_device_id":` + itoa(tn2.ID) + `,"action":"link"}`, 400, "lan_device_id 必须是局域网设备"},
		{"tn is lan", `{"lan_device_id":` + itoa(lan.ID) + `,"tailnet_device_id":` + itoa(lan2.ID) + `,"action":"link"}`, 400, "tailnet_device_id 必须是 Tailscale 设备"},
		{"gateway", `{"lan_device_id":` + itoa(gw.ID) + `,"tailnet_device_id":` + itoa(tn.ID) + `,"action":"link"}`, 400, "网关设备不允许关联 Tailscale 设备"},
		{"gateway unlink", `{"lan_device_id":` + itoa(gw.ID) + `,"tailnet_device_id":` + itoa(tn.ID) + `,"action":"unlink"}`, 400, "网关设备不允许关联 Tailscale 设备"},
		{"auto no ids", `{"action":"auto"}`, 400, "auto 需要 lan_device_id 或 tailnet_device_id（至少一个）"},
		{"auto negative", `{"action":"auto","lan_device_id":-3}`, 400, "设备 id 必须是正整数"},
		{"auto missing lan", `{"action":"auto","lan_device_id":99999}`, 404, "LAN 设备不存在"},
		{"auto missing tn", `{"action":"auto","tailnet_device_id":99999}`, 404, "Tailscale 设备不存在"},
	}
	for _, c := range cases {
		rec := doJSON(t, h, "POST", "/api/device-links", c.body)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.wantErr) {
			t.Errorf("%s: got %d %s, want %d containing %q", c.name, rec.Code, strings.TrimSpace(rec.Body.String()), c.code, c.wantErr)
		}
	}
	// String-typed id is rejected as invalid JSON body (400).
	rec := doJSON(t, h, "POST", "/api/device-links", `{"lan_device_id":"1","tailnet_device_id":2,"action":"link"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("string id = %d, want 400", rec.Code)
	}
	// Nothing was written by the failed requests.
	all, _ := st.ListDeviceLinks(context.Background())
	if len(all) != 0 {
		t.Errorf("failed validations wrote links: %+v", all)
	}
}

func TestDeviceLinkAutoWithoutMonitorDegrades(t *testing.T) {
	srv, st := newTestServer(t) // no monitor
	_, lan, _, tn := seedLinkPair(t, st)
	rec := doJSON(t, srv.Handler(), "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(lan.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"auto"}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "monitor") {
		t.Errorf("auto without monitor = %d %s", rec.Code, rec.Body.String())
	}
	// Manual link/unlink still work without monitor.
	rec = doJSON(t, srv.Handler(), "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(lan.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"link"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("manual link without monitor = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/device-links", "")
	if rec.Code != http.StatusOK {
		t.Errorf("list links without monitor = %d", rec.Code)
	}
}

func TestDeviceLinkCascadeOnDeviceDelete(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	_, lan, _, tn := seedLinkPair(t, st)
	if rec := doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(lan.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"link"}`); rec.Code != http.StatusOK {
		t.Fatalf("link = %d", rec.Code)
	}
	if rec := doJSON(t, h, "DELETE", "/api/devices/"+itoa(tn.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	rec := doJSON(t, h, "GET", "/api/device-links", "")
	var links struct {
		Links []store.DeviceLink `json:"links"`
		Count int                `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &links)
	if links.Count != 0 {
		t.Errorf("links after device delete = %+v", links.Links)
	}
	// The surviving LAN device has no stale link.
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(lan.ID), "")
	var d map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if d["link"] != nil {
		t.Errorf("stale link after counterpart delete: %v", d["link"])
	}
}

func TestDeviceLinkFieldsInExports(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	_, lan, _, tn := seedLinkPair(t, st)
	if rec := doJSON(t, h, "POST", "/api/device-links",
		`{"lan_device_id":`+itoa(lan.ID)+`,"tailnet_device_id":`+itoa(tn.ID)+`,"action":"link"}`); rec.Code != http.StatusOK {
		t.Fatalf("link = %d %s", rec.Code, rec.Body.String())
	}
	// CSV export has the new columns with values on the linked rows.
	rec := doJSON(t, h, "GET", "/api/devices/export?format=csv", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("csv = %d", rec.Code)
	}
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	hdr := strings.Split(lines[0], ",")
	col := map[string]int{}
	for i, c := range hdr {
		col[c] = i
	}
	for _, c := range []string{"cur_addr", "linked_device_id", "link_source", "link_confidence", "link_reason"} {
		if _, ok := col[c]; !ok {
			t.Fatalf("csv header missing %q: %v", c, hdr)
		}
	}
	sawTN, sawLAN := false, false
	for _, line := range lines[1:] {
		fields := strings.Split(line, ",")
		switch fields[col["network"]] {
		case "tailnet":
			sawTN = true
			if fields[col["cur_addr"]] != "192.168.1.115:41641" ||
				fields[col["linked_device_id"]] != itoa(lan.ID) ||
				fields[col["link_source"]] != scanner.LinkSourceManual {
				t.Errorf("tailnet csv row = %v", fields)
			}
		case "lan":
			if fields[col["ip"]] == "192.168.1.115" {
				sawLAN = true
				if fields[col["cur_addr"]] != "" || fields[col["linked_device_id"]] != itoa(tn.ID) ||
					fields[col["link_confidence"]] != scanner.LinkConfidenceStrong {
					t.Errorf("lan csv row = %v", fields)
				}
			}
		}
	}
	if !sawTN || !sawLAN {
		t.Errorf("csv rows missing: tn=%v lan=%v\n%s", sawTN, sawLAN, rec.Body.String())
	}

	// JSON export embeds the Device fields (cur_addr / link / link_blocked).
	rec = doJSON(t, h, "GET", "/api/devices/export?format=json", "")
	var exp struct {
		Devices []map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range exp.Devices {
		if d["network"] == "tailnet" {
			found = true
			if d["cur_addr"] != "192.168.1.115:41641" {
				t.Errorf("json export cur_addr = %v", d["cur_addr"])
			}
			link, ok := d["link"].(map[string]any)
			if !ok || link["linked_device_id"].(float64) != float64(lan.ID) {
				t.Errorf("json export link = %v", d["link"])
			}
		}
	}
	if !found {
		t.Error("json export missing tailnet device")
	}
}
