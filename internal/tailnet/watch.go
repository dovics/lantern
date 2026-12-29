package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const (
	// WatchPath is the tailscaled LocalAPI IPN bus streaming endpoint.
	WatchPath = "/localapi/v0/watch-ipn-bus"
	// watchMask subscribes to the initial status plus peer set deltas and
	// backend state changes. Bit values come from ipn.NotifyWatchOpt:
	//
	//	1<<4  NotifyNoPrivateKeys (accepted no-op on new daemons; required
	//	      by older read-only LocalAPI daemons)
	//	1<<12 NotifyPeerChanges   (peer adds/replaces/removes; per-field
	//	      patches are promoted to full Nodes by tailscaled when
	//	      NotifyPeerPatches is unset)
	//	1<<14 NotifyInitialStatus (first message carries a full status,
	//	      including the Peer map since PeerChanges is also set)
	//
	// State changes are always broadcast by tailscaled and are not gated by
	// any mask bit.
	watchMask = (1 << 4) | (1 << 12) | (1 << 14)
)

// EventKind describes what changed in a watch-ipn-bus notification.
type EventKind string

const (
	// EventInitialStatus is the first notification of a watch session: its
	// Snapshot is the complete current status (seed / baseline).
	EventInitialStatus EventKind = "initial_status"
	// EventDelta is a peer set change (PeersChanged / PeersRemoved, or a
	// legacy full NetworkMap); Snapshot is the merged current view.
	EventDelta EventKind = "delta"
	// EventState is a backend state change (e.g. Running -> Stopped).
	EventState EventKind = "state"
	// EventSelfChange is a self node change (same self fields as status).
	EventSelfChange EventKind = "self_change"
	// EventError is a tailscaled error message (ErrMessage), e.g. a watcher
	// that fell behind and will be disconnected.
	EventError EventKind = "error"
)

// WatchEvent is one decoded watch-ipn-bus notification mapped onto LANtern's
// normalized Status model. Every snapshot-bearing event carries a complete
// view (initial status, or previous view with the deltas applied), so callers
// can reuse the exact same apply path as polled /status.
type WatchEvent struct {
	Kind     EventKind
	Snapshot *Status
	// ErrMessage is tailscaled's error text (EventError only).
	ErrMessage string
}

// watchNotify is the minimal shape of one ipn.Notify JSON object emitted by
// watch-ipn-bus. Unknown fields are ignored.
type watchNotify struct {
	Version    string  `json:"Version"`
	ErrMessage *string `json:"ErrMessage"`
	// State is the numeric ipn.State (2=NeedsLogin, 4=Stopped, 6=Running);
	// the same value /status exposes as BackendState (e.g. "Running").
	State *int `json:"State"`
	// InitialStatus is an ipnstate.Status document (PascalCase fields, same
	// shape as /localapi/v0/status).
	InitialStatus *rawStatus `json:"InitialStatus"`
	// NetMap is the legacy full netmap (older tailscaled) with
	// SelfNode/Peers as tailcfg.Node values.
	NetMap *rawNetworkMap `json:"NetMap"`
	// PeersChanged carries full tailcfg.Node values for added/replaced peers
	// (online flips are promoted to full Nodes when NotifyPeerPatches is off).
	PeersChanged []rawTailcfgNode `json:"PeersChanged"`
	// PeersRemoved lists numeric tailcfg.NodeIDs removed from the netmap.
	PeersRemoved []int64 `json:"PeersRemoved"`
	// PeerChangedPatch / PeerChanges are narrow per-field peer patches
	// (PeerChangedPatch on new daemons, PeerChanges on legacy ones): Online
	// and LastSeen are applied defensively if a daemon ever sends them.
	PeerChangedPatch []rawPeerPatch `json:"PeerChangedPatch"`
	PeerChanges      []rawPeerPatch `json:"PeerChanges"`
	// SelfChange is a tailcfg.Node for the local node.
	SelfChange *rawTailcfgNode `json:"SelfChange"`
}

// rawNetworkMap mirrors the legacy netmap.NetworkMap JSON subset.
type rawNetworkMap struct {
	SelfNode *rawTailcfgNode  `json:"SelfNode"`
	Peers    []rawTailcfgNode `json:"Peers"`
	Domain   string           `json:"Domain"`
}

