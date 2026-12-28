package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

func seedSelfDevices(t *testing.T, st *store.Store) (lanSelf, tnSelf, lanOther, tnOther scanner.Device) {
	t.Helper()
	ctx := context.Background()
	var err error
	lanSelf, err = st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "本机", Vendor: "LANtern 本机",
		Type: scanner.TypeComputer, TypeReason: "LANtern 运行所在主机",
		TypeConfidence: 0.9, Online: true, FirstSeen: 1000, LastSeen: 2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	tnSelf, err = st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nSelf00000000001",
		IP: "100.64.0.101", Hostname: "lantern-host", Name: "本机",
		TailnetDNSName: "lantern-host.example-tailnet.ts.net", OS: "linux",
		Type: scanner.TypeComputer, TypeReason: "Tailscale 节点 OS=linux",
		TypeConfidence: 0.9, Services: []string{"tailscale"}, Online: true,
		FirstSeen: 1000, LastSeen: 2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	lanOther, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604",
		Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tnOther, _, err = st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.107",
		Hostname: "dev-tm1604", TailnetDNSName: "dev-tm1604.tail.ts.net", OS: "linux",
		Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestSelfDeviceAPIListOrderLinkAndExports(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	lanSelf, tnSelf, _, _ := seedSelfDevices(t, st)

	if err := srv.monitor.RecomputeLinks(context.Background()); err != nil {
		t.Fatalf("recompute links: %v", err)
	}

	// GET /api/devices: self rows first (is_self DESC), paired with source self.
	rec := doJSON(t, h, "GET", "/api/devices", "")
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
	if list.Count != 4 || len(list.Devices) != 4 {
		t.Fatalf("count = %d, want 4", list.Count)
	}
	// The two self rows are first (is_self DESC), both carrying is_self: true.
	for i := 0; i < 2; i++ {
		if list.Devices[i]["is_self"] != true {
			t.Errorf("device[%d] is not self: %v", i, list.Devices[i])
		}
	}
	for i := 2; i < 4; i++ {
		if _, has := list.Devices[i]["is_self"]; has {
			t.Errorf("non-self device[%d] carries is_self: %v", i, list.Devices[i])
		}
	}
	byID := map[float64]map[string]any{}
	for _, d := range list.Devices {
		byID[d["id"].(float64)] = d
	}
	lanRow := byID[float64(lanSelf.ID)]
	tnRow := byID[float64(tnSelf.ID)]
	if lanRow["network"] != "lan" || lanRow["ip"] != "192.168.1.59" || lanRow["mac"] != "00:fa:00:00:00:01" ||
		lanRow["hostname"] != "lantern-host" || lanRow["name"] != "本机" || lanRow["vendor"] != "LANtern 本机" ||
		lanRow["type"] != "computer" || lanRow["type_reason"] != "LANtern 运行所在主机" ||
		lanRow["online"] != true || lanRow["is_gateway"] != false {
		t.Errorf("lan self row = %v", lanRow)
	}
	if svcs, ok := lanRow["services"].([]any); !ok || len(svcs) != 0 {
		t.Errorf("lan self services = %v, want []", lanRow["services"])
	}
	if tnRow["network"] != "tailnet" || tnRow["ip"] != "100.64.0.101" || tnRow["hostname"] != "lantern-host" ||
		tnRow["os"] != "linux" || tnRow["tailnet_id"] != "nSelf00000000001" ||
		tnRow["tailnet_dns_name"] != "lantern-host.example-tailnet.ts.net" || tnRow["services"].([]any)[0] != "tailscale" {
		t.Errorf("tailnet self row = %v", tnRow)
	}
	// Links: source "self", strong, exact reason, counterparts flagged is_self.
	for _, row := range []map[string]any{lanRow, tnRow} {
		link, ok := row["link"].(map[string]any)
		if !ok {
			t.Fatalf("self row missing link: %v", row)
		}
		if link["source"] != "self" || link["confidence"] != "strong" || link["reason"] != "LANtern 本机（同一主机）" {
			t.Errorf("self link = %v", link)
		}
		ld := link["linked_device"].(map[string]any)
		if ld["is_self"] != true {
			t.Errorf("linked_device summary missing is_self: %v", ld)
		}
	}
	if lanRow["link"].(map[string]any)["linked_device_id"].(float64) != float64(tnSelf.ID) {
		t.Errorf("lan self link target = %v", lanRow["link"])
	}
	if tnRow["link"].(map[string]any)["linked_device_id"].(float64) != float64(lanSelf.ID) {
		t.Errorf("tailnet self link target = %v", tnRow["link"])
	}

	// GET /api/device-links includes the self row.
	rec = doJSON(t, h, "GET", "/api/device-links", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("links status = %d", rec.Code)
	}
	var linksResp struct {
		Links []map[string]any `json:"links"`
		Count int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &linksResp)
	foundSelf := false
	for _, l := range linksResp.Links {
		if l["lan_device_id"].(float64) == float64(lanSelf.ID) && l["tailnet_device_id"].(float64) == float64(tnSelf.ID) {
			foundSelf = true
			if l["source"] != "self" || l["confidence"] != "strong" || l["reason"] != "LANtern 本机（同一主机）" ||
				l["manual_blocked"] != false {
				t.Errorf("self link row = %v", l)
			}
		}
	}
	if !foundSelf {
		t.Errorf("device-links missing self row: %+v", linksResp.Links)
	}

	// CSV export: is_self is the last column (after merge_blocked).
	rec = doJSON(t, h, "GET", "/api/devices/export?format=csv", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("csv status = %d", rec.Code)
	}
	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, name := range rows[0] {
		col[name] = i
	}
	idx, ok := col["is_self"]
	if !ok {
		t.Fatalf("csv header missing is_self: %v", rows[0])
	}
	if idx != len(rows[0])-1 {
		t.Errorf("is_self column = %d, want last (%d)", idx, len(rows[0])-1)
	}
	if col["merge_blocked"] != idx-1 {
		t.Errorf("is_self must follow merge_blocked: merge_blocked=%d is_self=%d", col["merge_blocked"], idx)
	}
	if len(rows) != 5 {
		t.Fatalf("csv rows = %d, want header + 4", len(rows))
	}
	selfCSV := 0
	for _, r := range rows[1:] {
		if r[idx] == "true" {
			selfCSV++
		} else if r[idx] != "false" {
			t.Errorf("is_self csv value = %q", r[idx])
		}
	}
	if selfCSV != 2 {
		t.Errorf("csv is_self true rows = %d, want 2", selfCSV)
	}
	// JSON export embeds is_self.
	rec = doJSON(t, h, "GET", "/api/devices/export?format=json", "")
	var exp struct {
		Devices []map[string]any `json:"devices"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &exp)
	jsonSelf := 0
	for _, d := range exp.Devices {
		if d["is_self"] == true {
			jsonSelf++
		}
	}
	if jsonSelf != 2 {
		t.Errorf("json export is_self rows = %d, want 2", jsonSelf)
	}

	// /api/system counts raw rows including the two self rows.
	rec = doJSON(t, h, "GET", "/api/system", "")
	var sys map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &sys)
	if sys["device_count"].(float64) != 4 || sys["online_count"].(float64) != 4 {
		t.Errorf("system counts = %v/%v, want 4/4", sys["device_count"], sys["online_count"])
	}
}

func TestSelfDeviceAPIRestrictions(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	lanSelf, tnSelf, lanOther, tnOther := seedSelfDevices(t, st)
	ctx := context.Background()
	if err := srv.monitor.RecomputeLinks(ctx); err != nil {
		t.Fatal(err)
	}

	// DELETE self (LAN or tailnet) -> 400.
	for _, id := range []int64{lanSelf.ID, tnSelf.ID} {
		rec := doJSON(t, h, "DELETE", "/api/devices/"+itoa(id), "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("delete self %d status = %d, want 400", id, rec.Code)
			continue
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["error"] != "本机设备不可删除" {
			t.Errorf("delete self %d body = %v", id, body)
		}
	}
	// Rows still exist.
	if _, err := st.GetSelfDevice(ctx, scanner.NetworkLAN); err != nil {
		t.Errorf("lan self deleted: %v", err)
	}
	if _, err := st.GetSelfDevice(ctx, scanner.NetworkTailnet); err != nil {
		t.Errorf("tailnet self deleted: %v", err)
	}

	// WOL self (LAN or tailnet) -> 400 with the self message (checked before
	// the generic tailnet message).
	for _, id := range []int64{lanSelf.ID, tnSelf.ID} {
		rec := doJSON(t, h, "POST", "/api/devices/"+itoa(id)+"/wol", "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("wol self %d status = %d, want 400", id, rec.Code)
			continue
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["error"] != "本机设备不支持 Wake-on-LAN" {
			t.Errorf("wol self %d body = %v", id, body)
		}
	}

	// POST /api/device-links: link / unlink / auto touching self -> 400.
	linkCases := []struct {
		name string
		body string
	}{
		{"link lan-self", `{"lan_device_id":` + itoa(lanSelf.ID) + `,"tailnet_device_id":` + itoa(tnOther.ID) + `,"action":"link"}`},
		{"link tailnet-self", `{"lan_device_id":` + itoa(lanOther.ID) + `,"tailnet_device_id":` + itoa(tnSelf.ID) + `,"action":"link"}`},
		{"unlink pair", `{"lan_device_id":` + itoa(lanSelf.ID) + `,"tailnet_device_id":` + itoa(tnSelf.ID) + `,"action":"unlink"}`},
		{"unlink tailnet-self", `{"lan_device_id":` + itoa(lanOther.ID) + `,"tailnet_device_id":` + itoa(tnSelf.ID) + `,"action":"unlink"}`},
		{"auto lan-self", `{"lan_device_id":` + itoa(lanSelf.ID) + `,"action":"auto"}`},
		{"auto tailnet-self", `{"tailnet_device_id":` + itoa(tnSelf.ID) + `,"action":"auto"}`},
		{"auto pair", `{"lan_device_id":` + itoa(lanSelf.ID) + `,"tailnet_device_id":` + itoa(tnOther.ID) + `,"action":"auto"}`},
	}
	for _, c := range linkCases {
		rec := doJSON(t, h, "POST", "/api/device-links", c.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 body=%s", c.name, rec.Code, rec.Body.String())
			continue
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["error"] != "本机设备不支持手动修改关联" {
			t.Errorf("%s: error = %q", c.name, body["error"])
		}
	}
	// Self link is intact after the rejected attempts.
	link, err := st.GetActiveLinkForDevice(ctx, tnSelf.ID)
	if err != nil || link.Source != scanner.LinkSourceSelf || link.LanDeviceID != lanSelf.ID {
		t.Errorf("self link changed by rejected calls: %+v err=%v", link, err)
	}
	// The other pair may auto-link to each other (hostname dev-tm1604), but
	// never to a self device.
	if l, lerr := st.GetActiveLinkForDevice(ctx, tnOther.ID); lerr == nil {
		if l.LanDeviceID == lanSelf.ID || l.TailnetDeviceID == tnSelf.ID || l.Source == scanner.LinkSourceSelf {
			t.Errorf("other tailnet device linked to self: %+v", l)
		}
	}

	// POST /api/device-merges: link / unlink / auto touching self -> 400.
	mergeCases := []struct {
		name string
		body string
	}{
		{"link primary self", `{"primary_device_id":` + itoa(lanSelf.ID) + `,"merged_device_id":` + itoa(lanOther.ID) + `,"action":"link"}`},
		{"link merged self", `{"primary_device_id":` + itoa(lanOther.ID) + `,"merged_device_id":` + itoa(lanSelf.ID) + `,"action":"link"}`},
		{"unlink self", `{"primary_device_id":` + itoa(lanSelf.ID) + `,"merged_device_id":` + itoa(lanOther.ID) + `,"action":"unlink"}`},
		{"auto primary self", `{"primary_device_id":` + itoa(lanSelf.ID) + `,"action":"auto"}`},
		{"auto merged self", `{"merged_device_id":` + itoa(lanSelf.ID) + `,"action":"auto"}`},
	}
	for _, c := range mergeCases {
		rec := doJSON(t, h, "POST", "/api/device-merges", c.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 body=%s", c.name, rec.Code, rec.Body.String())
			continue
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["error"] != "本机设备不支持合并操作" {
			t.Errorf("%s: error = %q", c.name, body["error"])
		}
	}
	if merges, _ := st.ListDeviceMerges(ctx); len(merges) != 0 {
		t.Errorf("rejected merge calls wrote rows: %+v", merges)
	}

	// PATCH self: name / note / type allowed and persisted; type becomes manual.
	rec := doJSON(t, h, "PATCH", "/api/devices/"+itoa(lanSelf.ID), `{"name":"我的主机","note":"书房","type":"nas"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch self status = %d body=%s", rec.Code, rec.Body.String())
	}
	var patched map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &patched)
	if patched["name"] != "我的主机" || patched["note"] != "书房" || patched["type"] != "nas" ||
		patched["type_source"] != "manual" || patched["is_self"] != true {
		t.Errorf("patched self = %v", patched)
	}
	// PATCH body carrying is_self has no effect (field is not exposed).
	rec = doJSON(t, h, "PATCH", "/api/devices/"+itoa(lanOther.ID), `{"name":"x","is_self":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch other status = %d", rec.Code)
	}
	other, _ := st.GetDevice(ctx, lanOther.ID)
	if other.IsSelf {
		t.Errorf("PATCH set is_self on normal device: %+v", other)
	}
	// POST /api/devices ignores is_self: the created row is a normal device.
	rec = doJSON(t, h, "POST", "/api/devices", `{"mac":"aa:bb:cc:00:00:42","ip":"192.168.1.95","is_self":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if _, has := created["is_self"]; has {
		t.Errorf("POST /api/devices exposed is_self: %v", created)
	}
	// Normal DELETE/WOL on a non-self device still behave (delete -> 204).
	if rec := doJSON(t, h, "DELETE", "/api/devices/"+itoa(lanOther.ID), ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete normal device status = %d", rec.Code)
	}
}
