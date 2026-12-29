package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/security"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/webhook"
)

type p3Env struct {
	srv    *Server
	st     *store.Store
	center *notify.Center
	sec    *security.Service
	hooks  *webhook.Service
}

func newPhase3Server(t *testing.T, mutate func(*security.Options)) *p3Env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api-p3.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	secOpts := security.Options{
		Store: st, Center: center, GatewayIP: "192.168.1.1",
		SelfIP: "192.168.1.59", SelfMAC: "aa:bb:cc:dd:ee:20",
		LocalIPs:      []string{"192.168.1.59"},
		ExposureDelay: 0, ProcNetDir: t.TempDir(),
	}
	if mutate != nil {
		mutate(&secOpts)
	}
	sec := security.New(secOpts)
	t.Cleanup(sec.Stop)
	hooks := webhook.New(webhook.Options{Store: st, Center: center, Timeout: 2 * time.Second, QueueSize: 32, Version: "test"})
	t.Cleanup(hooks.Stop)
	srv, err := New(Options{AuthDisabled: true, Store: st, Center: center, Security: sec, Webhooks: hooks, Version: "test"})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return &p3Env{srv: srv, st: st, center: center, sec: sec, hooks: hooks}
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("response not JSON (%d): %s", rec.Code, rec.Body.String())
	}
	return m
}

