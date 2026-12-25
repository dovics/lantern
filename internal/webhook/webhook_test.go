package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

type hookEnv struct {
	svc    *Service
	st     *store.Store
	center *notify.Center
}

func newHookEnv(t *testing.T, mutate func(*Options)) *hookEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hooks.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	opts := Options{
		Store: st, Center: center, Timeout: 2 * time.Second, QueueSize: 32,
		Version: "test-1.0", DisableRetries: true,
	}
	if mutate != nil {
		mutate(&opts)
	}
	svc := New(opts)
	t.Cleanup(svc.Stop)
	return &hookEnv{svc: svc, st: st, center: center}
}

type capturedReq struct {
	Header http.Header
	Body   []byte
}

// recorder collects requests received by a test server.
type recorder struct {
	mu   sync.Mutex
	reqs []capturedReq
}

func (r *recorder) handler(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.reqs = append(r.reqs, capturedReq{Header: req.Header.Clone(), Body: body})
		r.mu.Unlock()
		w.WriteHeader(status)
	}
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}
func (r *recorder) last() capturedReq {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reqs[len(r.reqs)-1]
}

func (e *hookEnv) addHook(t *testing.T, name, url, secret string, events []string) store.Webhook {
	t.Helper()
	w, err := e.st.CreateWebhook(context.Background(), store.Webhook{
		Name: name, URL: url, Secret: secret, Events: events, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create webhook: %v", err)
	}
	return w
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func TestMapEventAllTypes(t *testing.T) {
	dev := map[string]any{"id": int64(7), "mac": "aa:bb:cc:dd:ee:07", "ip": "192.168.1.36", "hostname": "phone", "online": true, "type": "phone", "network": "lan"}
	devPayload := func(reason string) notify.Event {
		return notify.Event{Type: notify.EventDevice, Payload: map[string]any{
			"id": int64(7), "online": true, "device": dev, "reason": reason,
		}, At: 100}
	}
	cases := []struct {
		name string
		ev   notify.Event
		want string // "" = no mapping
	}{
		{"device online", devPayload("online"), EventDeviceOnline},
		{"device offline", devPayload("offline"), EventDeviceOffline},
		{"device create", devPayload("create"), EventDeviceSeenNew},
		{"device ip_change", devPayload("ip_change"), EventDeviceIPChange},
		{"device update", devPayload("update"), EventDeviceUpdated},
		{"device empty reason", devPayload(""), ""},
		{"device deleted", notify.Event{Type: notify.EventDevice, Payload: map[string]any{"deleted_id": int64(7)}}, ""},
		{"new_device notification", notify.Event{Type: notify.EventNotification, Payload: map[string]any{
			"id": int64(1), "kind": "new_device", "title": "发现新设备", "body": "192.168.1.41 · aa:bb:cc:dd:ee:08", "device_id": int64(8),
		}}, EventDeviceSeenNew},
		{"public_ip notification", notify.Event{Type: notify.EventNotification, Payload: map[string]any{
			"id": int64(2), "kind": "public_ip", "title": "公网 IP 已变化", "body": "1.1.1.1 → 2.2.2.2",
		}}, ""},
		{"notification read ack", notify.Event{Type: notify.EventNotification, Payload: map[string]any{"read_id": int64(1)}}, ""},
		{"public_ip SSE", notify.Event{Type: notify.EventPublicIP, Payload: map[string]any{"ip": "2.2.2.2", "prev_ip": "1.1.1.1", "changed_at": int64(5)}}, EventPublicIPChanged},
		{"upnp created", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "created"}}, EventUPnPCreated},
		{"upnp overwritten", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "overwritten"}}, EventUPnPCreated},
		{"upnp updated", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "updated"}}, EventUPnPUpdated},
		{"upnp deleted", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "deleted"}}, EventUPnPDeleted},
		{"upnp rebuilt", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "rebuilt"}}, EventUPnPRebuilt},
		{"upnp degraded", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "degraded"}}, EventUPnPDegraded},
		{"upnp unknown", notify.Event{Type: notify.EventUPnP, Payload: map[string]any{"action": "weird"}}, ""},
		{"security ip_conflict", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "ip_conflict", "ip": "192.168.1.89"}}, "security.ip_conflict"},
		{"security gateway", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "gateway_mac_changed"}}, "security.gateway_mac_changed"},
		{"security rogue", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "rogue_router"}}, "security.rogue_router"},
		{"security arp_anomaly", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "arp_anomaly"}}, "security.arp_anomaly"},
		{"security multi_ip", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "multi_ip"}}, "security.multi_ip"},
		{"security accepted_gateway", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "accepted_gateway"}}, ""},
		{"security exposure changed", notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "exposure_risk_changed", "prev_risk": "low", "risk": "medium"}}, EventExposureRiskChanged},
		{"health gate down", notify.Event{Type: notify.EventNotification, Payload: map[string]any{
			"kind": "health", "title": "网关 192.168.1.1 无法连通", "body": "连续 3 轮",
		}}, EventHealthGatewayDown},
		{"health gate recovered", notify.Event{Type: notify.EventNotification, Payload: map[string]any{
			"kind": "health", "title": "网关 192.168.1.1 已恢复", "body": "恢复",
		}}, EventHealthGatewayUp},
		{"scan running", notify.Event{Type: notify.EventScan, Payload: map[string]any{"running": true, "phase": "neighbor"}}, ""},
		{"scan phase progress", notify.Event{Type: notify.EventScan, Payload: map[string]any{"running": false, "phase": "arp"}}, ""},
		{"scan completed", notify.Event{Type: notify.EventScan, Payload: map[string]any{"running": false, "phase": "done", "found": 12, "new": 1}}, EventScanCompleted},
		{"metrics not mapped", notify.Event{Type: notify.EventMetrics, Payload: map[string]any{"kind": "dns"}}, ""},
		{"heartbeat not mapped", notify.Event{Type: notify.EventHeartbeat}, ""},
	}
	for _, tc := range cases {
		got := MapEvent(tc.ev)
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: got %+v, want none", tc.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Event != tc.want {
			t.Errorf("%s: got %+v, want %s", tc.name, got, tc.want)
			continue
		}
		if tc.want == EventDeviceOnline {
			if got[0].Device == nil {
				t.Errorf("device.online missing device object")
			}
			data, _ := got[0].Data.(map[string]any)
			if data["mac"] != "aa:bb:cc:dd:ee:07" || data["ip"] != "192.168.1.36" {
				t.Errorf("device.online data = %+v", data)
			}
		}
	}
}

