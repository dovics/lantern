package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// seedMergeAPIDevices creates the x99 duplicate-device scenario on the test
// store: an iPad Pro real MAC + random MAC duplicate, a MacBook Air real MAC +
// random MAC duplicate, a single random iPad, a gateway, and a tailnet node.
func seedMergeAPIDevices(t *testing.T, st *store.Store) (ipadReal, ipadRand, macReal, macRand, singleRand, gw, tn scanner.Device) {
	t.Helper()
	ctx := context.Background()
	var err error
	up := func(d scanner.Device) scanner.Device {
		if err != nil {
			return d
		}
		var out scanner.Device
		out, err = st.UpsertDevice(ctx, d)
		return out
	}
	ipadReal = up(scanner.Device{
		MAC: "00:03:93:00:00:01", IP: "192.168.1.108", Hostname: "myipad",
		Name: "ipad pro", Vendor: "Apple", Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 100, LastSeen: 900,
	})
	ipadRand = up(scanner.Device{
		MAC: "02:aa:bb:cc:dd:41", IP: "192.168.1.106", Hostname: "myipad",
		Vendor: scanner.RandomMACVendor, Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 200, LastSeen: 300,
	})
	macReal = up(scanner.Device{
		MAC: "00:03:93:00:00:04", IP: "192.168.1.49", Hostname: "demacbook-air",
		Vendor: "Apple", Model: "Mac14,2", Type: scanner.TypePhone, Online: true,
		Services: []string{"raop", "airplay", "companion-link", "asquic"}, FirstSeen: 300, LastSeen: 900,
	})
	macRand = up(scanner.Device{
		MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.114", Hostname: "demacbook-air",
		Vendor: scanner.RandomMACVendor, Model: "0,1,2", Type: scanner.TypePhone,
		Services: []string{"raop", "airplay", "companion-link", "asquic"}, FirstSeen: 400, LastSeen: 500,
	})
	singleRand = up(scanner.Device{
		MAC: "02:aa:bb:cc:dd:52", IP: "192.168.1.110", Hostname: "ipad-4",
		Vendor: scanner.RandomMACVendor, Model: "J407AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 500, LastSeen: 600,
	})
	gw = up(scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "Huawei IGD",
		Vendor: "Huawei", Model: "Huawei EchoLife Series", IsGateway: true,
		Type: scanner.TypeRouter, Online: true, Services: []string{"igd"},
	})
	tn, _, err = st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nIPad", IP: "100.64.1.2",
		Hostname: "ipad-pro", OS: "iOS", Type: scanner.TypePhone, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestDeviceMergesEmptyListAndValidation(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	ipadReal, ipadRand, _, _, _, gw, tn := seedMergeAPIDevices(t, st)

	// Empty list: merges is an empty JSON array, count 0.
	rec := doJSON(t, h, "GET", "/api/device-merges", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d", rec.Code)
	}
	var empty struct {
		Merges []map[string]any `json:"merges"`
		Count  int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &empty)
	if empty.Merges == nil || len(empty.Merges) != 0 || empty.Count != 0 {
		t.Errorf("empty list = %s", rec.Body.String())
	}

	cases := []struct {
		name string
		body string
		code int
		msg  string
	}{
		{"bad action", `{"primary_device_id":1,"merged_device_id":2,"action":"bogus"}`, 400, "action 必须是 link、unlink 或 auto"},
		{"missing action", `{"primary_device_id":1,"merged_device_id":2}`, 400, "action 必须是 link、unlink 或 auto"},
		{"missing ids", `{"action":"link"}`, 400, "primary_device_id 和 merged_device_id 均为必填正整数"},
		{"zero id", `{"primary_device_id":0,"merged_device_id":2,"action":"link"}`, 400, "primary_device_id 和 merged_device_id 均为必填正整数"},
		{"negative id", `{"primary_device_id":-1,"merged_device_id":2,"action":"unlink"}`, 400, "primary_device_id 和 merged_device_id 均为必填正整数"},
		{"same id", `{"primary_device_id":3,"merged_device_id":3,"action":"link"}`, 400, "primary_device_id 与 merged_device_id 不能相同"},
		{"primary missing", `{"primary_device_id":9999,"merged_device_id":` + itoa(ipadRand.ID) + `,"action":"link"}`, 404, "主设备不存在"},
		{"merged missing", `{"primary_device_id":` + itoa(ipadReal.ID) + `,"merged_device_id":9999,"action":"unlink"}`, 404, "被合并设备不存在"},
		{"primary tailnet", `{"primary_device_id":` + itoa(tn.ID) + `,"merged_device_id":` + itoa(ipadRand.ID) + `,"action":"link"}`, 400, "primary_device_id 必须是局域网设备"},
		{"merged tailnet", `{"primary_device_id":` + itoa(ipadReal.ID) + `,"merged_device_id":` + itoa(tn.ID) + `,"action":"unlink"}`, 400, "merged_device_id 必须是局域网设备"},
		{"primary gateway", `{"primary_device_id":` + itoa(gw.ID) + `,"merged_device_id":` + itoa(ipadRand.ID) + `,"action":"link"}`, 400, "网关设备不允许参与设备合并"},
		{"merged gateway", `{"primary_device_id":` + itoa(ipadReal.ID) + `,"merged_device_id":` + itoa(gw.ID) + `,"action":"unlink"}`, 400, "网关设备不允许参与设备合并"},
		{"auto no ids", `{"action":"auto"}`, 400, "auto 需要 primary_device_id 或 merged_device_id（至少一个）"},
		{"auto negative", `{"primary_device_id":-1,"action":"auto"}`, 400, "设备 id 必须是正整数"},
		{"auto same id", `{"primary_device_id":` + itoa(ipadReal.ID) + `,"merged_device_id":` + itoa(ipadReal.ID) + `,"action":"auto"}`, 400, "primary_device_id 与 merged_device_id 不能相同"},
		{"auto missing device", `{"merged_device_id":9999,"action":"auto"}`, 404, "被合并设备不存在"},
	}
	for _, c := range cases {
		rec := doJSON(t, h, "POST", "/api/device-merges", c.body)
		if rec.Code != c.code {
			t.Errorf("%s: status = %d want %d body=%s", c.name, rec.Code, c.code, rec.Body.String())
			continue
		}
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp["error"] != c.msg {
			t.Errorf("%s: error = %v want %q", c.name, resp["error"], c.msg)
		}
	}
	// Invalid JSON.
	if rec := doJSON(t, h, "POST", "/api/device-merges", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad json = %d", rec.Code)
	}
	// Nothing was persisted by the rejected calls.
	rec = doJSON(t, h, "GET", "/api/device-merges", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &empty)
	if empty.Count != 0 {
		t.Errorf("rejected calls persisted rows: %s", rec.Body.String())
	}
}

