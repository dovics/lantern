package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestSSHConnectionsCRUDAndHostFollowing(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	// A LAN device in the store to associate with.
	dev, err := a.st.UpsertDevice(t.Context(), scanner.Device{
		MAC: "aa:bb:cc:00:00:21", IP: "192.168.1.65", Hostname: "nas", Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create tied to a device with empty host (follow) and a saved password.
	resp := a.do(c, "POST", "/api/ssh/connections", map[string]any{
		"device_id": dev.ID, "username": "root", "password": "secret", "default_dir": "/data/",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	created := readJSONBody(t, resp)
	id := int64(created["id"].(float64))
	if created["name"] != "nas" {
		t.Errorf("default name = %v, want device hostname nas", created["name"])
	}
	if created["host"] != "" || created["resolved_host"] != "192.168.1.65" || created["effective_host"] != "192.168.1.65" {
		t.Errorf("host follow fields: host=%v resolved=%v effective=%v", created["host"], created["resolved_host"], created["effective_host"])
	}
	if created["has_secret"] != true || created["secret_hint"] != "password" {
		t.Errorf("secret fields: has=%v hint=%v", created["has_secret"], created["secret_hint"])
	}
	if _, leaked := created["secret"]; leaked {
		t.Error("response must never include secret")
	}
	devView, _ := created["device"].(map[string]any)
	if devView == nil || devView["name"] != "nas" || devView["ip"] != "192.168.1.65" || devView["online"] != true {
		t.Errorf("device ref = %v", created["device"])
	}
	if created["default_dir"] != "/data" {
		t.Errorf("default_dir cleaned = %v", created["default_dir"])
	}
	if created["port"].(float64) != 22 || created["terminal_type"] != "xterm-256color" {
		t.Errorf("defaults: port=%v term=%v", created["port"], created["terminal_type"])
	}

	// Device IP changes -> resolved/effective host follow it.
	if _, _, err := a.st.RecordIP(t.Context(), dev.ID, "192.168.1.128", 0); err != nil {
		t.Fatal(err)
	}
	resp = a.do(c, "GET", "/api/ssh/connections/"+itoa(id), nil, false)
	got := readJSONBody(t, resp)
	if got["resolved_host"] != "192.168.1.128" || got["effective_host"] != "192.168.1.128" {
		t.Errorf("follow after IP change: %v / %v", got["resolved_host"], got["effective_host"])
	}

	// Manual host override -> effective = host; clear host restores follow.
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"host": "10.0.0.5"}, true)
	upd := readJSONBody(t, resp)
	if upd["effective_host"] != "10.0.0.5" || upd["resolved_host"] != "192.168.1.128" || upd["name"] != "nas" {
		t.Errorf("override = %v", upd)
	}
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"host": ""}, true)
	upd = readJSONBody(t, resp)
	if upd["effective_host"] != "192.168.1.128" {
		t.Errorf("restore follow = %v", upd["effective_host"])
	}

	// Partial update: absent fields unchanged.
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"note": "机房"}, true)
	upd = readJSONBody(t, resp)
	if upd["note"] != "机房" || upd["username"] != "root" || upd["has_secret"] != true || upd["default_dir"] != "/data" {
		t.Errorf("partial update = %v", upd)
	}
	// clear_secret wipes the secret.
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"clear_secret": true}, true)
	upd = readJSONBody(t, resp)
	if upd["has_secret"] != false || upd["secret_hint"] != "" {
		t.Errorf("clear secret = %v", upd)
	}
	// Invalid private key -> 400 Chinese error.
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"private_key": "garbage"}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid key = %d, want 400", resp.StatusCode)
	}
	if body := readBodyString(resp); !strings.Contains(body, "私钥格式无法识别") {
		t.Errorf("invalid key body = %s", body)
	}
	// Invalid port / auth_type / missing host+device -> 400.
	if resp := a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"port": 70000}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad port = %d", resp.StatusCode)
	}
	if resp := a.do(c, "POST", "/api/ssh/connections", map[string]any{"host": "1.2.3.4", "auth_type": "magic"}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad auth_type = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := a.do(c, "POST", "/api/ssh/connections", map[string]any{}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no host/device = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	// Unknown device -> 400.
	if resp := a.do(c, "POST", "/api/ssh/connections", map[string]any{"device_id": 9999}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown device = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Create a second connection with arbitrary host.
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{"host": "198.51.100.7", "port": 2222, "username": "admin"}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create second = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	second := readJSONBody(t, resp)
	id2 := int64(second["id"].(float64))
	if second["name"] != "198.51.100.7" || second["effective_host"] != "198.51.100.7" || second["resolved_host"] != "" || second["has_secret"] != false {
		t.Errorf("second = %v", second)
	}

	// List.
	resp = a.do(c, "GET", "/api/ssh/connections", nil, false)
	list := readJSONBody(t, resp)
	conns := list["connections"].([]any)
	if len(conns) != 2 || list["count"].(float64) != 2 {
		t.Errorf("list = %v", list)
	}

	// Device delete -> connection kept, device_id null, host unchanged.
	if resp := a.do(c, "DELETE", "/api/devices/"+itoa(dev.ID), nil, true); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete device = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	resp = a.do(c, "GET", "/api/ssh/connections/"+itoa(id), nil, false)
	after := readJSONBody(t, resp)
	if after["device_id"] != nil || after["device"] != nil {
		t.Errorf("device should be detached: %v", after)
	}

	// Delete connections.
	if resp := a.do(c, "DELETE", "/api/ssh/connections/"+itoa(id), nil, true); resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := a.do(c, "GET", "/api/ssh/connections/"+itoa(id), nil, false); resp.StatusCode != http.StatusNotFound {
		t.Errorf("get deleted = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := a.do(c, "DELETE", "/api/ssh/connections/"+itoa(id2), nil, true); resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete2 = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func TestSSHTestAndHostKeyFlow(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")
	id := a.createTestConnection(c, sh, "box", "sshpass")

	// Unknown host key: /test reports 409 untrusted with fingerprint, does not write.
	resp := a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("test untrusted = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	body := readJSONBody(t, resp)
	if body["code"] != "host_key_untrusted" || body["host_key_fingerprint"] != sh.Fingerprint() || body["host_key_algo"] == "" {
		t.Errorf("untrusted body = %v", body)
	}
	// Still untrusted in the store.
	conn, _ := a.st.GetSSHConnection(t.Context(), id)
	if conn.HostKeyFingerprint != "" {
		t.Error("/test must not persist host key")
	}

	// Host-key accept with a wrong fingerprint -> 409.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/host-key",
		map[string]any{"accept": true, "fingerprint": "SHA256:wrong"}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("accept wrong fp = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
	// accept:false -> 400.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/host-key",
		map[string]any{"accept": false, "fingerprint": sh.Fingerprint()}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("accept false = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Accept the real fingerprint -> stored.
	a.trustConnectionHostKey(c, id, sh.Fingerprint())
	conn, _ = a.st.GetSSHConnection(t.Context(), id)
	if conn.HostKeyFingerprint != sh.Fingerprint() || conn.HostKeyAlgo == "" {
		t.Errorf("stored fp = %q algo=%q", conn.HostKeyFingerprint, conn.HostKeyAlgo)
	}

	// /test now succeeds with latency/version/host_key_new=false.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test trusted = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out := readJSONBody(t, resp)
	if out["ok"] != true || out["server_version"] == "" || out["latency_ms"] == nil || out["host_key_new"] != false {
		t.Errorf("test result = %v", out)
	}

	// Host key rotates -> mismatch 409 (trust_host_key cannot bypass).
	sh.RotateHostKey()
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{"trust_host_key": true}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("test mismatch = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	body = readJSONBody(t, resp)
	if body["code"] != "host_key_mismatch" || body["host_key_fingerprint"] != sh.Fingerprint() {
		t.Errorf("mismatch body = %v", body)
	}
	// accept new fingerprint then test succeeds.
	a.trustConnectionHostKey(c, id, sh.Fingerprint())
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{}, true)
	if o := readJSONBody(t, resp); o["ok"] != true {
		t.Errorf("after accept mismatch = %v", o)
	}

	// Wrong password -> ok:false with friendly error (HTTP 200).
	idBad := a.createTestConnection(c, sh, "bad", "wrongpass")
	a.trustConnectionHostKey(c, idBad, sh.Fingerprint())
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(idBad)+"/test", map[string]any{}, true)
	o := readJSONBody(t, resp)
	if o["ok"] != false || !strings.Contains(o["error"].(string), "认证失败") {
		t.Errorf("wrong password test = %d %v", resp.StatusCode, o)
	}

	// Connection with no saved secret + one-shot password in the body.
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{
		"name": "temp", "host": mustHost(t, sh), "port": mustPort(t, sh), "username": "u",
	}, true)
	created := readJSONBody(t, resp)
	tid := int64(created["id"].(float64))
	a.trustConnectionHostKey(c, tid, sh.Fingerprint())
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(tid)+"/test", map[string]any{"password": "sshpass"}, true)
	if o := readJSONBody(t, resp); o["ok"] != true {
		t.Errorf("temp cred test = %v", o)
	}
	// Without any credential -> 400.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(tid)+"/test", map[string]any{}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no credential test = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	// Unknown connection -> 404.
	if resp := a.do(c, "POST", "/api/ssh/connections/9999/test", map[string]any{}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing conn test = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}

func mustHost(t *testing.T, sh *testSSHServer) string {
	t.Helper()
	h, _ := sh.Addr()
	return h
}

func mustPort(t *testing.T, sh *testSSHServer) int {
	t.Helper()
	_, p := sh.Addr()
	return p
}

// jsonString helper.
func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