func TestServiceStartDeliversAsyncAndSigns(t *testing.T) {
	rec := &recorder{}
	ts := httptest.NewServer(rec.handler(200))
	defer ts.Close()
	e := newHookEnv(t, nil)
	const secret = "s3cr3t"
	e.addHook(t, "HA", ts.URL+"/api/webhook/lantern", secret, []string{"device.online", "device.*"})
	e.addHook(t, "Other", ts.URL+"/other", "", []string{"public_ip.changed"})
	if err := e.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	dev := map[string]any{"id": int64(7), "mac": "aa:bb:cc:dd:ee:07", "ip": "192.168.1.36"}
	e.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: map[string]any{
		"id": int64(7), "online": true, "device": dev, "reason": "online",
	}, At: 1700000000})
	if !waitFor(t, 3*time.Second, func() bool { return rec.count() == 1 }) {
		t.Fatalf("webhook not delivered, count=%d", rec.count())
	}
	// Non-matching event for hook 2; only hook 1 receives device.online.
	got := rec.last()
	if got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("content-type = %q", got.Header.Get("Content-Type"))
	}
	if got.Header.Get("User-Agent") != "LANtern/test-1.0" {
		t.Errorf("user-agent = %q", got.Header.Get("User-Agent"))
	}
	if got.Header.Get("X-Lantern-Event") != "device.online" {
		t.Errorf("event header = %q", got.Header.Get("X-Lantern-Event"))
	}
	deliveryID := got.Header.Get("X-Lantern-Delivery")
	if !strings.HasPrefix(deliveryID, "d-") || deliveryID == "" {
		t.Errorf("delivery header = %q", deliveryID)
	}
	// HMAC signature verifies with the secret.
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(got.Body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if sig := got.Header.Get("X-Lantern-Signature"); sig != wantSig {
		t.Errorf("signature = %q, want %q", sig, wantSig)
	}
	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	if body["event"] != "device.online" || body["id"] != deliveryID || body["at"].(float64) != 1700000000 {
		t.Errorf("body = %v", body)
	}
	if body["device"] == nil {
		t.Errorf("body missing device: %v", body)
	}
	data, _ := body["data"].(map[string]any)
	if data["mac"] != "aa:bb:cc:dd:ee:07" || data["reason"] != "online" {
		t.Errorf("body data = %v", data)
	}

	// A matching event for the second hook: no signature header (no secret).
	e.center.Broadcast(notify.Event{Type: notify.EventPublicIP, Payload: map[string]any{"ip": "2.2.2.2", "prev_ip": "1.1.1.1"}})
	if !waitFor(t, 3*time.Second, func() bool { return rec.count() == 2 }) {
		t.Fatalf("second hook not delivered")
	}
	// Drain whichever arrived last is hook2 (public_ip.changed).
	if last := rec.last(); last.Header.Get("X-Lantern-Event") == EventPublicIPChanged {
		if last.Header.Get("X-Lantern-Signature") != "" {
			t.Errorf("unexpected signature without secret")
		}
	}
	// Delivery rows and webhook status updated.
	hooks, _ := e.st.ListWebhooks(context.Background())
	for _, h := range hooks {
		if h.LastStatus != 200 || h.LastError != "" || h.LastDeliveryAt == 0 || h.FailCount != 0 {
			if h.Name == "Other" {
				continue // may not have been processed yet
			}
			t.Errorf("webhook state = %+v", h)
		}
	}
	ds, _ := e.st.ListWebhookDeliveries(context.Background(), hooks[0].ID, 10)
	if len(ds) != 1 || !ds[0].OK || ds[0].Event != EventDeviceOnline || ds[0].Status != 200 {
		t.Errorf("deliveries = %+v", ds)
	}
}