// rawTailcfgNode mirrors the tailcfg.Node JSON subset emitted in
// InitialStatus.Peer, PeersChanged, SelfChange and legacy NetMap.
type rawTailcfgNode struct {
	ID         int64    `json:"ID"`
	StableID   string   `json:"StableID"`
	Name       string   `json:"Name"`
	Key        string   `json:"Key"`
	Addresses  []string `json:"Addresses"`
	AllowedIPs []string `json:"AllowedIPs"`
	Hostinfo   *struct {
		OS       string `json:"OS"`
		Hostname string `json:"Hostname"`
	} `json:"Hostinfo"`
	Created  time.Time `json:"Created"`
	Tags     []string  `json:"Tags"`
	LastSeen time.Time `json:"LastSeen"`
	Online   *bool     `json:"Online"`
}

// rawPeerPatch mirrors tailcfg.PeerChange (narrow per-field peer patch).
type rawPeerPatch struct {
	NodeID   int64      `json:"NodeID"`
	Online   *bool      `json:"Online"`
	LastSeen *time.Time `json:"LastSeen"`
}

var ipnStateNames = map[int]string{
	0: "NoState",
	1: "InUseOtherUser",
	2: "NeedsLogin",
	3: "NeedsMachineAuth",
	4: "Stopped",
	5: "Starting",
	6: "Running",
}

// watchStateName maps numeric ipn.State values to BackendState strings.
func watchStateName(v int) string {
	if s, ok := ipnStateNames[v]; ok {
		return s
	}
	return fmt.Sprintf("State(%d)", v)
}

// ParseWatchNotify decodes one watch-ipn-bus notification and merges it into
// prev (the previous Snapshot; may be nil). It returns the event and the new
// snapshot. Events that carry no snapshot (for example a bare ErrMessage)
// return a nil Snapshot.
//
// The returned Snapshot is always a fresh value; prev is never modified.
func ParseWatchNotify(prev *Status, line []byte) (*WatchEvent, *Status, error) {
	line = []byte(strings.TrimSpace(string(line)))
	if len(line) == 0 {
		return nil, prev, nil
	}
	var raw watchNotify
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, prev, fmt.Errorf("tailnet: decode watch notification: %w", err)
	}
	if raw.ErrMessage != nil && strings.TrimSpace(*raw.ErrMessage) != "" {
		msg := strings.TrimSpace(*raw.ErrMessage)
		ev := &WatchEvent{Kind: EventError, ErrMessage: msg, Snapshot: prev}
		if strings.Contains(msg, "InUseOtherUser") && prev != nil {
			cp := cloneStatus(prev)
			cp.BackendState = "InUseOtherUser"
			ev.Snapshot = cp
		}
		return ev, ev.Snapshot, nil
	}

	base := cloneStatus(prev)
	if base == nil {
		base = &Status{}
	}

	// Seed from a full InitialStatus document (1st message on new daemons).
	seeded := false
	if raw.InitialStatus != nil {
		base = normalizeStatus(raw.InitialStatus)
		seeded = true
	}
	// Legacy NetMap (older daemons): full self + peer list.
	if raw.NetMap != nil {
		base = normalizeNetworkMap(raw.NetMap, base)
		seeded = true
	}

	// Backend state transition (e.g. Running -> Stopped).
	stateChanged := false
	if raw.State != nil {
		name := watchStateName(*raw.State)
		if base.BackendState != name {
			base.BackendState = name
			stateChanged = true
			if name == BackendStateRunning && base.Self.ID != "" {
				base.Self.Online = true
			}
			if name != BackendStateRunning {
				// Peer status is stale while the backend is not Running;
				// drop it so it is not re-applied (the next status/delta
				// or the periodic poll repopulates it).
				base.Peers = nil
			}
		}
	}

	// Self changes carry a tailcfg.Node.
	selfChanged := false
	if raw.SelfChange != nil {
		n := normalizeTailcfgNode(*raw.SelfChange, base)
		if n.ID != "" {
			n.IsSelf = true
			if base.BackendState == BackendStateRunning {
				n.Online = true
			}
			if !nodeEqual(base.Self, n) {
				selfChanged = true
			}
			base.Self = n
		}
	}

	deltaChanged := false
	// Defensive narrow patches (Online/LastSeen only).
	patches := append(append([]rawPeerPatch(nil), raw.PeerChangedPatch...), raw.PeerChanges...)
	if len(patches) > 0 {
		byNodeID := make(map[int64]int, len(base.Peers))
		for i, p := range base.Peers {
			if p.NodeID != 0 {
				byNodeID[p.NodeID] = i
			}
		}
		for _, pc := range patches {
			i, ok := byNodeID[pc.NodeID]
			if !ok {
				continue
			}
			p := &base.Peers[i]
			if pc.Online != nil && p.Online != *pc.Online {
				p.Online = *pc.Online
				deltaChanged = true
			}
			if pc.LastSeen != nil && !pc.LastSeen.IsZero() {
				p.LastSeen = *pc.LastSeen
			}
		}
	}

	// Peer adds/replacements (full tailcfg.Node values).
	if len(raw.PeersChanged) > 0 {
		for _, rn := range raw.PeersChanged {
			n := normalizeTailcfgNode(rn, base)
			if n.ID == "" {
				continue
			}
			n.IsSelf = false
			replaced := false
			for i := range base.Peers {
				if base.Peers[i].ID == n.ID || (n.NodeID != 0 && base.Peers[i].NodeID == n.NodeID) {
					if !nodeEqual(base.Peers[i], n) {
						deltaChanged = true
					}
					base.Peers[i] = n
					replaced = true
					break
				}
			}
			if !replaced {
				base.Peers = append(base.Peers, n)
				deltaChanged = true
			}
		}
		if deltaChanged {
			sortNodes(base.Peers)
		}
	}

	// Peer removals by numeric NodeID (map back to the known peer's StableID).
	if len(raw.PeersRemoved) > 0 {
		removed := make(map[int64]bool, len(raw.PeersRemoved))
		for _, id := range raw.PeersRemoved {
			removed[id] = true
		}
		kept := make([]Node, 0, len(base.Peers))
		for _, p := range base.Peers {
			if p.NodeID != 0 && removed[p.NodeID] {
				deltaChanged = true
				continue
			}
			kept = append(kept, p)
		}
		base.Peers = kept
	}

	// Classify the event.
	hasDelta := len(raw.PeersChanged) > 0 || len(raw.PeersRemoved) > 0 || len(patches) > 0
	kind := EventDelta
	switch {
	case seeded && !hasDelta && !stateChanged && !selfChanged:
		kind = EventInitialStatus
	case stateChanged:
		kind = EventState
	case raw.State != nil && !hasDelta && raw.SelfChange == nil:
		kind = EventState
	case selfChanged:
		kind = EventSelfChange
	}

	// If nothing at all was carried (an empty notification), do not surface
	// a snapshot to re-apply.
	var snapshot *Status
	if seeded || stateChanged || deltaChanged || selfChanged {
		snapshot = base
	}
	return &WatchEvent{Kind: kind, Snapshot: snapshot}, snapshot, nil
}

