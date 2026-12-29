package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/upnp"
)

func baselineMappings() []upnp.RouterMapping {
	return []upnp.RouterMapping{
		{Protocol: "UDP", ExternalPort: 54726, InternalPort: 54726, InternalIP: "192.168.1.100", Description: "ZeroTier/0000000000@54726", Enabled: true, LeaseDuration: 0},
		{Protocol: "UDP", ExternalPort: 41641, InternalPort: 41641, InternalIP: "192.168.1.115", Description: "tailscale-device", Enabled: true, LeaseDuration: 7200},
		{Protocol: "UDP", ExternalPort: 14940, InternalPort: 41641, InternalIP: "192.168.1.18", Description: "tailscale-portmap", Enabled: true, LeaseDuration: 7200},
		{Protocol: "UDP", ExternalPort: 30399, InternalPort: 41641, InternalIP: "192.168.1.59", Description: "tailscale-portmap", Enabled: true, LeaseDuration: 7200},
	}
}

type upnpTestEnv struct {
	srv *Server
	st  *store.Store
	igd *upnp.FakeIGD
	svc *upnp.Service
	h   http.Handler
}

func newUPnPTestServer(t *testing.T) *upnpTestEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api-upnp-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	igd := upnp.NewFakeIGD()
	igd.Seed(baselineMappings())
	center := notify.NewCenter(st)
	svc := upnp.New(upnp.Options{Store: st, Center: center, IGD: igd, PublicIPInterval: 60 * time.Second, LocalIPs: []string{"192.168.1.59"}})
	srv, err := New(Options{AuthDisabled: true, Store: st, Center: center, UPnP: svc})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return &upnpTestEnv{srv: srv, st: st, igd: igd, svc: svc, h: srv.Handler()}
}

func TestPortMappingsListBaseline(t *testing.T) {
	e := newUPnPTestServer(t)
	rec := doJSON(t, e.h, "GET", "/api/port-mappings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp upnp.ListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Count != 4 || len(resp.Mappings) != 4 {
		t.Fatalf("resp = %+v", resp)
	}
	for _, m := range resp.Mappings {
		if m.Owned || m.Source != "upnp" || m.ID >= 0 || !m.Present {
			t.Errorf("baseline mapping = %+v", m)
		}
	}
	if !resp.Router.Available || resp.Router.Capacity != 64 || resp.Router.Used != 4 || resp.Router.ControlURL == "" {
		t.Errorf("router = %+v", resp.Router)
	}
}

func TestPortMappingsListDegraded(t *testing.T) {
	e := newUPnPTestServer(t)
	e.igd.SetAvailable(false)
	rec := doJSON(t, e.h, "GET", "/api/port-mappings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("degraded list should be 200, got %d", rec.Code)
	}
	var resp upnp.ListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Router.Available || resp.Router.LastError == "" {
		t.Errorf("router = %+v", resp.Router)
	}
}