func TestSubscriptionMatching(t *testing.T) {
	rec := &recorder{}
	ts := httptest.NewServer(rec.handler(200))
	defer ts.Close()
	e := newHookEnv(t, nil)
	e.addHook(t, "all", ts.URL+"/all", "", []string{"*"})
	e.addHook(t, "empty", ts.URL+"/empty", "", nil)
	e.addHook(t, "specific", ts.URL+"/spec", "", []string{"security.ip_conflict"})
	e.addHook(t, "disabled", ts.URL+"/off", "", []string{"*"})
	emptyBool := false
	_ = emptyBool
	// Disable the 4th hook.
	hooks, _ := e.st.ListWebhooks(context.Background())
	off := hooks[3]
	off.Enabled = false
	if _, err := e.st.UpdateWebhook(context.Background(), off); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.center.Broadcast(notify.Event{Type: notify.EventSecurity, Payload: map[string]any{"kind": "ip_conflict", "ip": "192.168.1.89"}})
	if !waitFor(t, 3*time.Second, func() bool { return rec.count() == 3 }) {
		t.Fatalf("deliveries = %d, want 3 (all + empty + specific)", rec.count())
	}
	time.Sleep(100 * time.Millisecond)
	if rec.count() != 3 {
		t.Errorf("disabled hook or extra delivery: count=%d", rec.count())
	}
}