// cloneStatus copies st (deep enough: Peers slice is copied).
func cloneStatus(st *Status) *Status {
	if st == nil {
		return nil
	}
	cp := *st
	cp.Peers = append([]Node(nil), st.Peers...)
	return &cp
}

// nodeEqual reports whether two normalized nodes are identical for the
// fields the watch stream cares about (used only to avoid surfacing no-op
// self-change events; peers are compared the same way).
func nodeEqual(a, b Node) bool {
	if a.ID != b.ID || a.NodeID != b.NodeID || a.HostName != b.HostName ||
		a.DNSName != b.DNSName || a.OS != b.OS || a.Online != b.Online ||
		a.Active != b.Active || a.CurAddr != b.CurAddr || a.Relay != b.Relay ||
		a.ExitNode != b.ExitNode || a.ExitNodeOption != b.ExitNodeOption ||
		!a.LastSeen.Equal(b.LastSeen) || !a.Created.Equal(b.Created) ||
		len(a.IPs) != len(b.IPs) || len(a.Tags) != len(b.Tags) {
		return false
	}
	for i := range a.IPs {
		if a.IPs[i] != b.IPs[i] {
			return false
		}
	}
	for i := range a.Tags {
		if a.Tags[i] != b.Tags[i] {
			return false
		}
	}
	return true
}

// normalizeNetworkMap converts a legacy netmap.NetworkMap document into the
// normalized Status, using base for backend state / tailnet metadata.
func normalizeNetworkMap(raw *rawNetworkMap, base *Status) *Status {
	st := cloneStatus(base)
	if st == nil {
		st = &Status{}
	}
	if raw.Domain != "" && st.TailnetName == "" {
		st.TailnetName = strings.TrimSpace(raw.Domain)
	}
	if raw.SelfNode != nil {
		n := normalizeTailcfgNode(*raw.SelfNode, st)
		if n.ID != "" {
			n.IsSelf = true
			st.Self = n
		}
	}
	peers := make([]Node, 0, len(raw.Peers))
	seenID := map[string]bool{}
	for _, rn := range raw.Peers {
		n := normalizeTailcfgNode(rn, st)
		if n.ID == "" || seenID[n.ID] {
			continue
		}
		n.IsSelf = false
		seenID[n.ID] = true
		peers = append(peers, n)
	}
	sortNodes(peers)
	st.Peers = peers
	return st
}

