package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// buildInitialNotify constructs a modern watch-ipn-bus first notification
// (State + InitialStatus) from peers.
func buildInitialNotify(t *testing.T, self rawNode, peers map[string]rawNode) []byte {
	t.Helper()
	doc := map[string]any{
		"Version": "1.106.4-test",
		"State":   6, // Running
		"InitialStatus": map[string]any{
			"Version":        "1.106.4-test",
			"BackendState":   "Running",
			"MagicDNSSuffix": "tail1234.ts.net",
			"CurrentTailnet": map[string]any{
				"Name":           "test@example.com",
				"StableID":       "STABLEID00000001",
				"MagicDNSSuffix": "tail1234.ts.net",
			},
			"Self": self,
			"Peer": peers,
		},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal initial notify: %v", err)
	}
	return b
}

func fixtureSelf() rawNode {
	return rawNode{
		ID: "self1", NodeID: 1, PublicKey: "nodekey:self", HostName: "x99",
		DNSName: "x99.tail1234.ts.net.", OS: "linux",
		TailscaleIPs: []string{"100.64.0.101", "fd7a:115c:a1e0::1"},
		Online:       true,
	}
}

func fixturePeer(id string, nodeID int64, host, osName, ip string, online bool) rawNode {
	return rawNode{
		ID: id, NodeID: nodeID, PublicKey: "nodekey:" + id, HostName: host,
		DNSName: host + ".tail1234.ts.net.", OS: osName,
		TailscaleIPs: []string{ip}, Online: online,
	}
}

// tailcfgNodeJSON builds a tailcfg.Node JSON object as emitted in
// PeersChanged / SelfChange.
type tailcfgNodeJSON struct {
	ID         int64             `json:"ID"`
	StableID   string            `json:"StableID"`
	Name       string            `json:"Name"`
	Key        string            `json:"Key"`
	Addresses  []string          `json:"Addresses"`
	Hostinfo   map[string]string `json:"Hostinfo"`
	Online     *bool             `json:"Online,omitempty"`
	LastSeen   *time.Time        `json:"LastSeen,omitempty"`
	Created    *time.Time        `json:"Created,omitempty"`
	Tags       []string          `json:"Tags,omitempty"`
	AllowedIPs []string          `json:"AllowedIPs,omitempty"`
}

func mkTailcfgNode(id int64, stableID, host, osName, ip string, online bool) tailcfgNodeJSON {
	o := online
	return tailcfgNodeJSON{
		ID: id, StableID: stableID, Name: host + ".tail1234.ts.net.",
		Key:       "nodekey:" + stableID,
		Addresses: []string{ip + "/32"},
		Hostinfo:  map[string]string{"OS": osName, "Hostname": host},
		Online:    &o,
	}
}

