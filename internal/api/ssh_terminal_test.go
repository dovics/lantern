package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// sessionCookieFor builds a Cookie header value from the client jar.
func sessionCookieFor(t *testing.T, a *authTestServer, c *http.Client) string {
	t.Helper()
	u, err := url.Parse(a.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == SessionCookieName {
			return SessionCookieName + "=" + ck.Value
		}
	}
	t.Fatal("session cookie not found in jar")
	return ""
}

// wsURL converts the httptest http URL to ws://.
func wsURL(a *authTestServer, path string) string {
	return "ws" + strings.TrimPrefix(a.ts.URL, "http") + path
}

func TestTerminalPrepareFlow(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")
	id := a.createTestConnection(c, sh, "box", "sshpass")

	// Untrusted host key -> 409 host_key_untrusted (no token).
	resp := a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/terminal/prepare", map[string]any{"cols": 100, "rows": 30}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("prepare untrusted = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	body := readJSONBody(t, resp)
	if body["code"] != "host_key_untrusted" || body["host_key_fingerprint"] != sh.Fingerprint() {
		t.Errorf("untrusted body = %v", body)
	}
	// trust_host_key:true accepts and persists the new fingerprint and returns token.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/terminal/prepare",
		map[string]any{"cols": 100, "rows": 30, "trust_host_key": true}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prepare trust = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out := readJSONBody(t, resp)
	token, _ := out["connect_token"].(string)
	if token == "" || out["expires_in"].(float64) != 60 || out["host"] != mustHost(t, sh) || int(out["port"].(float64)) != mustPort(t, sh) || out["username"] != "u" {
		t.Errorf("prepare response = %v", out)
	}
	// Fingerprint persisted.
	conn, _ := a.st.GetSSHConnection(t.Context(), id)
	if conn.HostKeyFingerprint != sh.Fingerprint() {
		t.Errorf("fingerprint not persisted: %q", conn.HostKeyFingerprint)
	}

	// Missing connection -> 404; unknown id path -> 400.
	if resp := a.do(c, "POST", "/api/ssh/connections/9999/terminal/prepare", map[string]any{}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing conn prepare = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Host key rotates -> mismatch 409 even with trust_host_key.
	sh.RotateHostKey()
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/terminal/prepare",
		map[string]any{"trust_host_key": true}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("prepare mismatch = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	body = readJSONBody(t, resp)
	if body["code"] != "host_key_mismatch" {
		t.Errorf("mismatch body = %v", body)
	}
	a.trustConnectionHostKey(c, id, sh.Fingerprint())

	// Concurrency limit 8 -> 429.
	a.srv.termMu.Lock()
	a.srv.termActive = MaxConcurrentTerminals
	a.srv.termMu.Unlock()
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/terminal/prepare", map[string]any{}, true)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("prepare at capacity = %d, want 429", resp.StatusCode)
	}
	resp.Body.Close()
	a.srv.termMu.Lock()
	a.srv.termActive = 0
	a.srv.termMu.Unlock()

	// Temporary credential: connection without saved secret.
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{
		"name": "temp", "host": mustHost(t, sh), "port": mustPort(t, sh), "username": "u",
	}, true)
	created := readJSONBody(t, resp)
	tid := int64(created["id"].(float64))
	a.trustConnectionHostKey(c, tid, sh.Fingerprint())
	// No credential -> 400.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(tid)+"/terminal/prepare", map[string]any{}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("prepare no cred = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	// Invalid key -> 400.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(tid)+"/terminal/prepare",
		map[string]any{"private_key": "not-a-key"}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("prepare bad key = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	// One-shot password -> 200 with token.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(tid)+"/terminal/prepare",
		map[string]any{"password": "sshpass"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prepare temp cred = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out = readJSONBody(t, resp)
	if out["connect_token"] == "" {
		t.Error("temp cred prepare missing token")
	}
}

func TestTerminalWebSocketEchoResizeExit(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")
	id := a.createTestConnection(c, sh, "box", "sshpass")
	// Trust the key on first prepare.
	resp := a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/terminal/prepare",
		map[string]any{"cols": 100, "rows": 30, "trust_host_key": true}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prepare = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	tok := readJSONBody(t, resp)["connect_token"].(string)

	// Invalid token -> 401 before upgrade.
	header := http.Header{}
	header.Set("Cookie", sessionCookieFor(t, a, c))
	_, wsResp, err := websocket.DefaultDialer.Dial(wsURL(a, "/api/ssh/connections/"+itoa(id)+"/terminal?token=bogus"), header)
	if err == nil || wsResp == nil || wsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bogus token dial = %v resp=%v", err, wsResp)
	}
	// Token bound to another connection id -> 401.
	_, wsResp, err = websocket.DefaultDialer.Dial(wsURL(a, "/api/ssh/connections/999/terminal?token="+url.QueryEscape(tok)), header)
	if err == nil || wsResp == nil || wsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong conn token dial = %v resp=%v", err, wsResp)
	}
	// Cross-origin -> 403.
	badHeader := http.Header{}
	badHeader.Set("Cookie", header.Get("Cookie"))
	badHeader.Set("Origin", "http://evil.example")
	_, wsResp, err = websocket.DefaultDialer.Dial(wsURL(a, "/api/ssh/connections/"+itoa(id)+"/terminal?token="+url.QueryEscape(tok)), badHeader)
	if err == nil || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin dial = %v resp=%v", err, wsResp)
	}

	dial := func() *websocket.Conn {
		h := http.Header{}
		h.Set("Cookie", header.Get("Cookie"))
		h.Set("Origin", a.ts.URL)
		ws, _, derr := websocket.DefaultDialer.Dial(wsURL(a, "/api/ssh/connections/"+itoa(id)+"/terminal?token="+url.QueryEscape(tok)+"&cols=100&rows=30"), h)
		if derr != nil {
			t.Fatalf("dial ws: %v", derr)
		}
		return ws
	}

	// First connection: ready -> data(welcome) -> echo -> resize -> exit.
	ws := dial()
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	readMsg := func() wsServerMsg {
		var m wsServerMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatalf("read ws msg: %v", err)
		}
		return m
	}
	first := readMsg()
	if first.Type != "ready" {
		t.Fatalf("first message = %+v, want ready", first)
	}
	// Collect data until we see "welcome".
	var output []byte
	for !strings.Contains(string(output), "welcome") {
		m := readMsg()
		if m.Type != "data" {
			t.Fatalf("expected data frame, got %+v", m)
		}
		raw, _ := base64.StdEncoding.DecodeString(m.Data)
		output = append(output, raw...)
	}
	// Send input data (base64) and expect the echo.
	writeJSON := func(v any) {
		if err := ws.WriteJSON(v); err != nil {
			t.Fatalf("ws write: %v", err)
		}
	}
	writeJSON(map[string]any{"type": "resize", "cols": 132, "rows": 40})
	writeJSON(map[string]any{"type": "data", "data": base64.StdEncoding.EncodeToString([]byte("hello-terminal\n"))})
	output = nil
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(string(output), "hello-terminal") && time.Now().Before(deadline) {
		m := readMsg()
		if m.Type == "data" {
			raw, _ := base64.StdEncoding.DecodeString(m.Data)
			output = append(output, raw...)
		}
	}
	if !strings.Contains(string(output), "hello-terminal") {
		t.Fatalf("echo not received: %q", output)
	}
	// Exit the shell.
	writeJSON(map[string]any{"type": "data", "data": base64.StdEncoding.EncodeToString([]byte("exit\n"))})
	sawExit := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		var m wsServerMsg
		if err := ws.ReadJSON(&m); err != nil {
			break
		}
		if m.Type == "exit" {
			sawExit = true
			if m.Code != 0 {
				t.Errorf("exit code = %d, want 0", m.Code)
			}
			break
		}
	}
	if !sawExit {
		t.Fatal("did not receive exit frame")
	}
	_ = json.Valid
	ws.Close()

	// Token is reusable within 60s: a second WS connection succeeds, gets its
	// own SSH connection.
	ws2 := dial()
	defer ws2.Close()
	_ = ws2.SetReadDeadline(time.Now().Add(10 * time.Second))
	var m wsServerMsg
	if err := ws2.ReadJSON(&m); err != nil || m.Type != "ready" {
		t.Fatalf("second ws first msg = %+v err=%v", m, err)
	}
	_ = ws2.WriteJSON(map[string]any{"type": "close"})
	ws2.Close()

	// After a client "close", the server releases its slot (eventually).
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.srv.termMu.Lock()
		n := a.srv.termActive
		a.srv.termMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	a.srv.termMu.Lock()
	n := a.srv.termActive
	a.srv.termMu.Unlock()
	if n != 0 {
		t.Errorf("termActive after close = %d, want 0", n)
	}
}