func TestDeviceMergeAutoAndDeviceJSONViews(t *testing.T) {
	srv, st, center := newLinkTestServer(t)
	h := srv.Handler()
	ipadReal, ipadRand, macReal, macRand, singleRand, gw, tn := seedMergeAPIDevices(t, st)
	// Give the random iPad member a tailnet link so the summary carries it.
	if _, _, err := st.SetManualLink(context.Background(), ipadRand.ID, tn.ID, "用户手动关联", 100); err != nil {
		t.Fatal(err)
	}
	ch, cancel := center.Subscribe()
	defer cancel()

	rec := doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","merged_device_id":`+itoa(ipadRand.ID)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("auto = %d body=%s", rec.Code, rec.Body.String())
	}
	var autoResp struct {
		OK    bool           `json:"ok"`
		Merge map[string]any `json:"merge"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &autoResp)
	if !autoResp.OK || autoResp.Merge == nil || autoResp.Merge["primary_device_id"].(float64) != float64(ipadReal.ID) ||
		autoResp.Merge["source"] != scanner.MergeSourceAutoModelHostname {
		t.Errorf("auto response = %s", rec.Body.String())
	}

	// GET /api/device-merges lists both automatic groups.
	rec = doJSON(t, h, "GET", "/api/device-merges", "")
	var list struct {
		Merges []map[string]any `json:"merges"`
		Count  int              `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 2 || len(list.Merges) != 2 {
		t.Fatalf("merges = %s", rec.Body.String())
	}
	for _, m := range list.Merges {
		for _, k := range []string{"id", "primary_device_id", "merged_device_id", "source", "confidence", "reason", "manual_blocked", "created_at", "updated_at"} {
			if _, ok := m[k]; !ok {
				t.Errorf("merge row missing %q: %v", k, m)
			}
		}
		if m["manual_blocked"] != false {
			t.Errorf("active row manual_blocked = %v", m["manual_blocked"])
		}
	}
	// An explicit auto for the pair form returns the active merge row.
	rec = doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","primary_device_id":`+itoa(macReal.ID)+`,"merged_device_id":`+itoa(macRand.ID)+`}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("pair auto = %d %s", rec.Code, rec.Body.String())
	}

	// Device JSON for the primary iPad: merged_devices summary, group_online
	// false (both offline), no merged_into, summary has no link/merged_devices.
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(ipadReal.ID), "")
	var primary map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &primary)
	if _, has := primary["merged_into"]; has {
		t.Errorf("primary has merged_into: %v", primary["merged_into"])
	}
	mds, ok := primary["merged_devices"].([]any)
	if !ok || len(mds) != 1 {
		t.Fatalf("primary merged_devices = %v", primary["merged_devices"])
	}
	sum := mds[0].(map[string]any)
	if sum["id"].(float64) != float64(ipadRand.ID) || sum["network"] != "lan" ||
		sum["mac"] != "02:aa:bb:cc:dd:41" || sum["ip"] != "192.168.1.106" ||
		sum["hostname"] != "myipad" || sum["type"] != "phone" ||
		sum["merge_source"] != scanner.MergeSourceAutoModelHostname ||
		sum["merge_confidence"] != scanner.MergeConfidenceStrong || sum["merge_reason"] != "相同型号 J617AP 与主机名 myipad" {
		t.Errorf("merged_devices summary = %v", sum)
	}
	if sum["has_tailnet_link"] != true {
		t.Errorf("summary has_tailnet_link = %v", sum["has_tailnet_link"])
	}
	ltd, ok := sum["linked_tailnet_device"].(map[string]any)
	if !ok || ltd["id"].(float64) != float64(tn.ID) || ltd["network"] != "tailnet" || ltd["os"] != "iOS" {
		t.Errorf("summary linked_tailnet_device = %v", sum["linked_tailnet_device"])
	}
	if _, recursive := sum["merged_devices"]; recursive {
		t.Errorf("summary recurses: %v", sum)
	}
	if _, recursive := sum["link"]; recursive {
		t.Errorf("summary carries link: %v", sum)
	}
	if primary["group_online"] != nil {
		t.Errorf("offline ipad group_online = %v, want omitted", primary["group_online"])
	}

	// Secondary iPad: merged_into + group_online omitted + its own link intact.
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(ipadRand.ID), "")
	var secondary map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &secondary)
	if secondary["merged_into"].(float64) != float64(ipadReal.ID) {
		t.Errorf("secondary merged_into = %v", secondary["merged_into"])
	}
	if _, has := secondary["merged_devices"]; has {
		t.Errorf("secondary has merged_devices: %v", secondary["merged_devices"])
	}
	if secondary["link"] == nil {
		t.Errorf("secondary lost its tailnet link: %v", secondary)
	}

	// MacBook group has an online primary: group_online true on both members.
	for _, id := range []int64{macReal.ID, macRand.ID} {
		rec = doJSON(t, h, "GET", "/api/devices/"+itoa(id), "")
		var d map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		if d["group_online"] != true {
			t.Errorf("device %d group_online = %v, want true", id, d["group_online"])
		}
	}
	// Single random device and gateway have no merge fields.
	for _, id := range []int64{singleRand.ID, gw.ID} {
		rec = doJSON(t, h, "GET", "/api/devices/"+itoa(id), "")
		var d map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		for _, k := range []string{"merged_into", "merged_devices", "merge_blocked", "group_online"} {
			if _, has := d[k]; has {
				t.Errorf("device %d unexpectedly has %q: %v", id, k, d[k])
			}
		}
	}

	// List endpoint carries the same fields.
	rec = doJSON(t, h, "GET", "/api/devices", "")
	var devices struct {
		Devices []map[string]any `json:"devices"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &devices)
	byID := map[float64]map[string]any{}
	for _, d := range devices.Devices {
		byID[d["id"].(float64)] = d
	}
	if len(byID[float64(ipadReal.ID)]["merged_devices"].([]any)) != 1 || byID[float64(ipadRand.ID)]["merged_into"].(float64) != float64(ipadReal.ID) {
		t.Errorf("list views missing merge fields")
	}
	if byID[float64(macRand.ID)]["group_online"] != true {
		t.Errorf("list group_online = %v", byID[float64(macRand.ID)]["group_online"])
	}

	// SSE: merge_change events were broadcast for the changed devices.
	saw := map[int64]bool{}
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type != notify.EventDevice {
			continue
		}
		if pm, ok := ev.Payload.(map[string]any); ok && pm["reason"] == "merge_change" {
			if d, has := pm["device"].(scanner.Device); has {
				saw[d.ID] = true
			}
		}
	}
	for _, id := range []int64{ipadReal.ID, ipadRand.ID, macReal.ID, macRand.ID} {
		if !saw[id] {
			t.Errorf("missing merge_change SSE for device %d (saw=%v)", id, saw)
		}
	}
}

func parseCSVRecords(t *testing.T, body string) [][]string {
	t.Helper()
	r := csv.NewReader(strings.NewReader(body))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v\n%s", err, body)
	}
	if len(records) == 0 {
		t.Fatal("empty csv")
	}
	return records
}

func TestDeviceMergeManualLinkUnlinkAutoAndBlock(t *testing.T) {
	srv, st, center := newLinkTestServer(t)
	h := srv.Handler()
	ipadReal, ipadRand, _, _, singleRand, _, _ := seedMergeAPIDevices(t, st)
	// Start from the automatic state.
	doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","merged_device_id":`+itoa(ipadRand.ID)+`}`)
	ch, cancel := center.Subscribe()
	defer cancel()
	drainMergeChange := func() map[int64]bool {
		saw := map[int64]bool{}
		for len(ch) > 0 {
			ev := <-ch
			if ev.Type != notify.EventDevice {
				continue
			}
			if pm, ok := ev.Payload.(map[string]any); ok && pm["reason"] == "merge_change" {
				if d, has := pm["device"].(scanner.Device); has {
					saw[d.ID] = true
				}
			}
		}
		return saw
	}

	// Manual link: singleRand (a random iPad) is manually merged into the real
	// MacBook... use ipadReal as primary of singleRand.
	rec := doJSON(t, h, "POST", "/api/device-merges",
		`{"primary_device_id":`+itoa(ipadReal.ID)+`,"merged_device_id":`+itoa(singleRand.ID)+`,"action":"link"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("link = %d %s", rec.Code, rec.Body.String())
	}
	var linkResp struct {
		Merge map[string]any `json:"merge"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &linkResp)
	if linkResp.Merge["source"] != scanner.MergeSourceManual || linkResp.Merge["confidence"] != scanner.MergeConfidenceStrong ||
		linkResp.Merge["primary_device_id"].(float64) != float64(ipadReal.ID) || linkResp.Merge["manual_blocked"] != false {
		t.Errorf("link response = %s", rec.Body.String())
	}
	if saw := drainMergeChange(); !saw[ipadReal.ID] || !saw[singleRand.ID] {
		t.Errorf("link SSE merge_change = %v, want devices %d and %d", saw, ipadReal.ID, singleRand.ID)
	}
	// Group now has two secondaries: ipadRand and singleRand.
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(ipadReal.ID), "")
	var primary map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &primary)
	if mds := primary["merged_devices"].([]any); len(mds) != 2 {
		t.Fatalf("primary merged_devices = %v", primary["merged_devices"])
	}

	// Unlink the ipad pair: active row removed, block row written, both sides
	// merge_blocked, singleRand stays merged.
	rec = doJSON(t, h, "POST", "/api/device-merges",
		`{"primary_device_id":`+itoa(ipadReal.ID)+`,"merged_device_id":`+itoa(ipadRand.ID)+`,"action":"unlink"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unlink = %d %s", rec.Code, rec.Body.String())
	}
	var unlinkResp struct {
		OK            bool           `json:"ok"`
		Merge         any            `json:"merge"`
		ManualBlocked bool           `json:"manual_blocked"`
		Block         map[string]any `json:"block"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &unlinkResp)
	if !unlinkResp.OK || unlinkResp.Merge != nil || !unlinkResp.ManualBlocked || unlinkResp.Block == nil ||
		unlinkResp.Block["manual_blocked"] != true || unlinkResp.Block["reason"] != "用户手动拆分" ||
		unlinkResp.Block["source"] != scanner.MergeSourceManual {
		t.Errorf("unlink response = %s", rec.Body.String())
	}
	if saw := drainMergeChange(); !saw[ipadReal.ID] || !saw[ipadRand.ID] {
		t.Errorf("unlink SSE merge_change = %v, want devices %d and %d", saw, ipadReal.ID, ipadRand.ID)
	}
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(ipadRand.ID), "")
	var randDev map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &randDev)
	if randDev["merge_blocked"] != true || randDev["merged_into"] != nil {
		t.Errorf("unlinked secondary = %v", randDev)
	}
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(ipadReal.ID), "")
	_ = json.Unmarshal(rec.Body.Bytes(), &primary)
	if primary["merge_blocked"] != true {
		t.Errorf("primary merge_blocked = %v", primary["merge_blocked"])
	}
	if mds := primary["merged_devices"].([]any); len(mds) != 1 {
		t.Errorf("primary merged_devices after unlink = %v", mds)
	}

	// Auto recompute must keep the blocked pair unmerged and the manual merge
	// intact.
	if rec := doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","merged_device_id":`+itoa(ipadRand.ID)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("auto after unlink = %d %s", rec.Code, rec.Body.String())
	}
	// NOTE: single-id auto clears ALL overrides of ipadRand only; the block
	// involves ipadReal too and is cleared by a single-id auto on either
	// device. So re-check with a fresh block: block again, then auto on the
	// pair (both ids) to clear only that pair.
	if rec := doJSON(t, h, "POST", "/api/device-merges",
		`{"primary_device_id":`+itoa(ipadReal.ID)+`,"merged_device_id":`+itoa(ipadRand.ID)+`,"action":"unlink"}`); rec.Code != http.StatusOK {
		t.Fatalf("re-unlink = %d", rec.Code)
	}
	rec = doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","merged_device_id":`+itoa(ipadRand.ID)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("single auto = %d", rec.Code)
	}
	var autoResp struct {
		Merge map[string]any `json:"merge"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &autoResp)
	// The single-id auto cleared the block involving ipadRand, so the
	// automatic model_hostname merge is restored.
	if autoResp.Merge == nil || autoResp.Merge["source"] != scanner.MergeSourceAutoModelHostname || autoResp.Merge["manual_blocked"] != false {
		t.Errorf("auto after block = %s", rec.Body.String())
	}
	// The manual merge ipadReal <- singleRand survived.
	rec = doJSON(t, h, "GET", "/api/device-merges", "")
	var list struct {
		Merges []store.DeviceMerge `json:"merges"`
		Count  int                 `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	foundManual := false
	for _, m := range list.Merges {
		if m.PrimaryDeviceID == ipadReal.ID && m.MergedDeviceID == singleRand.ID && m.Source == scanner.MergeSourceManual && !m.ManualBlocked {
			foundManual = true
		}
	}
	if !foundManual {
		t.Errorf("manual merge lost after auto: %+v", list.Merges)
	}

	// Pair auto: clear only the exact pair override. First make a manual pair
	// override, then clear it by pair and verify auto returns to automatic.
	doJSON(t, h, "POST", "/api/device-merges",
		`{"primary_device_id":`+itoa(ipadReal.ID)+`,"merged_device_id":`+itoa(singleRand.ID)+`,"action":"unlink"}`)
	rec = doJSON(t, h, "POST", "/api/device-merges",
		`{"action":"auto","primary_device_id":`+itoa(ipadReal.ID)+`,"merged_device_id":`+itoa(singleRand.ID)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair auto = %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &autoResp)
	// singleRand has no automatic evidence, so clearing the pair leaves it
	// independent; ipadRand remains automatically merged into ipadReal.
	if autoResp.Merge != nil && autoResp.Merge["merged_device_id"].(float64) == float64(singleRand.ID) {
		t.Errorf("pair auto should not restore singleRand merge: %s", rec.Body.String())
	}
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(singleRand.ID), "")
	var single map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &single)
	if single["merged_into"] != nil || single["merge_blocked"] != nil {
		t.Errorf("singleRand after pair auto = %v", single)
	}
}