func TestParseWatchNotifyInitialStatusAndDeltas(t *testing.T) {
	initial := buildInitialNotify(t, fixtureSelf(), map[string]rawNode{
		"nodekey:n1": fixturePeer("n1", 101, "desktop", "windows", "100.64.0.1", true),
		"nodekey:n2": fixturePeer("n2", 102, "laptop", "linux", "100.64.0.2", false),
	})
	ev, st, err := ParseWatchNotify(nil, initial)
	if err != nil {
		t.Fatalf("initial: %v", err)
	}
	if ev.Kind != EventInitialStatus {
		t.Errorf("kind = %q, want %q", ev.Kind, EventInitialStatus)
	}
	if st == nil || st.BackendState != "Running" || len(st.Peers) != 2 {
		t.Fatalf("initial snapshot = %+v", st)
	}
	if st.Self.ID != "self1" || !st.Self.Online {
		t.Errorf("self = %+v", st.Self)
	}
	byID := map[string]Node{}
	for _, p := range st.Peers {
		byID[p.ID] = p
	}
	if p := byID["n1"]; !p.Online || p.NodeID != 101 || p.IPv4 != "100.64.0.1" || p.HostName != "desktop" {
		t.Errorf("n1 = %+v", p)
	}
	if p := byID["n2"]; p.Online || p.NodeID != 102 {
		t.Errorf("n2 = %+v", p)
	}

	// Online flip promoted to a full tailcfg.Node in PeersChanged.
	ev, st, err = ParseWatchNotify(st, mustJSON(t, map[string]any{
		"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(102, "n2", "laptop", "linux", "100.64.0.2", true)},
	}))
	if err != nil {
		t.Fatalf("online flip: %v", err)
	}
	if ev.Kind != EventDelta {
		t.Errorf("kind = %q, want delta", ev.Kind)
	}
	if len(st.Peers) != 2 {
		t.Fatalf("peers after flip = %d, want 2", len(st.Peers))
	}
	for _, p := range st.Peers {
		if p.ID == "n2" && !p.Online {
			t.Errorf("n2 should be online after flip: %+v", p)
		}
		if p.ID == "n1" && !p.Online {
			t.Errorf("n1 should stay online: %+v", p)
		}
	}

	// Offline flip back.
	ev, st, err = ParseWatchNotify(st, mustJSON(t, map[string]any{
		"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(102, "n2", "laptop", "linux", "100.64.0.2", false)},
	}))
	if err != nil {
		t.Fatalf("offline flip: %v", err)
	}
	if ev.Kind != EventDelta {
		t.Errorf("kind = %q, want delta", ev.Kind)
	}
	for _, p := range st.Peers {
		if p.ID == "n2" && p.Online {
			t.Errorf("n2 should be offline after flip: %+v", p)
		}
	}

	// Brand new peer appears.
	ev, st, err = ParseWatchNotify(st, mustJSON(t, map[string]any{
		"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(103, "n3", "newphone", "android", "100.64.0.3", true)},
	}))
	if err != nil {
		t.Fatalf("new peer: %v", err)
	}
	if ev.Kind != EventDelta || len(st.Peers) != 3 {
		t.Fatalf("new peer snapshot: kind=%q peers=%d", ev.Kind, len(st.Peers))
	}
	if st.OnlinePeerCount() != 2 {
		t.Errorf("online peers = %d, want 2", st.OnlinePeerCount())
	}

	// Peer removed by numeric NodeID.
	ev, st, err = ParseWatchNotify(st, mustJSON(t, map[string]any{"PeersRemoved": []int64{103}}))
	if err != nil {
		t.Fatalf("peer removed: %v", err)
	}
	if ev.Kind != EventDelta || len(st.Peers) != 2 {
		t.Fatalf("after remove: kind=%q peers=%d", ev.Kind, len(st.Peers))
	}
	for _, p := range st.Peers {
		if p.ID == "n3" {
			t.Errorf("n3 should be removed: %+v", p)
		}
	}

	// Peer changed patch (defensive): online flip for n1 via NodeID.
	off := false
	ev, st, err = ParseWatchNotify(st, mustJSON(t, map[string]any{
		"PeerChangedPatch": []map[string]any{{"NodeID": 101, "Online": &off}},
	}))
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if ev.Kind != EventDelta || ev.Snapshot == nil {
		t.Fatalf("patch event = %+v", ev)
	}
	for _, p := range st.Peers {
		if p.ID == "n1" && p.Online {
			t.Errorf("n1 should be offline after patch: %+v", p)
		}
	}
}

func TestParseWatchNotifyStateAndSelfChange(t *testing.T) {
	initial := buildInitialNotify(t, fixtureSelf(), map[string]rawNode{
		"nodekey:n1": fixturePeer("n1", 101, "desktop", "windows", "100.64.0.1", true),
	})
	_, st, err := ParseWatchNotify(nil, initial)
	if err != nil {
		t.Fatal(err)
	}

	// Backend goes Stopped: snapshot not Running and peer table cleared,
	// previous snapshot unchanged.
	ev, next, err := ParseWatchNotify(st, mustJSON(t, map[string]any{"State": 4}))
	if err != nil {
		t.Fatalf("state stopped: %v", err)
	}
	if ev.Kind != EventState {
		t.Errorf("kind = %q, want state", ev.Kind)
	}
	if next == nil || next.Running() || next.BackendState != "Stopped" {
		t.Fatalf("stopped snapshot = %+v", next)
	}
	if len(next.Peers) != 0 {
		t.Errorf("stopped snapshot should clear peers: %+v", next.Peers)
	}
	if !st.Running() || len(st.Peers) != 1 {
		t.Errorf("previous snapshot was mutated: %+v", st)
	}

	// Back to Running: self online again, no peeking at old peers.
	ev, next, err = ParseWatchNotify(next, mustJSON(t, map[string]any{"State": 6}))
	if err != nil {
		t.Fatalf("state running: %v", err)
	}
	if ev.Kind != EventState || !next.Running() {
		t.Fatalf("running snapshot: kind=%q st=%+v", ev.Kind, next)
	}
	if !next.Self.Online {
		t.Errorf("self should be online while Running: %+v", next.Self)
	}

	// SelfChange tailcfg.Node updates self fields.
	ev, next, err = ParseWatchNotify(next, mustJSON(t, map[string]any{
		"SelfChange": mkTailcfgNode(1, "self1", "x99-renamed", "linux", "100.64.0.101", true),
	}))
	if err != nil {
		t.Fatalf("self change: %v", err)
	}
	if ev.Kind != EventSelfChange || next.Self.HostName != "x99-renamed" || !next.Self.IsSelf {
		t.Fatalf("self change: kind=%q self=%+v", ev.Kind, next.Self)
	}
}