func TestPortMappingsCreateFlow(t *testing.T) {
	e := newUPnPTestServer(t)
	body := `{"protocol":"TCP","external_port":45001,"internal_port":8080,"internal_ip":"192.168.1.59","name":"web","lease_duration":120}`
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var pm upnp.PortMapping
	if err := json.Unmarshal(rec.Body.Bytes(), &pm); err != nil {
		t.Fatal(err)
	}
	if !pm.Owned || pm.Source != "lantern" || pm.ID <= 0 || pm.Name != "web" || pm.LeaseRemaining == nil {
		t.Errorf("created = %+v", pm)
	}
	if pm.Description != "lantern: web" {
		t.Errorf("router description = %q, want %q", pm.Description, "lantern: web")
	}

	// Conflict with baseline non-owned port (no overwrite) -> 409 + existing.
	conflict := `{"protocol":"UDP","external_port":54726,"internal_port":9000,"internal_ip":"192.168.1.59","name":"lantern-it"}`
	rec = doJSON(t, e.h, "POST", "/api/port-mappings", conflict)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	var cerr struct {
		Error    string           `json:"error"`
		Code     string           `json:"code"`
		Existing upnp.PortMapping `json:"existing"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &cerr)
	if cerr.Code != "conflict" || cerr.Existing.ExternalPort != 54726 || cerr.Existing.Owned || cerr.Error == "" {
		t.Errorf("conflict body = %+v", cerr)
	}

	// overwrite=true -> 201.
	over := `{"protocol":"UDP","external_port":54726,"internal_port":9000,"internal_ip":"192.168.1.59","name":"x","overwrite":true}`
	rec = doJSON(t, e.h, "POST", "/api/port-mappings", over)
	if rec.Code != http.StatusCreated {
		t.Fatalf("overwrite status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Validation errors -> 400.
	for _, bad := range []string{
		`{"protocol":"ICMP","external_port":1,"internal_port":1,"internal_ip":"192.168.1.59"}`,
		`{"protocol":"TCP","external_port":0,"internal_port":1,"internal_ip":"192.168.1.59"}`,
		`{"protocol":"TCP","external_port":1,"internal_port":1,"internal_ip":"nope"}`,
		`not json`,
	} {
		rec = doJSON(t, e.h, "POST", "/api/port-mappings", bad)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("bad body %s -> status %d", bad, rec.Code)
		}
	}
}

func TestPortMappingsTableFull409(t *testing.T) {
	e := newUPnPTestServer(t)
	fill := make([]upnp.RouterMapping, 0, 60)
	for i := 0; i < 60; i++ {
		fill = append(fill, upnp.RouterMapping{Protocol: "TCP", ExternalPort: 50000 + i, InternalPort: 50000 + i, InternalIP: "192.168.1.102", Description: "filler", Enabled: true})
	}
	e.igd.Seed(fill)
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45001,"internal_port":45001,"internal_ip":"192.168.1.59"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != "table_full" || body["error"] == "" {
		t.Errorf("body = %+v", body)
	}
}

func TestPortMappingsRouterError502(t *testing.T) {
	e := newUPnPTestServer(t)
	e.igd.FailAlways("Add", context.DeadlineExceeded)
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45002,"internal_port":45002,"internal_ip":"192.168.1.59"}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != "router_error" || body["detail"] == "" {
		t.Errorf("body = %+v", body)
	}
}

func TestPortMappingsDeleteFlow(t *testing.T) {
	e := newUPnPTestServer(t)
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45003,"internal_port":80,"internal_ip":"192.168.1.59","name":"del"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var pm upnp.PortMapping
	_ = json.Unmarshal(rec.Body.Bytes(), &pm)

	// Delete non-owned without force -> 409 code=not_owned.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/0?protocol=UDP&external_port=54726", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("non-owned delete: %d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != "not_owned" {
		t.Errorf("body = %+v", body)
	}

	// Delete owned by id -> 204.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(pm.ID), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete owned: %d %s", rec.Code, rec.Body.String())
	}
	// Delete again -> 404.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(pm.ID), "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", rec.Code)
	}
	// Invalid id -> 400.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/abc", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid id: %d", rec.Code)
	}

	// Force delete non-owned by query params (id=0 placeholder) -> 204.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/0?protocol=UDP&external_port=54726&force=true", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("force delete: %d %s", rec.Code, rec.Body.String())
	}
	// Baseline reduced from 4 to 3; other entries intact.
	if got := len(e.igd.Entries()); got != 3 {
		t.Errorf("entries = %d, want 3", got)
	}
}

func TestPortMappingsSyncRenewStatusAndSystem(t *testing.T) {
	e := newUPnPTestServer(t)
	// Sync: router lost owned mapping -> rebuilt.
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45004,"internal_port":45004,"internal_ip":"192.168.1.59","name":"sync","lease_duration":120}`)
	var pm upnp.PortMapping
	_ = json.Unmarshal(rec.Body.Bytes(), &pm)
	e.igd.RemoveDirect("TCP", 45004)
	rec = doJSON(t, e.h, "POST", "/api/port-mappings/sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync: %d %s", rec.Code, rec.Body.String())
	}
	var list upnp.ListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if _, err := e.igd.GetSpecific(context.Background(), "TCP", 45004); err != nil {
		t.Errorf("sync did not rebuild: %v", err)
	}

	// Renew.
	rec = doJSON(t, e.h, "POST", "/api/port-mappings/"+strconvItoa(pm.ID)+"/renew", "")
	if rec.Code != http.StatusOK {
		t.Errorf("renew: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e.h, "POST", "/api/port-mappings/9999/renew", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("renew missing: %d", rec.Code)
	}

	// /api/upnp/status.
	rec = doJSON(t, e.h, "GET", "/api/upnp/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d", rec.Code)
	}
	var st upnp.SystemStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if !st.Available || st.CapacityEstimate != 64 || st.OwnedCount != 1 || st.Used != 5 {
		t.Errorf("upnp status = %+v", st)
	}

	// /api/system exposes upnp + public_ip (once public IP was fetched).
	rec = doJSON(t, e.h, "POST", "/api/port-mappings/sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync2: %d", rec.Code)
	}
	rec = doJSON(t, e.h, "GET", "/api/system", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("system: %d", rec.Code)
	}
	var sys map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &sys)
	if sys["public_ip"] != "203.0.113.10" {
		t.Errorf("system public_ip = %v", sys["public_ip"])
	}
	upnpObj, ok := sys["upnp"].(map[string]any)
	if !ok || upnpObj["available"] != true || upnpObj["capacity_estimate"] != float64(64) {
		t.Errorf("system upnp = %v", sys["upnp"])
	}
	if upnpObj["public_ip"] != "203.0.113.10" {
		t.Errorf("upnp public_ip = %v", upnpObj["public_ip"])
	}

	// /api/health exposes public_ip and upnp.
	rec = doJSON(t, e.h, "GET", "/api/health", "")
	var health map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &health)
	if health["public_ip"] != "203.0.113.10" {
		t.Errorf("health public_ip = %v", health["public_ip"])
	}
}