// normalizeTailcfgNode converts a tailcfg.Node JSON value into a Node.
func normalizeTailcfgNode(rn rawTailcfgNode, base *Status) Node {
	ips := make([]string, 0, len(rn.Addresses))
	seenIP := map[string]bool{}
	for _, pfx := range rn.Addresses {
		ip := prefixAddr(pfx)
		if ip == "" || seenIP[ip] {
			continue
		}
		seenIP[ip] = true
		ips = append(ips, ip)
	}
	if len(ips) == 0 {
		for _, pfx := range rn.AllowedIPs {
			ip := prefixAddr(pfx)
			if ip == "" || seenIP[ip] {
				continue
			}
			seenIP[ip] = true
			ips = append(ips, ip)
		}
	}
	osName, hostname := "", ""
	if rn.Hostinfo != nil {
		osName = rn.Hostinfo.OS
		hostname = rn.Hostinfo.Hostname
	}
	raw := rawNode{
		ID:           strings.TrimSpace(rn.StableID),
		NodeID:       rn.ID,
		PublicKey:    strings.TrimSpace(rn.Key),
		HostName:     hostname,
		DNSName:      rn.Name,
		OS:           osName,
		TailscaleIPs: ips,
		Online:       rn.Online != nil && *rn.Online,
		LastSeen:     rn.LastSeen,
		Tags:         rn.Tags,
		Created:      rn.Created,
	}
	backendState := ""
	if base != nil {
		backendState = base.BackendState
	}
	return normalizeNode(raw, "", false, backendState)
}

// prefixAddr extracts the IP from a "100.x.y.z/32" prefix or bare address.
func prefixAddr(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return ""
		}
		s = p.Addr().String()
	}
	if _, err := netip.ParseAddr(s); err != nil {
		return ""
	}
	return s
}

// Watch subscribes to tailscaled's watch-ipn-bus stream and calls onEvent for
// every initial status / peer delta / state change until ctx is canceled, the
// stream ends, or an error occurs. Events are delivered synchronously in
// stream order on the calling goroutine.
//
// onEvent receives a WatchEvent whose Snapshot is the complete view after
// applying the notification (nil when the notification carried nothing to
// apply). The caller should apply it through the same reconcile path used for
// polled status. If onEvent returns an error the watch stops and returns it.
//
// Watch returns nil when ctx is canceled (clean shutdown). Any other return
// means the stream ended or failed and the caller should reconnect with
// backoff.
func (c *Client) Watch(ctx context.Context, onEvent func(WatchEvent) error) error {
	socket := c.SocketPath
	if socket == "" {
		socket = DefaultSocketPath
	}
	dialTimeout := c.Timeout
	if dialTimeout <= 0 {
		dialTimeout = DefaultTimeout
	}
	transport := &http.Transport{
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: dialTimeout}
			return d.DialContext(dctx, "unix", socket)
		},
		// LocalAPI is a local unix socket; never use an HTTP proxy.
		Proxy:             nil,
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	// No http.Client.Timeout: the watch is a long-lived stream; only the
	// request context bounds it.
	client := &http.Client{Transport: transport}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://%s%s?mask=%d", LocalAPIHost, WatchPath, watchMask), nil)
	if err != nil {
		return fmt.Errorf("tailnet: build watch request: %w", err)
	}
	req.Host = LocalAPIHost
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("tailnet: watch-ipn-bus: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg != "" {
			return fmt.Errorf("tailnet: watch-ipn-bus returned HTTP %d: %s", resp.StatusCode, msg)
		}
		return fmt.Errorf("tailnet: watch-ipn-bus returned HTTP %d", resp.StatusCode)
	}

	// Deliver events as they arrive: tailscaled writes one JSON object per
	// line (json.Encoder.Encode + Flush); json.Decoder tolerates whitespace
	// and newlines and yields one object per Decode call.
	dec := json.NewDecoder(resp.Body)
	var prev *Status
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, io.EOF) {
				return errors.New("tailnet: watch-ipn-bus stream ended")
			}
			return fmt.Errorf("tailnet: watch-ipn-bus stream: %w", err)
		}
		ev, next, perr := ParseWatchNotify(prev, raw)
		if perr != nil {
			// Malformed document: end the stream so the caller reconnects
			// and reseeds from a fresh InitialStatus instead of keeping a
			// corrupted view.
			return perr
		}
		if next != nil {
			prev = next
		}
		if ev == nil || ev.Snapshot == nil {
			continue
		}
		if onEvent != nil {
			if err := onEvent(*ev); err != nil {
				return err
			}
		}
	}
}