func TestParseWatchNotifyLegacyNetMap(t *testing.T) {
	doc := map[string]any{
		"Version": "1.80.0-test",
		"State":   6,
		"NetMap": map[string]any{
			"Domain":   "test@example.com",
			"SelfNode": mkTailcfgNode(1, "self1", "x99", "linux", "100.64.0.101", true),
			"Peers": []tailcfgNodeJSON{
				mkTailcfgNode(101, "n1", "desktop", "windows", "100.64.0.1", true),
				mkTailcfgNode(102, "n2", "laptop", "linux", "100.64.0.2", false),
			},
		},
	}
	ev, st, err := ParseWatchNotify(nil, mustJSON(t, doc))
	if err != nil {
		t.Fatalf("legacy netmap: %v", err)
	}
	if ev.Kind != EventDelta && ev.Kind != EventInitialStatus {
		t.Errorf("kind = %q", ev.Kind)
	}
	if st == nil || st.BackendState != "Running" || len(st.Peers) != 2 {
		t.Fatalf("legacy snapshot = %+v", st)
	}
	if st.Self.ID != "self1" || !st.Self.IsSelf || !st.Self.Online {
		t.Errorf("legacy self = %+v", st.Self)
	}
	if st.OnlinePeerCount() != 1 {
		t.Errorf("online peers = %d, want 1", st.OnlinePeerCount())
	}
	if st.TailnetName != "test@example.com" {
		t.Errorf("tailnet name = %q", st.TailnetName)
	}
}

func TestParseWatchNotifyEmptyPeersAndMalformed(t *testing.T) {
	// Empty peer table (tailscaled just reconnected) must not error and
	// must yield zero peers.
	initial := buildInitialNotify(t, fixtureSelf(), map[string]rawNode{})
	ev, st, err := ParseWatchNotify(nil, initial)
	if err != nil {
		t.Fatalf("empty peers initial: %v", err)
	}
	if ev.Kind != EventInitialStatus || len(st.Peers) != 0 {
		t.Fatalf("empty peers = %+v", st)
	}

	// Malformed line returns an error and keeps prev.
	prev := st
	_, next, err := ParseWatchNotify(prev, []byte("{not json"))
	if err == nil {
		t.Fatal("expected malformed line error")
	}
	if next != prev {
		t.Errorf("prev should be returned unchanged on malformed input")
	}

	// Whitespace/empty line is a no-op.
	ev, next, err = ParseWatchNotify(prev, []byte("  \n"))
	if err != nil || ev != nil || next != prev {
		t.Errorf("blank line: ev=%v next=%v err=%v", ev, next, err)
	}

	// Unknown fields are ignored; a notification carrying nothing to apply
	// yields a nil snapshot (no re-apply).
	ev, st, err = ParseWatchNotify(prev, mustJSON(t, map[string]any{
		"Version": "test", "SomethingNew": map[string]any{"x": 1}, "PeersChanged": []any{},
	}))
	if err != nil {
		t.Fatalf("unknown fields: %v", err)
	}
	if ev.Snapshot != nil || st != nil {
		t.Errorf("empty notify should yield nil snapshot: ev=%+v", ev)
	}
	// Unknown fields alongside a real delta are tolerated.
	_, st, err = ParseWatchNotify(prev, mustJSON(t, map[string]any{
		"Version": "test", "SomethingNew": map[string]any{"x": 1},
		"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(201, "n4", "box", "linux", "100.64.0.9", true)},
	}))
	if err != nil {
		t.Fatalf("unknown fields + delta: %v", err)
	}
	if st == nil || len(st.Peers) != 1 || st.Peers[0].ID != "n4" {
		t.Fatalf("unknown fields + delta snapshot = %+v", st)
	}
	st = prev

	// ErrMessage is surfaced and never panics.
	ev, _, err = ParseWatchNotify(st, mustJSON(t, map[string]any{"ErrMessage": "watcher fell behind"}))
	if err != nil {
		t.Fatalf("err message: %v", err)
	}
	if ev.Kind != EventError || ev.ErrMessage == "" {
		t.Errorf("error event = %+v", ev)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// startWatchServer starts an HTTP server on a temp unix socket whose handler
// is provided by the test.
func startWatchServer(t *testing.T, handler http.Handler) (string, func()) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "tailscaled.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	cleanup := func() {
		_ = srv.Close()
		_ = ln.Close()
	}
	t.Cleanup(cleanup)
	return sock, cleanup
}