func TestPortMappingsWithoutUPnPServiceDegrades(t *testing.T) {
	srv, _ := newTestServer(t)
	rec := doJSON(t, srv.Handler(), "GET", "/api/port-mappings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	rec = doJSON(t, srv.Handler(), "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":1,"internal_port":1,"internal_ip":"192.168.1.59"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("create without service: %d", rec.Code)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/upnp/status", "")
	if rec.Code != http.StatusOK {
		t.Errorf("status without service: %d", rec.Code)
	}
}

var _ = time.Now

func TestPortMappingsDeleteBySynthesizedID(t *testing.T) {
	e := newUPnPTestServer(t)
	// Find the negative id of a non-owned baseline mapping from GET.
	rec := doJSON(t, e.h, "GET", "/api/port-mappings", "")
	var list upnp.ListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	var negID int64
	for _, m := range list.Mappings {
		if !m.Owned && m.Protocol == "UDP" && m.ExternalPort == 54726 {
			negID = m.ID
		}
	}
	if negID >= 0 {
		t.Fatalf("synthesized id = %d", negID)
	}
	// Without force -> 409 not_owned.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(negID), "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("no force: %d %s", rec.Code, rec.Body.String())
	}
	// With force -> 204, no query params needed.
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(negID)+"?force=true", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("force: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := e.igd.GetSpecific(context.Background(), "UDP", 54726); err == nil {
		t.Error("entry should be gone")
	}
}