func TestRetryBackoffAndFailureStatuses(t *testing.T) {
	var attempts atomic.Int32
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		n := attempts.Add(1)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, capturedReq{Header: r.Header.Clone(), Body: body})
		rec.mu.Unlock()
		if n < 3 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	// Short retry delays so the test is fast: 20ms, 40ms.
	e := newHookEnv(t, func(o *Options) {
		o.DisableRetries = false
		o.RetryDelays = []time.Duration{20 * time.Millisecond, 40 * time.Millisecond}
	})
	h := e.addHook(t, "retry", srv.URL, "", []string{"*"})
	if err := e.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.center.Broadcast(notify.Event{Type: notify.EventScan, Payload: map[string]any{"running": false, "phase": "done"}})
	if !waitFor(t, 3*time.Second, func() bool { return attempts.Load() == 3 }) {
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}
	// Same delivery id across retries.
	ids := map[string]bool{}
	for _, r := range rec.reqs {
		ids[r.Header.Get("X-Lantern-Delivery")] = true
	}
	if len(ids) != 1 {
		t.Errorf("delivery ids across retries = %v", ids)
	}
	if !waitFor(t, 2*time.Second, func() bool {
		w, _ := e.st.GetWebhook(context.Background(), h.ID)
		return w.LastStatus == 200 && w.FailCount == 0 && w.LastError == ""
	}) {
		w, _ := e.st.GetWebhook(context.Background(), h.ID)
		t.Errorf("webhook not recovered after retry: %+v", w)
	}
	ds, _ := e.st.ListWebhookDeliveries(context.Background(), h.ID, 10)
	if len(ds) != 3 {
		t.Fatalf("delivery rows = %d, want 3", len(ds))
	}
	// Newest first: attempt 3 ok, attempt 1/2 failed 500.
	if ds[0].Attempt != 3 || !ds[0].OK || ds[1].Attempt != 2 || ds[1].OK || ds[1].Status != 500 {
		t.Errorf("delivery rows = %+v", ds)
	}
}

func TestRetryExhaustionRecordsFailure(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(502)
	}))
	defer srv.Close()
	e := newHookEnv(t, func(o *Options) {
		o.DisableRetries = false
		o.RetryDelays = []time.Duration{10 * time.Millisecond}
	})
	h := e.addHook(t, "failing", srv.URL, "", []string{"*"})
	if err := e.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.center.Broadcast(notify.Event{Type: notify.EventScan, Payload: map[string]any{"running": false, "phase": "done"}})
	if !waitFor(t, 3*time.Second, func() bool { return attempts.Load() == 2 }) {
		t.Fatalf("attempts = %d, want 2 (1 initial + 1 retry)", attempts.Load())
	}
	if !waitFor(t, 2*time.Second, func() bool {
		w, _ := e.st.GetWebhook(context.Background(), h.ID)
		return w.FailCount == 2 && w.LastStatus == 502 && strings.Contains(w.LastError, "502") && w.NextRetryAt == 0
	}) {
		w, _ := e.st.GetWebhook(context.Background(), h.ID)
		t.Errorf("webhook state after exhaustion = %+v", w)
	}
}

func TestSendStatusHandling(t *testing.T) {
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantOK     bool
		wantStatus int
		wantErr    string
	}{
		{"200 ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }, true, 200, ""},
		{"204 ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }, true, 204, ""},
		{"400 fail", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }, false, 400, "HTTP 400"},
		{"500 fail", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, false, 500, "HTTP 500"},
		{"302 not followed", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
			w.WriteHeader(302)
		}, false, 302, "Location: http://127.0.0.1:1/elsewhere"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			e := newHookEnv(t, nil)
			w := store.Webhook{Name: "x", URL: srv.URL, Enabled: true}
			res := e.svc.send(context.Background(), w, DeliveryBody{ID: "d-1", Event: EventTest}, "d-1", EventTest)
			if res.ok != tc.wantOK || res.status != tc.wantStatus {
				t.Errorf("res = %+v", res)
			}
			if tc.wantErr == "" {
				if res.err != "" {
					t.Errorf("unexpected err %q", res.err)
				}
			} else if !strings.Contains(res.err, tc.wantErr) {
				t.Errorf("err = %q, want contains %q", res.err, tc.wantErr)
			}
		})
	}
}

func TestSendTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	defer func() { close(block); srv.Close() }()
	e := newHookEnv(t, func(o *Options) { o.Timeout = 100 * time.Millisecond })
	start := time.Now()
	res := e.svc.send(context.Background(), store.Webhook{Name: "x", URL: srv.URL}, DeliveryBody{ID: "d-1", Event: EventTest}, "d-1", EventTest)
	if res.ok || res.err == "" || !strings.Contains(res.err, "timeout") {
		t.Errorf("timeout res = %+v", res)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("send took too long: %s", time.Since(start))
	}
}