func TestWatchStreamOverUnixSocket(t *testing.T) {
	initial := buildInitialNotify(t, fixtureSelf(), map[string]rawNode{
		"nodekey:n1": fixturePeer("n1", 101, "desktop", "windows", "100.64.0.1", true),
	})
	flip := mustJSON(t, map[string]any{
		"Version":      "1.106.4-test",
		"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(101, "n1", "desktop", "windows", "100.64.0.1", false)},
	})
	done := make(chan struct{})
	var gotHost, gotPath, gotMask string
	sock, _ := startWatchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotPath, gotMask = r.Host, r.URL.Path, r.URL.Query().Get("mask")
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		_ = enc.Encode(json.RawMessage(initial))
		fl.Flush()
		// Wait until the test signals before sending the delta, so we know
		// events are delivered as they arrive (not only at EOF).
		select {
		case <-done:
		case <-r.Context().Done():
			return
		}
		_ = enc.Encode(json.RawMessage(flip))
		fl.Flush()
		// Keep the stream open until the client cancels.
		<-r.Context().Done()
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan WatchEvent, 8)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- NewClient(sock).Watch(ctx, func(ev WatchEvent) error {
			events <- ev
			return nil
		})
	}()

	select {
	case ev := <-events:
		if ev.Kind != EventInitialStatus || len(ev.Snapshot.Peers) != 1 {
			t.Fatalf("first event = %+v", ev)
		}
		if !ev.Snapshot.Peers[0].Online {
			t.Errorf("initial peer should be online: %+v", ev.Snapshot.Peers[0])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no initial event")
	}
	if gotHost != LocalAPIHost || gotPath != WatchPath || gotMask == "" {
		t.Errorf("request host=%q path=%q mask=%q", gotHost, gotPath, gotMask)
	}
	if !strings.Contains(gotMask, "20496") {
		t.Errorf("mask = %q, want 20496", gotMask)
	}

	close(done)
	select {
	case ev := <-events:
		if ev.Kind != EventDelta || len(ev.Snapshot.Peers) != 1 || ev.Snapshot.Peers[0].Online {
			t.Fatalf("delta event = %+v (peers=%+v)", ev, ev.Snapshot.Peers)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no delta event")
	}

	cancel()
	select {
	case err := <-watchDone:
		if err != nil {
			t.Errorf("Watch after cancel = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Watch did not return on ctx cancel")
	}
}

func TestWatchStreamEOFAndHTTPError(t *testing.T) {
	// Server ends the stream after one event: Watch returns a stream-ended
	// error (caller reconnects).
	initial := buildInitialNotify(t, fixtureSelf(), map[string]rawNode{})
	sock, _ := startWatchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(append(initial, '\n'))
	}))
	err := NewClient(sock).Watch(context.Background(), func(WatchEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "stream ended") {
		t.Errorf("EOF err = %v, want stream ended", err)
	}

	// HTTP 403: error mentions status code and body.
	body := "watch ipn bus access denied"
	sock2, _ := startWatchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, body, http.StatusForbidden)
	}))
	err = NewClient(sock2).Watch(context.Background(), func(WatchEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "denied") {
		t.Errorf("403 err = %v", err)
	}

	// Missing socket: dial error.
	missing := filepath.Join(t.TempDir(), "nope.sock")
	err = NewClient(missing).Watch(context.Background(), func(WatchEvent) error { return nil })
	if err == nil {
		t.Fatal("expected dial error for missing socket")
	}
	if _, ok := err.(*net.OpError); !ok && !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "no such file") && !strings.Contains(err.Error(), "connect") {
		t.Logf("dial err (wrapped): %v", err)
	}

	// Malformed JSON line ends the stream with a decode error.
	sock3, _ := startWatchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{not json\n")
	}))
	err = NewClient(sock3).Watch(context.Background(), func(WatchEvent) error { return nil })
	if err == nil {
		t.Error("expected decode error on malformed stream")
	}

	// Callback error stops the watch and is returned.
	events := 0
	err = NewClient(sock).Watch(context.Background(), func(WatchEvent) error {
		events++
		return errors.New("apply failed")
	})
	if err == nil || err.Error() != "apply failed" {
		t.Errorf("callback err = %v, want apply failed", err)
	}
	if events != 1 {
		t.Errorf("callback called %d times, want 1", events)
	}
}

func TestWatchStreamCancelBeforeConnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Missing socket + already-canceled ctx must return nil (clean exit).
	err := NewClient(filepath.Join(t.TempDir(), "nope.sock")).Watch(ctx, func(WatchEvent) error { return nil })
	if err != nil {
		t.Errorf("canceled watch err = %v, want nil", err)
	}
}

// TestWatchStreamMultipleEventsOrdering verifies ordered delivery of several
// notifications in one chunk and that a full reconnect stream is usable.
func TestWatchStreamMultipleEventsOrdering(t *testing.T) {
	initial := buildInitialNotify(t, fixtureSelf(), map[string]rawNode{
		"nodekey:n1": fixturePeer("n1", 101, "desktop", "windows", "100.64.0.1", true),
	})
	lines := [][]byte{
		initial,
		mustJSON(t, map[string]any{"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(102, "n2", "laptop", "linux", "100.64.0.2", true)}}),
		mustJSON(t, map[string]any{"PeersChanged": []tailcfgNodeJSON{mkTailcfgNode(102, "n2", "laptop", "linux", "100.64.0.2", false)}}),
	}
	var mu sync.Mutex
	sock, _ := startWatchServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range lines {
			_, _ = w.Write(append(l, '\n'))
		}
	}))
	var kinds []EventKind
	var peerCounts []int
	var online []bool
	err := NewClient(sock).Watch(context.Background(), func(ev WatchEvent) error {
		kinds = append(kinds, ev.Kind)
		peerCounts = append(peerCounts, len(ev.Snapshot.Peers))
		for _, p := range ev.Snapshot.Peers {
			if p.ID == "n2" {
				online = append(online, p.Online)
			}
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "stream ended") {
		t.Fatalf("err = %v, want stream ended", err)
	}
	if len(kinds) != 3 {
		t.Fatalf("events = %d (%v), want 3", len(kinds), kinds)
	}
	if kinds[0] != EventInitialStatus || kinds[1] != EventDelta || kinds[2] != EventDelta {
		t.Errorf("kinds = %v", kinds)
	}
	if peerCounts[0] != 1 || peerCounts[1] != 2 || peerCounts[2] != 2 {
		t.Errorf("peer counts = %v", peerCounts)
	}
	if len(online) != 2 || !online[0] || online[1] {
		t.Errorf("n2 online trace = %v, want [true false]", online)
	}
}

// TestParseWatchNotifyRealFixture parses a real watch-ipn-bus first
// notification captured from tailscaled v1.106.4 (State + InitialStatus).
func TestParseWatchNotifyRealFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "watch-initial.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	ev, st, err := ParseWatchNotify(nil, data)
	if err != nil {
		t.Fatalf("ParseWatchNotify: %v", err)
	}
	if ev.Kind != EventInitialStatus || !st.Running() {
		t.Fatalf("ev=%+v backend=%q", ev, st.BackendState)
	}
	if st.Self.ID != "nSelf00000000001" || !st.Self.Online {
		t.Errorf("self = %+v", st.Self)
	}
	if len(st.Peers) != 7 {
		t.Fatalf("peers = %d, want 7", len(st.Peers))
	}
	if st.OnlinePeerCount() != 5 {
		t.Errorf("online peers = %d, want 5", st.OnlinePeerCount())
	}
	// iOS peer with HostName "localhost" falls back to DNS label.
	for _, p := range st.Peers {
		if p.ID == "nPeer00000000003" {
			if p.HostName != "iphone-13-pro" || p.OS != "iOS" || !p.Online || p.IPv4 != "100.64.0.105" {
				t.Errorf("iOS peer = %+v", p)
			}
			if p.NodeID == 0 {
				t.Errorf("iOS peer missing NodeID: %+v", p)
			}
		}
	}
	// A delta for the offline MacBook comes online via PeersChanged using
	// the real tailcfg.Node shape (stable ID + hostinfo).
	online := true
	peiChange := mustJSON(t, map[string]any{
		"PeersChanged": []tailcfgNodeJSON{{
			ID: 1000000000000003, StableID: "nPeer00000000002",
			Name: "macbook-air.example-tailnet.ts.net.", Key: "nodekey:x",
			Addresses: []string{"100.64.0.104/32"},
			Hostinfo:  map[string]string{"OS": "macOS", "Hostname": "我的MacBook Air"},
			Online:    &online,
		}},
	})
	_, st2, err := ParseWatchNotify(st, peiChange)
	if err != nil {
		t.Fatalf("PeersChanged: %v", err)
	}
	if len(st2.Peers) != 7 || st2.OnlinePeerCount() != 6 {
		t.Fatalf("after delta peers=%d online=%d", len(st2.Peers), st2.OnlinePeerCount())
	}
}