func TestSecurityUnavailableWithoutService(t *testing.T) {
	srv, _ := newTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/security/status"},
		{"GET", "/api/security/events"},
		{"POST", "/api/security/gateway/accept"},
		{"POST", "/api/security/ack-all"},
		{"GET", "/api/security/exposure"},
		{"POST", "/api/security/exposure/check"},
		{"GET", "/api/webhooks"},
		{"POST", "/api/webhooks"},
		{"GET", "/api/webhooks/1/deliveries"},
		{"POST", "/api/webhooks/1/test"},
	} {
		rec := doJSON(t, srv.Handler(), tc.method, tc.path, "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
	// The events catalog works without the service.
	rec := doJSON(t, srv.Handler(), "GET", "/api/webhooks/events", "")
	if rec.Code != 200 || len(decodeBody(t, rec)["events"].([]any)) < 15 {
		t.Errorf("events catalog = %d %s", rec.Code, rec.Body.String())
	}
	// /api/system has no security block when neither service is wired.
	rec = doJSON(t, srv.Handler(), "GET", "/api/system", "")
	if _, has := decodeBody(t, rec)["security"]; has {
		t.Errorf("system security present without services")
	}
}

func TestSecurityStatusEventsAndAcceptAPI(t *testing.T) {
	e := newPhase3Server(t, nil)
	h := e.srv.Handler()
	ctx := context.Background()
	// Baseline gateway, then a change, then an IP conflict.
	e.sec.ObserveIPMAC("192.168.1.1", "00:e0:fc:00:00:01", "neighbor")
	e.sec.ObserveIPMAC("192.168.1.1", "de:ad:be:ef:00:01", "neighbor")
	for i := 0; i < 2; i++ {
		e.sec.ObserveIPMAC("192.168.1.89", "00:fa:00:00:00:02", "neighbor")
		e.sec.ObserveIPMAC("192.168.1.89", "aa:bb:cc:dd:ee:37", "neighbor")
	}

	rec := doJSON(t, h, "GET", "/api/security/status", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	st := decodeBody(t, rec)
	if st["ok"] != false || st["risk"] != "high" {
		t.Errorf("status risk/ok = %v/%v", st["risk"], st["ok"])
	}
	gw := st["gateway"].(map[string]any)
	if gw["ip"] != "192.168.1.1" || gw["mac"] != "de:ad:be:ef:00:01" || gw["baseline_mac"] != "00:e0:fc:00:00:01" || gw["mac_matches"] != false {
		t.Errorf("gateway = %v", gw)
	}
	if gw["baseline_at"].(float64) == 0 {
		t.Errorf("baseline_at missing: %v", gw)
	}
	for _, k := range []string{"last_check_at", "events_24h", "unacked_high", "counts_by_kind", "exposure"} {
		if _, ok := st[k]; !ok {
			t.Errorf("status missing %q: %v", k, st)
		}
	}
	if st["unacked_high"].(float64) != 1 {
		t.Errorf("unacked_high = %v", st["unacked_high"])
	}

	// Events with filter and range validation.
	rec = doJSON(t, h, "GET", "/api/security/events?range=1h&kind=ip_conflict&severity=medium", "")
	if rec.Code != 200 {
		t.Fatalf("events = %d %s", rec.Code, rec.Body.String())
	}
	ev := decodeBody(t, rec)
	if ev["count"].(float64) != 1 || ev["events"].([]any)[0].(map[string]any)["kind"] != "ip_conflict" {
		t.Errorf("events = %v", ev)
	}
	if ev["by_kind"].(map[string]any)["ip_conflict"].(float64) != 1 || ev["by_severity"].(map[string]any)["medium"].(float64) != 1 {
		t.Errorf("counts = %v %v", ev["by_kind"], ev["by_severity"])
	}
	if ev["to"].(float64) <= ev["from"].(float64) {
		t.Errorf("from/to = %v/%v", ev["from"], ev["to"])
	}
	first := ev["events"].([]any)[0].(map[string]any)
	if first["meta"].(map[string]any)["ip"] != "192.168.1.89" || first["acked_at"] != nil {
		t.Errorf("event fields = %v", first)
	}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/security/events?range=2h", 400},
		{"/api/security/events?limit=abc", 400},
		{"/api/security/events?limit=0", 400},
		{"/api/security/events?severity=critical", 400},
		{"/api/security/events?range=7d&limit=999", 200},
		{"/api/security/events", 200},
	} {
		if rec := doJSON(t, h, "GET", tc.path, ""); rec.Code != tc.want {
			t.Errorf("GET %s = %d, want %d", tc.path, rec.Code, tc.want)
		}
	}

	// Ack the conflict event.
	conflictID := int64(first["id"].(float64))
	rec = doJSON(t, h, "POST", "/api/security/events/"+strconvItoa(conflictID)+"/ack", "")
	if rec.Code != 200 || decodeBody(t, rec)["ok"] != true {
		t.Errorf("ack = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, "POST", "/api/security/events/99999/ack", ""); rec.Code != 404 {
		t.Errorf("ack missing = %d", rec.Code)
	}
	if rec := doJSON(t, h, "POST", "/api/security/events/abc/ack", ""); rec.Code != 400 {
		t.Errorf("ack bad id = %d", rec.Code)
	}

	// Accept the new gateway MAC -> status clears to none/ok.
	rec = doJSON(t, h, "POST", "/api/security/gateway/accept", "")
	if rec.Code != 200 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	st = decodeBody(t, rec)
	gw = st["gateway"].(map[string]any)
	if st["risk"] != "none" || st["ok"] != true || gw["baseline_mac"] != "de:ad:be:ef:00:01" || gw["mac_matches"] != true {
		t.Errorf("after accept = %v", st)
	}
	// An accepted_gateway info event exists.
	rec = doJSON(t, h, "GET", "/api/security/events?range=1h", "")
	evs := decodeBody(t, rec)["events"].([]any)
	foundAccepted := false
	for _, x := range evs {
		m := x.(map[string]any)
		if m["kind"] == "accepted_gateway" && m["severity"] == "info" {
			foundAccepted = true
		}
	}
	if !foundAccepted {
		t.Errorf("accepted_gateway event missing: %v", evs)
	}
	// Ack-all returns the updated count.
	_, _ = e.sec.AckAll(ctx)
	rec = doJSON(t, h, "POST", "/api/security/ack-all", "")
	if rec.Code != 200 || decodeBody(t, rec)["ok"] != true {
		t.Errorf("ack-all = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSecurityExposureAPIAndSystemSummary(t *testing.T) {
	e := newPhase3Server(t, nil)
	h := e.srv.Handler()
	rec := doJSON(t, h, "GET", "/api/security/exposure", "")
	if rec.Code != 200 {
		t.Fatalf("exposure = %d %s", rec.Code, rec.Body.String())
	}
	snap := decodeBody(t, rec)
	if snap["available"] != true || snap["upnp_available"] != false {
		t.Errorf("snapshot = %v", snap)
	}
	if snap["checked_at"].(float64) == 0 || snap["reason"] == "" {
		t.Errorf("snapshot header = %v", snap)
	}
	for _, k := range []string{"public_ip", "vm", "mappings", "local_listeners", "summary", "notes"} {
		if _, ok := snap[k]; !ok {
			t.Errorf("snapshot missing %q", k)
		}
	}
	// POST check returns a fresh checked_at.
	time.Sleep(1100 * time.Millisecond)
	rec = doJSON(t, h, "POST", "/api/security/exposure/check", "")
	if rec.Code != 200 {
		t.Fatalf("check = %d %s", rec.Code, rec.Body.String())
	}
	snap2 := decodeBody(t, rec)
	if snap2["checked_at"].(float64) <= snap["checked_at"].(float64) {
		t.Errorf("checked_at not refreshed: %v -> %v", snap["checked_at"], snap2["checked_at"])
	}
	// /api/system includes the compact security summary.
	rec = doJSON(t, h, "GET", "/api/system", "")
	sys := decodeBody(t, rec)
	sum, ok := sys["security"].(map[string]any)
	if !ok {
		t.Fatalf("system security missing: %s", rec.Body.String())
	}
	for _, k := range []string{"risk", "events_24h", "unacked_high", "gateway_mac_matches", "exposure_risk", "exposure_score", "webhooks_enabled"} {
		if _, has := sum[k]; !has {
			t.Errorf("system security missing %q: %v", k, sum)
		}
	}
	if sum["exposure_risk"] != "none" || sum["webhooks_enabled"].(float64) != 0 {
		t.Errorf("system security = %v", sum)
	}
}

func TestWebhooksAPI(t *testing.T) {
	e := newPhase3Server(t, nil)
	h := e.srv.Handler()
	var mu sync.Mutex
	var got []map[string]any
	var gotHeader http.Header
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		got = append(got, m)
		gotHeader = r.Header.Clone()
		gotBody = b
		mu.Unlock()
		w.WriteHeader(201)
	}))
	defer srv.Close()

	// Create with a secret.
	rec := doJSON(t, h, "POST", "/api/webhooks", `{"name":"Home Assistant","url":"`+srv.URL+`/api/webhook/lantern","secret":"hush","events":["device.online","*"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	created := decodeBody(t, rec)
	id := int64(created["id"].(float64))
	if created["has_secret"] != true || created["enabled"] != true || created["last_status"].(float64) != 0 {
		t.Errorf("created = %v", created)
	}
	if strings.Contains(rec.Body.String(), "hush") || strings.Contains(rec.Body.String(), `"secret"`) {
		t.Errorf("secret leaked in create response: %s", rec.Body.String())
	}

	// Validation errors (Chinese messages).
	for _, tc := range []struct{ body, wantSub string }{
		{`{"name":"","url":"http://x/"}`, "name"},
		{`{"name":"x","url":"ftp://x/"}`, "http"},
		{`{"name":"x","url":"http://"}`, "主机"},
		{`{"name":"x","url":"http://x/","events":["no.such.event"]}`, "未知的事件类型"},
		{`{bad json`, "invalid JSON"},
	} {
		rec := doJSON(t, h, "POST", "/api/webhooks", tc.body)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.wantSub) {
			t.Errorf("POST %s -> %d %s", tc.body, rec.Code, rec.Body.String())
		}
	}

	// List never returns the secret.
	rec = doJSON(t, h, "GET", "/api/webhooks", "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "hush") {
		t.Errorf("list = %d %s", rec.Code, rec.Body.String())
	}
	list := decodeBody(t, rec)
	if list["count"].(float64) != 1 || list["available"] != true {
		t.Errorf("list = %v", list)
	}

	// PUT partial update without secret keeps has_secret; empty clears it.
	rec = doJSON(t, h, "PUT", "/api/webhooks/"+strconvItoa(id), `{"name":"HA 2"}`)
	if rec.Code != 200 {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	up := decodeBody(t, rec)
	if up["name"] != "HA 2" || up["has_secret"] != true {
		t.Errorf("put name = %v", up)
	}
	rec = doJSON(t, h, "PUT", "/api/webhooks/"+strconvItoa(id), `{"secret":""}`)
	if rec.Code != 200 || decodeBody(t, rec)["has_secret"] != false {
		t.Errorf("clear secret = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, "PUT", "/api/webhooks/"+strconvItoa(id), `{"url":"file:///etc/passwd"}`); rec.Code != 400 {
		t.Errorf("put bad url = %d", rec.Code)
	}
	if rec := doJSON(t, h, "PUT", "/api/webhooks/99999", `{"name":"x"}`); rec.Code != 404 {
		t.Errorf("put missing = %d", rec.Code)
	}

	// Restore a secret so we can verify the test endpoint signature.
	doJSON(t, h, "PUT", "/api/webhooks/"+strconvItoa(id), `{"secret":"sig-key"}`)
	rec = doJSON(t, h, "POST", "/api/webhooks/"+strconvItoa(id)+"/test", "")
	if rec.Code != 200 {
		t.Fatalf("test = %d %s", rec.Code, rec.Body.String())
	}
	tr := decodeBody(t, rec)
	if tr["ok"] != true || tr["status"].(float64) != 201 || tr["error"] != "" {
		t.Errorf("test result = %v", tr)
	}
	mu.Lock()
	if len(got) != 1 || got[0]["event"] != "test" || got[0]["id"] != gotHeader.Get("X-Lantern-Delivery") {
		t.Errorf("received = %v headers=%v", got, gotHeader)
	}
	if gotHeader.Get("X-Lantern-Event") != "test" || gotHeader.Get("User-Agent") != "LANtern/test" {
		t.Errorf("headers = %v", gotHeader)
	}
	mac := hmac.New(sha256.New, []byte("sig-key"))
	mac.Write(gotBody)
	if gotHeader.Get("X-Lantern-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("signature mismatch")
	}
	mu.Unlock()
	if rec := doJSON(t, h, "POST", "/api/webhooks/99999/test", ""); rec.Code != 404 {
		t.Errorf("test missing = %d", rec.Code)
	}

	// Deliveries list.
	rec = doJSON(t, h, "GET", "/api/webhooks/"+strconvItoa(id)+"/deliveries", "")
	if rec.Code != 200 {
		t.Fatalf("deliveries = %d %s", rec.Code, rec.Body.String())
	}
	dl := decodeBody(t, rec)
	if dl["count"].(float64) != 1 || dl["deliveries"].([]any)[0].(map[string]any)["event"] != "test" {
		t.Errorf("deliveries = %v", dl)
	}
	if rec := doJSON(t, h, "GET", "/api/webhooks/99999/deliveries", ""); rec.Code != 404 {
		t.Errorf("deliveries missing = %d", rec.Code)
	}

	// Delete -> 204, then 404.
	if rec := doJSON(t, h, "DELETE", "/api/webhooks/"+strconvItoa(id), ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete = %d", rec.Code)
	}
	if rec := doJSON(t, h, "DELETE", "/api/webhooks/"+strconvItoa(id), ""); rec.Code != 404 {
		t.Errorf("delete again = %d", rec.Code)
	}
}

func TestSSEDeliversSecurityEvent(t *testing.T) {
	e := newPhase3Server(t, nil)
	ts := httptest.NewServer(e.srv.Handler())
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// Give the subscription a moment, then trigger a security event.
	go func() {
		time.Sleep(150 * time.Millisecond)
		for i := 0; i < 2; i++ {
			e.sec.ObserveIPMAC("192.168.1.89", "00:fa:00:00:00:02", "neighbor")
			e.sec.ObserveIPMAC("192.168.1.89", "aa:bb:cc:dd:ee:37", "neighbor")
		}
	}()
	buf := make([]byte, 0, 8192)
	tmp := make([]byte, 1024)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n, rerr := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if strings.Contains(string(buf), "event: security") {
			break
		}
		if rerr != nil {
			break
		}
	}
	text := string(buf)
	if !strings.Contains(text, "event: security") || !strings.Contains(text, `"kind":"ip_conflict"`) {
		t.Errorf("SSE stream missing security event: %s", text)
	}
}