func TestQueueDoesNotBlockWhenFull(t *testing.T) {
	e := newHookEnv(t, func(o *Options) { o.QueueSize = 1 })
	// Fill the queue without starting workers.
	e.svc.enqueue(job{webhookID: 1, deliveryID: "d-1", event: EventTest, attempt: 1})
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			e.svc.enqueue(job{webhookID: 1, deliveryID: "d-x", event: EventTest, attempt: 1})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("enqueue blocked on a full queue")
	}
	if e.svc.Dropped() != 10 {
		t.Errorf("dropped = %d, want 10", e.svc.Dropped())
	}
}

func TestSign(t *testing.T) {
	if Sign("", []byte("x")) != "" {
		t.Error("empty secret must not sign")
	}
	body := []byte(`{"id":"d-1","event":"test"}`)
	got := Sign("secret", body)
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got != want || !strings.HasPrefix(got, "sha256=") {
		t.Errorf("Sign = %q, want %q", got, want)
	}
}

func TestValidateURLAndEvents(t *testing.T) {
	for _, bad := range []string{"", "ftp://x/y", "file:///etc/passwd", "javascript:alert(1)", "http://", "not a url", "gopher://host:70/"} {
		if _, err := ValidateURL(bad); err == nil {
			t.Errorf("ValidateURL(%q) should fail", bad)
		}
	}
	for _, good := range []string{"http://192.168.1.18:8123/api/webhook/x", "https://hooks.example.com/a?b=c", "http://localhost:9000/", "http://[::1]:9000/x"} {
		if _, err := ValidateURL(good); err != nil {
			t.Errorf("ValidateURL(%q) failed: %v", good, err)
		}
	}
	if evs, err := ValidateEvents([]string{"*"}); err != nil || len(evs) != 1 {
		t.Errorf("events * = %v err=%v", evs, err)
	}
	if evs, err := ValidateEvents(nil); err != nil || len(evs) != 0 {
		t.Errorf("events empty = %v err=%v", evs, err)
	}
	if _, err := ValidateEvents([]string{"device.online", "bogus.event"}); err == nil {
		t.Error("unknown event should fail")
	}
	if evs, _ := ValidateEvents([]string{"device.online", "device.online", "security.ip_conflict"}); len(evs) != 2 {
		t.Errorf("dedup events = %v", evs)
	}
	// Catalog covers every constant and is non-empty.
	cat := Catalog()
	if len(cat) < 15 {
		t.Errorf("catalog too short: %d", len(cat))
	}
	for _, c := range cat {
		if c.Description == "" || !catalogSet[c.Event] {
			t.Errorf("catalog entry = %+v", c)
		}
	}
}