func TestPortMappingsDeletableAndDeleteRejected(t *testing.T) {
	e := newUPnPTestServer(t)
	// GET: deletable reflects internal_ip == local host IP (.59).
	rec := doJSON(t, e.h, "GET", "/api/port-mappings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d", rec.Code)
	}
	var list upnp.ListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	for _, m := range list.Mappings {
		want := m.InternalIP == "192.168.1.59"
		if m.Deletable != want {
			t.Errorf("%s %d -> %s: deletable=%v want %v", m.Protocol, m.ExternalPort, m.InternalIP, m.Deletable, want)
		}
	}
	// raw JSON includes the field for every mapping.
	var raw struct {
		Mappings []map[string]any `json:"mappings"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	for _, m := range raw.Mappings {
		if _, ok := m["deletable"]; !ok {
			t.Errorf("mapping missing deletable key: %v", m)
		}
	}

	// Huawei rule: only .59 entries can be deleted.
	e.igd.SimulateHuaweiDeleteRule("192.168.1.59")
	var nonLocalID int64
	for _, m := range list.Mappings {
		if m.ExternalPort == 54726 {
			nonLocalID = m.ID
		}
	}
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(nonLocalID)+"?force=true", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete rejected status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error    string           `json:"error"`
		Code     string           `json:"code"`
		UPnPCode int              `json:"upnp_code"`
		Existing upnp.PortMapping `json:"existing"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Code != "delete_rejected" || body.UPnPCode != 714 {
		t.Errorf("body = %+v", body)
	}
	if body.Existing.ExternalPort != 54726 || body.Existing.InternalIP != "192.168.1.100" || body.Existing.Deletable || body.Existing.Owned {
		t.Errorf("existing = %+v", body.Existing)
	}
	for _, want := range []string{"714", "192.168.1.100", "不是本机", "光猫管理页面"} {
		if !strings.Contains(body.Error, want) {
			t.Errorf("error missing %q: %s", want, body.Error)
		}
	}
	// Router still has 4 entries; nothing deleted.
	if got := len(e.igd.Entries()); got != 4 {
		t.Errorf("entries = %d, want 4", got)
	}
	// Local non-owned mapping (30399 -> .59) CAN be force-deleted.
	var localID int64
	for _, m := range list.Mappings {
		if m.ExternalPort == 30399 {
			localID = m.ID
		}
	}
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(localID)+"?force=true", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete local non-owned: %d %s", rec.Code, rec.Body.String())
	}
	// Owned local mapping create + delete -> 201 then 204.
	rec = doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45090,"internal_port":45090,"internal_ip":"192.168.1.59","name":"t","lease_duration":60}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var pm upnp.PortMapping
	_ = json.Unmarshal(rec.Body.Bytes(), &pm)
	if !pm.Deletable {
		t.Errorf("created mapping deletable = false: %+v", pm)
	}
	rec = doJSON(t, e.h, "DELETE", "/api/port-mappings/"+strconvItoa(pm.ID), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete owned: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPortMappingsRouterLocalIPTargetFields(t *testing.T) {
	e := newUPnPTestServer(t)
	rec := doJSON(t, e.h, "GET", "/api/port-mappings", "")
	var raw struct {
		Router map[string]any `json:"router"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	if raw.Router["local_ip"] != "192.168.1.59" {
		t.Errorf("router.local_ip = %v", raw.Router["local_ip"])
	}
	ips, ok := raw.Router["local_ips"].([]any)
	if !ok || len(ips) != 1 || ips[0] != "192.168.1.59" {
		t.Errorf("router.local_ips = %v", raw.Router["local_ips"])
	}
	if raw.Router["only_local_targets"] != false {
		t.Errorf("router.only_local_targets = %v (options default false)", raw.Router["only_local_targets"])
	}
	// /api/system upnp block carries local_ip.
	rec = doJSON(t, e.h, "GET", "/api/system", "")
	var sys struct {
		UPnP map[string]any `json:"upnp"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sys)
	if sys.UPnP["local_ip"] != "192.168.1.59" {
		t.Errorf("system.upnp = %v", sys.UPnP)
	}
}

func newUPnPLocalOnlyTestServer(t *testing.T) *upnpTestEnv {
	t.Helper()
	e := newUPnPTestServer(t)
	// Rebuild the service with OnlyLocalTargets enabled.
	svc := upnp.New(upnp.Options{Store: e.st, Center: notify.NewCenter(e.st), IGD: e.igd, LocalIPs: []string{"192.168.1.59"}, LocalIP: "192.168.1.59", OnlyLocalTargets: true})
	srv, err := New(Options{AuthDisabled: true, Store: e.st, Center: notify.NewCenter(e.st), UPnP: svc})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return &upnpTestEnv{srv: srv, st: e.st, igd: e.igd, svc: svc, h: srv.Handler()}
}

func TestPortMappingsCreatePrecheckTargetNotAllowed(t *testing.T) {
	e := newUPnPLocalOnlyTestServer(t)
	rec := doJSON(t, e.h, "GET", "/api/port-mappings", "")
	var list upnp.ListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if !list.Router.OnlyLocalTargets || list.Router.LocalIP != "192.168.1.59" {
		t.Fatalf("router = %+v", list.Router)
	}

	rec = doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45679,"internal_port":80,"internal_ip":"192.168.1.115","name":"remote"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error      string   `json:"error"`
		Code       string   `json:"code"`
		AllowedIPs []string `json:"allowed_ips"`
		UPnPCode   *int     `json:"upnp_code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Code != "target_not_allowed" || body.UPnPCode != nil {
		t.Errorf("body = %+v", body)
	}
	if len(body.AllowedIPs) != 1 || body.AllowedIPs[0] != "192.168.1.59" {
		t.Errorf("allowed_ips = %v", body.AllowedIPs)
	}
	for _, want := range []string{"192.168.1.59", "402", "Tailscale"} {
		if !strings.Contains(body.Error, want) {
			t.Errorf("error missing %q: %s", want, body.Error)
		}
	}
	if len(e.igd.Adds()) != 0 || len(e.igd.Entries()) != 4 {
		t.Errorf("router touched: adds=%v entries=%d", e.igd.Adds(), len(e.igd.Entries()))
	}

	// Local target still works.
	rec = doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45678,"internal_port":45678,"internal_ip":"192.168.1.59","name":"local","lease_duration":60}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("local create = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPortMappingsCreateRouter402TargetNotAllowed(t *testing.T) {
	e := newUPnPTestServer(t) // OnlyLocalTargets=false: exercise router-side 402
	e.igd.FailNext("Add", &upnp.UPnPError{Op: "AddPortMapping", Code: upnp.CodeInvalidArgs, Desc: "Invalid Args"})
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45679,"internal_port":80,"internal_ip":"192.168.1.115","name":"remote"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error      string   `json:"error"`
		Code       string   `json:"code"`
		AllowedIPs []string `json:"allowed_ips"`
		UPnPCode   int      `json:"upnp_code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Code != "target_not_allowed" || body.UPnPCode != 402 {
		t.Errorf("body = %+v", body)
	}
	if len(body.AllowedIPs) != 1 || body.AllowedIPs[0] != "192.168.1.59" {
		t.Errorf("allowed_ips = %v", body.AllowedIPs)
	}
	if !strings.Contains(body.Error, "192.168.1.59") {
		t.Errorf("error = %q", body.Error)
	}
}