func TestDeviceMergeAutoUnavailableWithoutMonitor(t *testing.T) {
	srv, st := newTestServer(t)
	h := srv.Handler()
	single, err := st.UpsertDevice(context.Background(), scanner.Device{
		MAC: "02:aa:bb:cc:dd:52", IP: "192.168.1.110", Hostname: "ipad-4", Vendor: scanner.RandomMACVendor,
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.UpsertDevice(context.Background(), scanner.Device{
		MAC: "00:03:93:00:00:01", IP: "192.168.1.108", Hostname: "myipad", Vendor: "Apple", Model: "J617AP",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","merged_device_id":`+itoa(single.ID)+`}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("auto without monitor = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "monitor 未运行") {
		t.Errorf("auto without monitor body = %s", rec.Body.String())
	}
	// link and unlink still work without the monitor.
	if rec := doJSON(t, h, "POST", "/api/device-merges",
		`{"primary_device_id":`+itoa(other.ID)+`,"merged_device_id":`+itoa(single.ID)+`,"action":"link"}`); rec.Code != http.StatusOK {
		t.Errorf("link without monitor = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, "POST", "/api/device-merges",
		`{"primary_device_id":`+itoa(other.ID)+`,"merged_device_id":`+itoa(single.ID)+`,"action":"unlink"}`); rec.Code != http.StatusOK {
		t.Errorf("unlink without monitor = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeviceMergeCascadeOnDeviceDeleteAndExports(t *testing.T) {
	srv, st, _ := newLinkTestServer(t)
	h := srv.Handler()
	ipadReal, ipadRand, macReal, macRand, _, _, tn := seedMergeAPIDevices(t, st)
	if _, _, err := st.SetManualLink(context.Background(), ipadRand.ID, tn.ID, "用户手动关联", 100); err != nil {
		t.Fatal(err)
	}
	if rec := doJSON(t, h, "POST", "/api/device-merges", `{"action":"auto","merged_device_id":`+itoa(ipadRand.ID)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("auto = %d", rec.Code)
	}

	// CSV export: existing columns keep their positions; new columns appear
	// after link_reason.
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
	oldOrder := []string{"mac", "ip", "hostname", "network", "cur_addr", "linked_device_id", "link_source", "link_confidence", "link_reason"}
	for i := 1; i < len(oldOrder); i++ {
		if col[oldOrder[i]] <= col[oldOrder[i-1]] {
			t.Fatalf("existing CSV column order changed: %v", hdr)
		}
	}
	for _, c := range []string{"merged_into", "merged_device_ids", "merge_sources", "group_online", "merge_blocked"} {
		if _, ok := col[c]; !ok {
			t.Fatalf("csv header missing %q: %v", c, hdr)
		}
	}
	if col["merged_into"] != col["link_reason"]+1 {
		t.Errorf("merged_into column position = %d, want after link_reason (%d)", col["merged_into"], col["link_reason"])
	}
	// The CSV has quoted JSON fields with commas (services/tags), so use
	// encoding/csv for row-level assertions instead of strings.Split.
	records := parseCSVRecords(t, rec.Body.String())
	rcol := map[string]int{}
	for i, c := range records[0] {
		rcol[c] = i
	}
	rows := map[string][]string{}
	for _, r := range records[1:] {
		rows[r[rcol["ip"]]] = r
	}
	realRow := rows["192.168.1.108"]
	if realRow[rcol["merged_into"]] != "" || realRow[rcol["merged_device_ids"]] != itoa(ipadRand.ID) ||
		realRow[rcol["merge_sources"]] != itoa(ipadRand.ID)+":"+scanner.MergeSourceAutoModelHostname ||
		realRow[rcol["group_online"]] != "false" || realRow[rcol["merge_blocked"]] != "false" {
		t.Errorf("primary csv row = %v", realRow)
	}
	randRow := rows["192.168.1.106"]
	if randRow[rcol["merged_into"]] != itoa(ipadReal.ID) || randRow[rcol["merged_device_ids"]] != "" {
		t.Errorf("secondary csv row = %v", randRow)
	}
	macRandRow := rows["192.168.1.114"]
	if macRandRow[rcol["group_online"]] != "true" {
		t.Errorf("macbook secondary group_online csv = %q", macRandRow[rcol["group_online"]])
	}
	if singleRow := rows["192.168.1.110"]; singleRow[rcol["merged_into"]] != "" || singleRow[rcol["merged_device_ids"]] != "" ||
		singleRow[rcol["group_online"]] != "false" {
		t.Errorf("single csv row = %v", singleRow)
	}

	// JSON export embeds the merge view fields.
	rec = doJSON(t, h, "GET", "/api/devices/export?format=json", "")
	var exp struct {
		Devices []map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range exp.Devices {
		if d["ip"] == "192.168.1.108" {
			found = true
			if mds, ok := d["merged_devices"].([]any); !ok || len(mds) != 1 {
				t.Errorf("json export primary merged_devices = %v", d["merged_devices"])
			}
		}
	}
	if !found {
		t.Error("json export missing primary device")
	}

	// Deleting the primary cascades its merge row; the secondary becomes a
	// standalone device (no merged_into, no blocked flag).
	if rec := doJSON(t, h, "DELETE", "/api/devices/"+itoa(ipadReal.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete primary = %d", rec.Code)
	}
	rec = doJSON(t, h, "GET", "/api/device-merges", "")
	var list struct {
		Merges []store.DeviceMerge `json:"merges"`
		Count  int                 `json:"count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 1 || list.Merges[0].PrimaryDeviceID != macReal.ID || list.Merges[0].MergedDeviceID != macRand.ID {
		t.Errorf("merges after primary delete = %+v", list.Merges)
	}
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(ipadRand.ID), "")
	var freed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &freed)
	if freed["merged_into"] != nil || freed["merge_blocked"] != nil {
		t.Errorf("secondary after primary delete = %v", freed)
	}
	// Deleting a secondary removes its merge row too.
	if rec := doJSON(t, h, "DELETE", "/api/devices/"+itoa(macRand.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete secondary = %d", rec.Code)
	}
	rec = doJSON(t, h, "GET", "/api/device-merges", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Count != 0 {
		t.Errorf("merges after secondary delete = %+v", list.Merges)
	}
}