func TestCRUDValidationAndSecretHandling(t *testing.T) {
	e := newHookEnv(t, nil)
	ctx := context.Background()
	enabled := false
	v, err := e.svc.Create(ctx, CreateInput{Name: " HA ", URL: " http://192.168.1.18:8123/hook ", Secret: "topsecret", Events: []string{"device.online", "*"}, Enabled: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "HA" || v.URL != "http://192.168.1.18:8123/hook" || v.Enabled || !v.HasSecret {
		t.Errorf("created = %+v", v)
	}
	if v.Events[0] != "*" || len(v.Events) != 2 {
		t.Errorf("events = %v", v.Events)
	}
	// Secret never appears in JSON view.
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "topsecret") || strings.Contains(string(b), `"secret"`) {
		t.Errorf("view leaks secret: %s", b)
	}
	// Validation errors.
	if _, err := e.svc.Create(ctx, CreateInput{Name: "", URL: "http://x/"}); err == nil {
		t.Error("empty name should fail")
	} else {
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("err type = %T", err)
		}
	}
	if _, err := e.svc.Create(ctx, CreateInput{Name: "x", URL: "ftp://x/"}); err == nil {
		t.Error("ftp url should fail")
	}
	if _, err := e.svc.Create(ctx, CreateInput{Name: "x", URL: "http://x/", Events: []string{"nope"}}); err == nil {
		t.Error("unknown event should fail")
	}
	// Partial update: absent secret keeps it, empty string clears it.
	newName := "HA2"
	updated, err := e.svc.Update(ctx, v.ID, Patch{Name: &newName})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "HA2" || !updated.HasSecret || updated.URL != v.URL || updated.Events[0] != "*" {
		t.Errorf("update name = %+v", updated)
	}
	stored, _ := e.st.GetWebhook(ctx, v.ID)
	if stored.Secret != "topsecret" {
		t.Errorf("secret changed on name update: %q", stored.Secret)
	}
	empty := ""
	updated, err = e.svc.Update(ctx, v.ID, Patch{Secret: &empty})
	if err != nil || updated.HasSecret {
		t.Errorf("clear secret = %+v err=%v", updated, err)
	}
	en := true
	toggle := []string{"test"}
	updated, err = e.svc.Update(ctx, v.ID, Patch{Enabled: &en, Events: &toggle})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Enabled || len(updated.Events) != 1 || updated.Events[0] != "test" {
		t.Errorf("update enabled/events = %+v", updated)
	}
	// Limit: 20 webhooks max.
	for i := 1; i < MaxWebhooks; i++ {
		if _, err := e.svc.Create(ctx, CreateInput{Name: "h", URL: "http://127.0.0.1:9/"}); err != nil {
			t.Fatalf("create #%d: %v", i, err)
		}
	}
	if _, err := e.svc.Create(ctx, CreateInput{Name: "one-too-many", URL: "http://127.0.0.1:9/"}); !errors.Is(err, ErrLimitReached) {
		t.Errorf("21st create err = %v, want ErrLimitReached", err)
	}
	if err := e.svc.Delete(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(ctx, v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("get deleted = %v", err)
	}
	if _, err := e.svc.Update(ctx, 99999, Patch{Name: &newName}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update missing = %v", err)
	}
}

func TestTestEndpoint(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec.handler(200))
	defer srv.Close()
	e := newHookEnv(t, nil)
	h := e.addHook(t, "x", srv.URL, "sekret", []string{"*"})
	res, err := e.svc.Test(context.Background(), h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Status != 200 || res.Error != "" || res.DurationMS < 0 {
		t.Errorf("test result = %+v", res)
	}
	got := rec.last()
	if got.Header.Get("X-Lantern-Event") != EventTest {
		t.Errorf("event header = %q", got.Header.Get("X-Lantern-Event"))
	}
	mac := hmac.New(sha256.New, []byte("sekret"))
	mac.Write(got.Body)
	if got.Header.Get("X-Lantern-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("test signature mismatch")
	}
	var body map[string]any
	_ = json.Unmarshal(got.Body, &body)
	data, _ := body["data"].(map[string]any)
	if body["event"] != EventTest || data["message"] == nil || data["at"] == nil {
		t.Errorf("test body = %v", body)
	}
	// State updated.
	w, _ := e.st.GetWebhook(context.Background(), h.ID)
	if w.LastStatus != 200 || w.LastDeliveryAt == 0 || w.LastError != "" {
		t.Errorf("webhook after test = %+v", w)
	}
	// Failure path: non-2xx → ok=false with error.
	fail := httptest.NewServer(rec.handler(500))
	defer fail.Close()
	h2 := e.addHook(t, "f", fail.URL, "", nil)
	res, err = e.svc.Test(context.Background(), h2.ID)
	if err != nil || res.OK || res.Status != 500 || !strings.Contains(res.Error, "500") {
		t.Errorf("failing test = %+v err=%v", res, err)
	}
	if _, err := e.svc.Test(context.Background(), 99999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("test missing = %v", err)
	}
	// Deliveries list includes the test attempts.
	ds, _ := e.svc.Deliveries(context.Background(), h.ID, 10)
	if len(ds) != 1 || ds[0].Event != EventTest || !ds[0].OK {
		t.Errorf("deliveries = %+v", ds)
	}
}
