package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAuthStatusSetupLoginLogoutAndCookie(t *testing.T) {
	a := newAuthEnabledServer(t)
	anon := a.httpClient()

	// Fresh DB: status says setup required, unauthenticated, locked.
	resp := a.do(anon, "GET", "/api/auth/status", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	st := readJSONBody(t, resp)
	if st["setup_required"] != true || st["authenticated"] != false || st["unlocked"] != false {
		t.Fatalf("initial status = %v", st)
	}

	// Protected endpoints require login.
	for _, p := range []string{"/api/devices", "/api/system", "/api/ssh/connections", "/api/events", "/api/settings", "/api/notifications"} {
		resp := a.do(anon, "GET", p, nil, false)
		body := readBodyString(resp)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "未登录") {
			t.Errorf("GET %s anonymous = %d %s, want 401 未登录", p, resp.StatusCode, body)
		}
	}
	// /api/health stays public.
	if resp := a.do(anon, "GET", "/api/health", nil, false); resp.StatusCode != http.StatusOK {
		t.Errorf("health anonymous = %d, want 200", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Setup without CSRF is rejected (403).
	resp = a.do(anon, "POST", "/api/auth/setup", map[string]any{"password": "password123"}, false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("setup without csrf = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	// Short password -> 400.
	resp = a.do(anon, "POST", "/api/auth/setup", map[string]any{"password": "short"}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short password setup = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Setup succeeds, sets cookie, unlocks vault.
	c := a.httpClient()
	resp = a.do(c, "POST", "/api/auth/setup", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setup = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	var cookie *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == SessionCookieName {
			cookie = ck
		}
	}
	resp.Body.Close()
	if cookie == nil {
		t.Fatal("setup did not set session cookie")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.MaxAge <= 0 {
		t.Errorf("cookie attrs = %+v", cookie)
	}
	// Setup again -> 409.
	resp = a.do(anon, "POST", "/api/auth/setup", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("second setup = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()

	// Status with session: authenticated + unlocked, no setup.
	resp = a.do(c, "GET", "/api/auth/status", nil, false)
	st = readJSONBody(t, resp)
	if st["authenticated"] != true || st["unlocked"] != true || st["setup_required"] != false {
		t.Errorf("authed status = %v", st)
	}
	// Protected endpoint works with cookie, even without CSRF on GET.
	resp = a.do(c, "GET", "/api/devices", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("devices authed = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// POST without CSRF -> 403; with CSRF -> allowed (400/404 depending on body).
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{"host": "x"}, false)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST without csrf = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	resp = a.do(c, "POST", "/api/ssh/connections", map[string]any{"host": ""}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("POST with csrf = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Logout revokes session and locks the vault.
	resp = a.do(c, "POST", "/api/auth/logout", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d", resp.StatusCode)
	}
	var clear *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == SessionCookieName {
			clear = ck
		}
	}
	resp.Body.Close()
	if clear == nil || clear.MaxAge >= 0 {
		t.Errorf("logout cookie = %+v", clear)
	}
	if !a.vault.Locked() {
		t.Error("vault should lock when the last session logs out")
	}
	resp = a.do(c, "GET", "/api/devices", nil, false)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("devices after logout = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAuthLoginRateLimitAndWrongPassword(t *testing.T) {
	a := newAuthEnabledServer(t)
	a.setupAndLogin("password123")
	c := a.httpClient()
	// Wrong password 5 times -> 401 each.
	for i := 0; i < 5; i++ {
		resp := a.do(c, "POST", "/api/auth/login", map[string]any{"password": "nope"}, true)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong password #%d = %d, want 401", i+1, resp.StatusCode)
		}
		resp.Body.Close()
	}
	// 6th attempt -> 429 with Retry-After.
	resp := a.do(c, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th login = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("429 missing Retry-After")
	}
	resp.Body.Close()

	// Another server/client with a different IP isn't blocked; correct login works.
	a2 := newAuthEnabledServer(t)
	a2.setupAndLogin("password123")
	c2 := a2.httpClient()
	resp = a2.do(c2, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	st := readJSONBody(t, resp)
	if st["authenticated"] != true || st["unlocked"] != true {
		t.Errorf("login status = %v", st)
	}
	resp.Body.Close()

	// A failure followed by a success clears the counter.
	for i := 0; i < 4; i++ {
		resp = a2.do(c2, "POST", "/api/auth/login", map[string]any{"password": "bad"}, true)
		resp.Body.Close()
	}
	resp = a2.do(c2, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("success after 4 fails = %d", resp.StatusCode)
	}
	resp.Body.Close()
	for i := 0; i < 4; i++ {
		resp = a2.do(c2, "POST", "/api/auth/login", map[string]any{"password": "bad"}, true)
		resp.Body.Close()
	}
	resp = a2.do(c2, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("counter should have reset after success; status = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAuthLockedVault423AndUnlock(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")

	// Create connection with saved secret (vault is unlocked).
	id := a.createTestConnection(c, sh, "box", "sshpass")
	a.trustConnectionHostKey(c, id, sh.Fingerprint())

	// Simulate service restart: vault loses KEK, session cookie still valid.
	a.vault.Clear()
	// GET/PUT connections still work while locked.
	resp := a.do(c, "GET", "/api/ssh/connections/"+itoa(id), nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get connection while locked = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"note": "still editable"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put connection while locked = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	resp.Body.Close()
	// Saving a secret while locked -> 423.
	resp = a.do(c, "PUT", "/api/ssh/connections/"+itoa(id), map[string]any{"password": "new"}, true)
	if resp.StatusCode != http.StatusLocked {
		t.Fatalf("put secret while locked = %d, want 423", resp.StatusCode)
	}
	body := readJSONBody(t, resp)
	if body["code"] != "locked" {
		t.Errorf("423 body = %v", body)
	}

	// SSH operations return 423 with the locked code.
	lockedPaths := []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/ssh/connections/" + itoa(id) + "/test", map[string]any{}},
		{"POST", "/api/ssh/connections/" + itoa(id) + "/terminal/prepare", map[string]any{}},
		{"GET", "/api/ssh/connections/" + itoa(id) + "/fs?path=/", nil},
		{"GET", "/api/ssh/connections/" + itoa(id) + "/fs/stat?path=/", nil},
		{"POST", "/api/ssh/connections/" + itoa(id) + "/fs/mkdir", map[string]any{"path": "/x"}},
		{"GET", "/api/ssh/transfers", nil},
		{"POST", "/api/ssh/transfers", map[string]any{"src_connection_id": id, "dst_connection_id": id, "src_path": "/a", "dst_path": "/b"}},
	}
	for _, lp := range lockedPaths {
		resp := a.do(c, lp.method, lp.path, lp.body, lp.method != "GET")
		b := readJSONBody(t, resp)
		if resp.StatusCode != http.StatusLocked || b["code"] != "locked" {
			t.Errorf("%s %s while locked = %d %v, want 423 locked", lp.method, lp.path, resp.StatusCode, b)
		}
	}
	// host-key endpoint does not need the vault.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/host-key",
		map[string]any{"accept": true, "fingerprint": sh.Fingerprint()}, true)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("host-key while locked = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	resp.Body.Close()

	// Unlock by logging in with the existing session cookie: keeps the session.
	resp = a.do(c, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unlock login = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	resp.Body.Close()
	if a.vault.Locked() {
		t.Fatal("vault should be unlocked after login")
	}
	resp = a.do(c, "GET", "/api/auth/status", nil, false)
	st := readJSONBody(t, resp)
	if st["authenticated"] != true || st["unlocked"] != true {
		t.Errorf("status after unlock = %v", st)
	}
	// Now the SSH test works.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test after unlock = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out := readJSONBody(t, resp)
	if out["ok"] != true {
		t.Errorf("test result = %v", out)
	}
}

func TestAuthChangePasswordReencryptsAndRevokesOtherSessions(t *testing.T) {
	a := newAuthEnabledServer(t)
	c := a.setupAndLogin("password123")
	sh := newTestSSHServer(t, "sshpass")
	id := a.createTestConnection(c, sh, "box", "sshpass")
	a.trustConnectionHostKey(c, id, sh.Fingerprint())

	// Second session (another client logs in).
	c2 := a.httpClient()
	resp := a.do(c2, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login c2 = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if resp := a.do(c2, "GET", "/api/devices", nil, false); resp.StatusCode != http.StatusOK {
		t.Fatalf("c2 devices = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Wrong current password -> 403.
	resp = a.do(c, "POST", "/api/auth/password", map[string]any{"current": "wrong", "new": "newpassword1"}, true)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong current password = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	// Too short new password -> 400.
	resp = a.do(c, "POST", "/api/auth/password", map[string]any{"current": "password123", "new": "short"}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short new password = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Change succeeds: reencrypted=1.
	resp = a.do(c, "POST", "/api/auth/password", map[string]any{"current": "password123", "new": "newpassword1"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("change password = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	out := readJSONBody(t, resp)
	if out["ok"] != true || out["reencrypted"].(float64) != 1 {
		t.Errorf("change password body = %v", out)
	}

	// Other session revoked; current session still valid.
	if resp := a.do(c2, "GET", "/api/devices", nil, false); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("c2 after password change = %d, want 401", resp.StatusCode)
		resp.Body.Close()
	} else {
		resp.Body.Close()
	}
	if resp := a.do(c, "GET", "/api/devices", nil, false); resp.StatusCode != http.StatusOK {
		t.Errorf("c devices after password change = %d", resp.StatusCode)
		resp.Body.Close()
	}
	// Saved credential still decrypts with the new KEK and connects.
	resp = a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test after password change = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	if o := readJSONBody(t, resp); o["ok"] != true {
		t.Errorf("test after password change = %v", o)
	}
	// Old password no longer works; new password does.
	c3 := a.httpClient()
	resp = a.do(c3, "POST", "/api/auth/login", map[string]any{"password": "password123"}, true)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
	resp = a.do(c3, "POST", "/api/auth/login", map[string]any{"password": "newpassword1"}, true)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("new password login = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// A restart (vault cleared) + login with new password can still decrypt.
	a.vault.Clear()
	resp = a.do(c3, "POST", "/api/auth/login", map[string]any{"password": "newpassword1"}, true)
	resp.Body.Close()
	resp = a.do(c3, "POST", "/api/ssh/connections/"+itoa(id)+"/test", map[string]any{}, true)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("test after restart = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	if o := readJSONBody(t, resp); o["ok"] != true {
		t.Errorf("test after restart = %v", o)
	}
}

func TestAuthSSEAndWSUnauthenticatedRejected(t *testing.T) {
	a := newAuthEnabledServer(t)
	a.setupAndLogin("password123")
	anon := a.httpClient()

	// SSE without cookie -> 401.
	resp := a.do(anon, "GET", "/api/events", nil, false)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("sse anonymous = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
	// Terminal WS without cookie -> 401 (before token check).
	resp = a.do(anon, "GET", "/api/ssh/connections/1/terminal?token=x", nil, false)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("ws anonymous = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
	// Unauthenticated POST without CSRF still 401 (auth checked first).
	resp = a.do(anon, "POST", "/api/devices", map[string]any{}, false)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST anonymous = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAuthSetupFormatsAndErrors(t *testing.T) {
	a := newAuthEnabledServer(t)
	// Login before setup -> 409 setup_required.
	c := a.httpClient()
	resp := a.do(c, "POST", "/api/auth/login", map[string]any{"password": "whatever"}, true)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("login before setup = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
	// Invalid JSON -> 400.
	req, _ := http.NewRequest("POST", a.ts.URL+"/api/auth/setup", bytes.NewReader([]byte("{bad")))
	req.Header.Set("X-Lantern-Csrf", "1")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if r2.StatusCode != http.StatusBadRequest {
		t.Errorf("bad json setup = %d, want 400", r2.StatusCode)
	}
	_ = json.NewDecoder
	r2.Body.Close()
}
