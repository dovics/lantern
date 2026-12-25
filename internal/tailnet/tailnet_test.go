package tailnet

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "status.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return data
}

func TestParseStatusFixture(t *testing.T) {
	st, err := ParseStatus(loadFixture(t))
	if err != nil {
		t.Fatalf("ParseStatus: %v", err)
	}
	if st.BackendState != "Running" || !st.Running() {
		t.Fatalf("backend state = %q running=%v", st.BackendState, st.Running())
	}
	if st.MagicDNSSuffix != "example-tailnet.ts.net" || st.TailnetStableID != "STABLEID00000001" {
		t.Errorf("tailnet meta: %+v", st)
	}
	if st.Self.ID != "nSelf00000000001" || st.Self.HostName != "lantern-host" || !st.Self.Online || !st.Self.IsSelf {
		t.Errorf("self = %+v", st.Self)
	}
	if st.Self.DNSName != "lantern-host.example-tailnet.ts.net" {
		t.Errorf("dns name not trimmed: %q", st.Self.DNSName)
	}
	if st.Self.IPv4 != "100.64.0.101" || st.Self.IPv6 != "fd7a:115c:a1e0::2" {
		t.Errorf("self ips: v4=%q v6=%q", st.Self.IPv4, st.Self.IPv6)
	}
	if len(st.Peers) != 4 {
		t.Fatalf("peers = %d, want 4", len(st.Peers))
	}
	if st.OnlinePeerCount() != 3 {
		t.Errorf("online peers = %d, want 3", st.OnlinePeerCount())
	}
	byID := map[string]Node{}
	for _, p := range st.Peers {
		byID[p.ID] = p
	}
	// iOS peer reports HostName "localhost": fall back to the first DNS label.
	ios := byID["nPeer00000000003"]
	if ios.HostName != "iphone-13-pro" {
		t.Errorf("iOS hostname = %q, want iphone-13-pro", ios.HostName)
	}
	if ios.OS != "iOS" || !ios.Online || ios.IPv4 != "100.64.0.105" {
		t.Errorf("iOS node = %+v", ios)
	}
	// Offline macOS peer keeps LastSeen and reports Online=false.
	mac := byID["nPeer00000000002"]
	if mac.Online || mac.LastSeen.IsZero() {
		t.Errorf("offline node = %+v", mac)
	}
	if mac.HostName != "我的MacBook Air" {
		t.Errorf("mac hostname = %q", mac.HostName)
	}
	// Active peer keeps Active + tags + IPv4 preference.
	om := byID["nPeer00000000004"]
	if !om.Active || !om.Online || len(om.Tags) != 1 || om.Tags[0] != "tag:server" {
		t.Errorf("workstation node = %+v", om)
	}
	// Peers sorted by IPv4 ascending.
	got := []string{st.Peers[0].IPv4, st.Peers[1].IPv4, st.Peers[2].IPv4, st.Peers[3].IPv4}
	want := []string{"100.64.0.103", "100.64.0.104", "100.64.0.105", "100.64.0.106"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("peer order = %v, want %v", got, want)
			break
		}
	}
}

func TestParseStatusDedupAndFallbacks(t *testing.T) {
	raw := `{
	  "BackendState": "Stopped",
	  "Self": {"ID": "", "PublicKey": "", "HostName": "", "TailscaleIPs": []},
	  "Peer": {
	    "key-a": {"ID": "dup", "HostName": "first", "DNSName": "first.ts.net.", "OS": "linux", "Online": true, "TailscaleIPs": ["100.64.1.1"]},
	    "key-b": {"ID": "dup", "HostName": "second", "DNSName": "second.ts.net.", "OS": "linux", "Online": true, "TailscaleIPs": ["100.64.1.2"]},
	    "key-c": {"HostName": "no-id", "DNSName": "", "OS": "", "Online": false, "TailscaleIPs": []},
	    "key-d": {"ID": "no-ipv4", "HostName": "", "DNSName": "", "OS": "linux", "Online": true, "TailscaleIPs": ["fd7a:115c:a1e0::1"]}
	  }
	}`
	st, err := ParseStatus([]byte(raw))
	if err != nil {
		t.Fatalf("ParseStatus: %v", err)
	}
	if st.Running() {
		t.Error("Stopped backend must not report Running")
	}
	if st.Self.ID != "" || st.Self.IPv4 != "" {
		t.Errorf("empty self should stay zero: %+v", st.Self)
	}
	if len(st.Peers) != 3 {
		t.Fatalf("peers = %d, want 3 (dedup by ID + map key fallback): %+v", len(st.Peers), st.Peers)
	}
	ids := map[string]Node{}
	for _, p := range st.Peers {
		ids[p.ID] = p
	}
	if _, ok := ids["dup"]; !ok {
		t.Errorf("dup node missing: %+v", ids)
	}
	if p := ids["key-c"]; p.HostName != "no-id" {
		// No DNSName and empty HostName: fallback is the map key's ID.
		t.Errorf("no-id hostname = %q, want key-c", p.HostName)
	}
	if p := ids["no-ipv4"]; p.PrimaryIP() != "fd7a:115c:a1e0::1" {
		t.Errorf("no-ipv4 PrimaryIP = %q", p.PrimaryIP())
	}
}

func TestClientOverUnixSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "tailscaled.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()
	mux := http.NewServeMux()
	mux.HandleFunc(StatusPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != LocalAPIHost {
			t.Errorf("Host header = %q, want %q", r.Host, LocalAPIHost)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(loadFixture(t))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	c := NewClient(sock)
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(st.Peers) != 4 || st.Self.ID != "nSelf00000000001" {
		t.Errorf("status over socket = %+v", st)
	}
}

func TestClientErrors(t *testing.T) {
	// Missing socket.
	c := NewClient(filepath.Join(t.TempDir(), "nope.sock"))
	_, err := c.Status(context.Background())
	if err == nil {
		t.Fatal("expected error for missing socket")
	}
	reason := UnavailableReason(err)
	if reason == "" || !strings.Contains(reason, "socket") && !strings.Contains(reason, "LocalAPI") {
		t.Errorf("reason = %q", reason)
	}

	// Non-200 response.
	dir := t.TempDir()
	sock := filepath.Join(dir, "err.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "access denied", http.StatusForbidden)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	_, err = NewClient(sock).Status(context.Background())
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("non-200 err = %v", err)
	}

	// Invalid JSON.
	ln2, err := net.Listen("unix", filepath.Join(dir, "bad.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	srv2 := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{not json")
	})}
	go func() { _ = srv2.Serve(ln2) }()
	defer srv2.Close()
	if _, err := NewClient(filepath.Join(dir, "bad.sock")).Status(context.Background()); err == nil {
		t.Error("expected decode error")
	}
}

func TestClientTimeout(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "slow.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	release := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() { close(release); srv.Close() }()

	c := NewClient(sock)
	c.Timeout = 150 * time.Millisecond
	start := time.Now()
	_, err = c.Status(context.Background())
	if err == nil {
		t.Fatal("expected timeout")
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("timeout took too long: %s", time.Since(start))
	}
	if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "deadline") {
		t.Logf("timeout err (wrapped): %v", err)
	}
}
