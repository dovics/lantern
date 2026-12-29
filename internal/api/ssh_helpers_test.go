package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
)

// authTestServer wraps an auth-enabled server with a cookie-jar client.
type authTestServer struct {
	t        *testing.T
	srv      *Server
	st       *store.Store
	center   *notify.Center
	vault    *auth.Vault
	sessions *auth.SessionManager
	ts       *httptest.Server
}

func newAuthEnabledServer(t *testing.T) *authTestServer {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "auth-test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	vault := auth.NewVault()
	sessions := auth.NewSessionManager(st, 24*time.Hour)
	transfers := sshclient.NewTransferManager(sshclient.ManagerOptions{Store: st, Center: center, Vault: vault})
	srv, err := New(Options{
		Store: st, Center: center, Vault: vault, Sessions: sessions, Transfers: transfers,
		AuthDisabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &authTestServer{t: t, srv: srv, st: st, center: center, vault: vault, sessions: sessions, ts: ts}
}

// httpClient returns a cookie-jar client (no auto CSRF header).
func (a *authTestServer) httpClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

// do performs a request with optional CSRF header and returns the response.
func (a *authTestServer) do(c *http.Client, method, path string, body any, csrf bool) *http.Response {
	a.t.Helper()
	var rbody *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		rbody = bytes.NewReader(b)
	} else {
		rbody = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, a.ts.URL+path, rbody)
	if err != nil {
		a.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf {
		req.Header.Set("X-Lantern-Csrf", "1")
	}
	resp, err := c.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	return resp
}

func readJSONBody(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return m
}

// setupAndLogin performs first-run setup with the password "password123" and
// returns a logged-in client.
func (a *authTestServer) setupAndLogin(password string) *http.Client {
	a.t.Helper()
	c := a.httpClient()
	resp := a.do(c, "POST", "/api/auth/setup", map[string]any{"password": password}, true)
	if resp.StatusCode != http.StatusOK {
		a.t.Fatalf("setup status = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	resp.Body.Close()
	return c
}

func readBodyString(resp *http.Response) string {
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return buf.String()
}

// createTestConnection creates an SSH connection pointing at the in-process
// server with a saved password secret, returning its id.
func (a *authTestServer) createTestConnection(c *http.Client, ts *testSSHServer, name, password string) int64 {
	a.t.Helper()
	host, port := ts.Addr()
	resp := a.do(c, "POST", "/api/ssh/connections", map[string]any{
		"name": name, "host": host, "port": port, "username": "u",
		"auth_type": "password", "password": password,
	}, true)
	if resp.StatusCode != http.StatusCreated {
		a.t.Fatalf("create conn status = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	m := readJSONBody(a.t, resp)
	return int64(m["id"].(float64))
}

// trustConnectionHostKey sets the stored fingerprint via the host-key endpoint.
func (a *authTestServer) trustConnectionHostKey(c *http.Client, id int64, fingerprint string) {
	a.t.Helper()
	resp := a.do(c, "POST", "/api/ssh/connections/"+itoa(id)+"/host-key",
		map[string]any{"accept": true, "fingerprint": fingerprint}, true)
	if resp.StatusCode != http.StatusOK {
		a.t.Fatalf("accept host key status = %d body=%s", resp.StatusCode, readBodyString(resp))
	}
	resp.Body.Close()
}

// compile-time guard that context is used (helpers above use it in callers).
var _ = context.Background

// headerHas checks a header substring.
func headerHas(h http.Header, key, want string) bool {
	return strings.Contains(h.Get(key), want)
}
