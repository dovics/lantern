package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
)

func TestServicesRescanValidationAndConflict(t *testing.T) {
	srv, st, center := newLinkTestServer(t)
	h := srv.Handler()
	ctx := context.Background()
	lan, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:71", IP: "192.168.1.113", Hostname: "lanpc", Online: true})
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nAPI", IP: "100.64.0.71", Hostname: "tn", OS: "linux", Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unknown device -> 404.
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{"device_id":99999}`); rec.Code != http.StatusNotFound {
		t.Errorf("missing device status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Invalid scope / mode / full rules -> 400 with precise Chinese errors.
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{"scope":"bogus"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bogus scope status = %d", rec.Code)
	}
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{"mode":"bogus"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bogus mode status = %d", rec.Code)
	}
	rec := doJSON(t, h, "POST", "/api/services/rescan", `{"mode":"full"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("full without device status = %d body=%s", rec.Code, rec.Body.String())
	}
	var errResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
	if errResp["error"] != "全端口扫描仅支持单台局域网设备（需指定 device_id）" {
		t.Errorf("full without device error = %q", errResp["error"])
	}
	// Full on a tailnet device -> 400.
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{"mode":"full","device_id":`+itoa(tn.ID)+`}`); rec.Code != http.StatusBadRequest {
		t.Errorf("full tailnet status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Full with ports -> 400.
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{"mode":"full","device_id":`+itoa(lan.ID)+`,"ports":"80"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("full with ports status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Invalid JSON -> 400.
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad json status = %d", rec.Code)
	}

	// Subscribe to SSE bus, start a quick rescan of the single LAN device and
	// verify 202 body + 409 on a concurrent request + service_scan events.
	ch, cancel := center.Subscribe()
	defer cancel()
	rec = doJSON(t, h, "POST", "/api/services/rescan", `{"device_id":`+itoa(lan.ID)+`,"ports":"1"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("quick rescan status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	for _, k := range []string{"scan_id", "running", "device_ids", "mode", "total_ports", "scope"} {
		if _, ok := resp[k]; !ok {
			t.Errorf("rescan response missing %q: %v", k, resp)
		}
	}
	if resp["running"] != true || resp["mode"] != "quick" || resp["scope"] != "lan" {
		t.Errorf("rescan response = %v", resp)
	}
	if rec := doJSON(t, h, "POST", "/api/services/rescan", `{"scope":"lan"}`); rec.Code != http.StatusConflict {
		t.Errorf("concurrent rescan status = %d body=%s", rec.Code, rec.Body.String())
	} else {
		_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
		if errResp["error"] != "服务扫描正在进行中" {
			t.Errorf("conflict error = %q", errResp["error"])
		}
	}

	// Wait for the done event over SSE.
	deadline := time.After(15 * time.Second)
	done := false
	var phases []string
	for !done {
		select {
		case ev := <-ch:
			if ev.Type != notify.EventServiceScan {
				continue
			}
			m, _ := ev.Payload.(map[string]any)
			ph, _ := m["phase"].(string)
			phases = append(phases, ph)
			if ph == "done" {
				if m["running"] != false {
					t.Errorf("done event running = %v", m["running"])
				}
				done = true
			}
		case <-deadline:
			t.Fatalf("no service_scan done event; phases=%v", phases)
		}
	}
	// Device JSON now exposes ports_scanned_at (and mdns_services when present).
	rec = doJSON(t, h, "GET", "/api/devices/"+itoa(lan.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get device status = %d", rec.Code)
	}
	var dev map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &dev)
	if v, _ := dev["ports_scanned_at"].(float64); v <= 0 {
		t.Errorf("ports_scanned_at missing/zero: %v", dev["ports_scanned_at"])
	}
}

func TestServicesRescanEmptyDeviceListReturns400(t *testing.T) {
	srv, _, _ := newLinkTestServer(t)
	rec := doJSON(t, srv.Handler(), "POST", "/api/services/rescan", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty scope all status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestDeviceJSONMDNSServicesField(t *testing.T) {
	srv, st := newTestServer(t)
	ctx := context.Background()
	d, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "aa:bb:cc:00:00:81", IP: "192.168.1.117", Hostname: "mac", Online: true,
		MDNSServices: []scanner.MDNSServiceInstance{{Service: "companion-link", Port: 49152, Name: "mac"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(d.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	list, ok := raw["mdns_services"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("mdns_services = %v", raw["mdns_services"])
	}
	first := list[0].(map[string]any)
	if first["service"] != "companion-link" || first["port"].(float64) != 49152 || first["name"] != "mac" {
		t.Errorf("mdns_services[0] = %v", first)
	}
	// Devices without mDNS services omit the field (omitempty).
	plain, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:82", IP: "192.168.1.118", Online: true})
	if err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/devices/"+itoa(plain.ID), "")
	raw = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	if _, ok := raw["mdns_services"]; ok {
		t.Errorf("plain device should omit mdns_services: %v", raw["mdns_services"])
	}
	if _, ok := raw["ports_scanned_at"]; ok {
		t.Errorf("unscanned device should omit ports_scanned_at: %v", raw["ports_scanned_at"])
	}
}