func TestPortMappingsRenewPrecheckTargetNotAllowed(t *testing.T) {
	e := newUPnPTestServer(t) // OnlyLocalTargets=false: create a non-local owned mapping
	rec := doJSON(t, e.h, "POST", "/api/port-mappings", `{"protocol":"TCP","external_port":45677,"internal_port":45677,"internal_ip":"192.168.1.115","name":"remote"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d body=%s", rec.Code, rec.Body.String())
	}
	var pm upnp.PortMapping
	_ = json.Unmarshal(rec.Body.Bytes(), &pm)
	// Rebuild the service with OnlyLocalTargets enabled on the same store.
	svc := upnp.New(upnp.Options{Store: e.st, Center: notify.NewCenter(e.st), IGD: e.igd, LocalIPs: []string{"192.168.1.59"}, LocalIP: "192.168.1.59", OnlyLocalTargets: true})
	srv, err := New(Options{AuthDisabled: true, Store: e.st, Center: notify.NewCenter(e.st), UPnP: svc})
	if err != nil {
		t.Fatal(err)
	}
	before := len(e.igd.Adds())
	rec = doJSON(t, srv.Handler(), "POST", "/api/port-mappings/"+strconvItoa(pm.ID)+"/renew", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("renew status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Code       string   `json:"code"`
		AllowedIPs []string `json:"allowed_ips"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Code != "target_not_allowed" || len(body.AllowedIPs) != 1 || body.AllowedIPs[0] != "192.168.1.59" {
		t.Errorf("body = %+v", body)
	}
	if len(e.igd.Adds()) != before {
		t.Errorf("renew must not call AddPortMapping: adds %d -> %d", before, len(e.igd.Adds()))
	}
}
