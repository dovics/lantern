// Package tailnet reads the local Tailscale daemon's status through its
// LocalAPI over the Unix socket (tailscaled.sock).
//
// Why LocalAPI instead of scanning 100.64.0.0/10: tailscale0 is a
// point-to-point interface (each peer is a /32) and tailscaled installs the
// peer routes in policy-routing tables, not the main routing table. ARP /
// neighbor discovery and subnet sweeps over the tailnet address range
// therefore do not work. The status endpoint already knows every peer's
// address, hostname, OS and online flag, and reading it is local-only (no
// packets, no network access).
//
// The package is deliberately small and dependency-free: net/http over a
// custom unix DialContext, standard library JSON.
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
	"os"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultSocketPath is where tailscaled exposes its LocalAPI on Linux.
	DefaultSocketPath = "/var/run/tailscale/tailscaled.sock"
	// LocalAPIHost is the Host header tailscaled expects for LocalAPI
	// requests (the socket path in URL form is not resolvable).
	LocalAPIHost = "local-tailscaled.sock"
	// StatusPath is the LocalAPI status endpoint.
	StatusPath = "/localapi/v0/status"
	// DefaultTimeout bounds one LocalAPI request.
	DefaultTimeout = 2 * time.Second
	// maxBodyBytes bounds the status JSON we are willing to read.
	maxBodyBytes = 8 << 20
)

// BackendStateRunning is the tailscaled BackendState value when the node is
// connected and the peer status is meaningful.
const BackendStateRunning = "Running"

// Client talks to the tailscaled LocalAPI over a Unix socket.
type Client struct {
	// SocketPath is the tailscaled Unix socket path.
	SocketPath string
	// Timeout bounds a single status request (default 2s).
	Timeout time.Duration
}

// NewClient returns a Client for socketPath (DefaultSocketPath when empty).
func NewClient(socketPath string) *Client {
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	return &Client{SocketPath: socketPath, Timeout: DefaultTimeout}
}

// Node is one normalized tailnet node (Self or Peer).
type Node struct {
	// ID is the stable node id (Peer.ID, e.g. "nPeer00000000001"). Used as
	// the device key inside LANtern (tailnet_id).
	ID string `json:"id"`
	// NodeID is Tailscale's numeric per-tailnet node ID (tailcfg.NodeID). It
	// is only used to map watch-ipn-bus PeersRemoved entries back to StableID;
	// device identity stays keyed on ID.
	NodeID int64 `json:"node_id,omitempty"`
	// PublicKey is the node's public key ("nodekey:...").
	PublicKey string `json:"public_key,omitempty"`
	// HostName is the display hostname. Tailscale reports "localhost" for
	// some iOS clients; in that case the first DNSName label is used instead.
	HostName string `json:"hostname"`
	// DNSName is the MagicDNS name without the trailing dot.
	DNSName string `json:"dns_name,omitempty"`
	// OS is the value reported by Tailscale: linux, windows, macOS, iOS,
	// android, ...
	OS string `json:"os,omitempty"`
	// IPs are all TailscaleIPs in the order reported (100.x first, then
	// IPv6).
	IPs []string `json:"ips,omitempty"`
	// IPv4 is the preferred tailnet IPv4 address (100.64.0.0/10), if any.
	IPv4 string `json:"ipv4,omitempty"`
	// IPv6 is the first tailnet IPv6 address, if any.
	IPv6   string `json:"ipv6,omitempty"`
	Online bool   `json:"online"`
	Active bool   `json:"active"`
	// LastSeen is the last time Tailscale saw the node; zero when unknown
	// (online peers often report the zero time).
	LastSeen      time.Time `json:"last_seen,omitzero"`
	LastHandshake time.Time `json:"last_handshake,omitzero"`
	CurAddr       string    `json:"cur_addr,omitempty"`
	Relay         string    `json:"relay,omitempty"`
	Tags          []string  `json:"tags,omitempty"`
	// ExitNode reports whether this node is currently used as an exit node.
	ExitNode bool `json:"exit_node,omitempty"`
	// ExitNodeOption reports whether this node advertises itself as a
	// possible exit node.
	ExitNodeOption bool `json:"exit_node_option,omitempty"`
	// IsSelf is true for the local node running LANtern.
	IsSelf bool `json:"is_self,omitempty"`
	// Created is when the node was registered in the tailnet (the Self entry
	// carries it in tailscaled's status); zero when unknown.
	Created time.Time `json:"created,omitzero"`
}

// PrimaryIP returns the best address to show as the device IP: the preferred
// IPv4 (100.x), else the IPv6 address, else "".
func (n Node) PrimaryIP() string {
	if n.IPv4 != "" {
		return n.IPv4
	}
	if n.IPv6 != "" {
		return n.IPv6
	}
	if len(n.IPs) > 0 {
		return n.IPs[0]
	}
	return ""
}

// Status is the normalized subset of tailscaled's /localapi/v0/status.
type Status struct {
	Version         string `json:"version,omitempty"`
	BackendState    string `json:"backend_state"`
	MagicDNSSuffix  string `json:"magic_dns_suffix,omitempty"`
	TailnetName     string `json:"tailnet_name,omitempty"`
	TailnetStableID string `json:"tailnet_stable_id,omitempty"`
	Self            Node   `json:"self"`
	// Peers are the other nodes in the tailnet (never includes Self),
	// sorted deterministically by IPv4/IP then hostname then ID.
	Peers []Node `json:"peers"`
}

// Running reports whether tailscaled is connected and the status is
// authoritative for online flags.
func (s *Status) Running() bool {
	return s != nil && s.BackendState == BackendStateRunning
}

// PeerNodes returns the peer nodes (excluding Self).
func (s *Status) PeerNodes() []Node {
	if s == nil {
		return nil
	}
	return s.Peers
}

// OnlinePeerCount returns how many peers are online.
func (s *Status) OnlinePeerCount() int {
	n := 0
	for _, p := range s.Peers {
		if p.Online {
			n++
		}
	}
	return n
}

// --- raw JSON shapes (PascalCase fields as emitted by tailscaled) ---

type rawStatus struct {
	Version        string             `json:"Version"`
	BackendState   string             `json:"BackendState"`
	MagicDNSSuffix string             `json:"MagicDNSSuffix"`
	Self           rawNode            `json:"Self"`
	Peer           map[string]rawNode `json:"Peer"`
	CurrentTailnet *rawTailnet        `json:"CurrentTailnet"`
}

type rawTailnet struct {
	Name            string `json:"Name"`
	StableID        string `json:"StableID"`
	MagicDNSSuffix  string `json:"MagicDNSSuffix"`
	MagicDNSEnabled bool   `json:"MagicDNSEnabled"`
}

type rawNode struct {
	ID             string    `json:"ID"`
	NodeID         int64     `json:"NodeID"`
	PublicKey      string    `json:"PublicKey"`
	HostName       string    `json:"HostName"`
	DNSName        string    `json:"DNSName"`
	OS             string    `json:"OS"`
	TailscaleIPs   []string  `json:"TailscaleIPs"`
	Online         bool      `json:"Online"`
	Active         bool      `json:"Active"`
	LastSeen       time.Time `json:"LastSeen"`
	LastHandshake  time.Time `json:"LastHandshake"`
	CurAddr        string    `json:"CurAddr"`
	Relay          string    `json:"Relay"`
	Tags           []string  `json:"Tags"`
	ExitNode       bool      `json:"ExitNode"`
	ExitNodeOption bool      `json:"ExitNodeOption"`
	Created        time.Time `json:"Created"`
}

// Status fetches and normalizes /localapi/v0/status from tailscaled.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	socket := c.SocketPath
	if socket == "" {
		socket = DefaultSocketPath
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	transport := &http.Transport{
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			d.Timeout = timeout
			return d.DialContext(dctx, "unix", socket)
		},
		// LocalAPI is a local unix socket; never use an HTTP proxy.
		Proxy:               nil,
		DisableKeepAlives:   true,
		MaxIdleConns:        0,
		IdleConnTimeout:     time.Second,
		TLSHandshakeTimeout: timeout,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport, Timeout: timeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+LocalAPIHost+StatusPath, nil)
	if err != nil {
		return nil, fmt.Errorf("tailnet: build request: %w", err)
	}
	// tailscaled LocalAPI requires the magic Host header.
	req.Host = LocalAPIHost
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tailnet: localapi: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("tailnet: read localapi status: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg != "" {
			return nil, fmt.Errorf("tailnet: localapi returned HTTP %d: %s", resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("tailnet: localapi returned HTTP %d", resp.StatusCode)
	}
	st, err := ParseStatus(body)
	if err != nil {
		return nil, err
	}
	return st, nil
}

// ParseStatus parses a raw /localapi/v0/status JSON document into the
// normalized Status.
func ParseStatus(data []byte) (*Status, error) {
	var raw rawStatus
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("tailnet: decode status: %w", err)
	}
	return normalizeStatus(&raw), nil
}

func normalizeStatus(raw *rawStatus) *Status {
	st := &Status{
		Version:        strings.TrimSpace(raw.Version),
		BackendState:   strings.TrimSpace(raw.BackendState),
		MagicDNSSuffix: strings.TrimRight(strings.TrimSpace(raw.MagicDNSSuffix), "."),
	}
	if raw.CurrentTailnet != nil {
		st.TailnetName = strings.TrimSpace(raw.CurrentTailnet.Name)
		st.TailnetStableID = strings.TrimSpace(raw.CurrentTailnet.StableID)
		if st.MagicDNSSuffix == "" {
			st.MagicDNSSuffix = strings.TrimRight(strings.TrimSpace(raw.CurrentTailnet.MagicDNSSuffix), ".")
		}
	}
	if hasNodeData(raw.Self) {
		st.Self = normalizeNode(raw.Self, "", true, st.BackendState)
	}

	peers := make([]Node, 0, len(raw.Peer))
	seenID := map[string]bool{}
	for key, rn := range raw.Peer {
		if !hasNodeData(rn) {
			continue
		}
		n := normalizeNode(rn, key, false, st.BackendState)
		if n.ID == "" || seenID[n.ID] {
			continue
		}
		seenID[n.ID] = true
		peers = append(peers, n)
	}
	sortNodes(peers)
	st.Peers = peers
	return st
}

// sortNodes orders peers deterministically by primary IP, hostname, then ID.
func sortNodes(peers []Node) {
	sort.SliceStable(peers, func(i, j int) bool {
		a, b := peers[i], peers[j]
		ai, bi := a.PrimaryIP(), b.PrimaryIP()
		if ai != bi {
			x, xerr := netip.ParseAddr(ai)
			y, yerr := netip.ParseAddr(bi)
			if xerr == nil && yerr == nil {
				return x.Compare(y) < 0
			}
			return ai < bi
		}
		if a.HostName != b.HostName {
			return a.HostName < b.HostName
		}
		return a.ID < b.ID
	})
}

func hasNodeData(n rawNode) bool {
	return n.ID != "" || n.PublicKey != "" || n.HostName != "" || n.DNSName != "" || len(n.TailscaleIPs) > 0
}

func normalizeNode(rn rawNode, mapKey string, isSelf bool, backendState string) Node {
	id := strings.TrimSpace(rn.ID)
	if id == "" {
		id = strings.TrimSpace(rn.PublicKey)
	}
	if id == "" {
		id = strings.TrimSpace(mapKey)
	}
	dnsName := strings.TrimRight(strings.TrimSpace(rn.DNSName), ".")
	hostname := strings.TrimSpace(rn.HostName)
	if hostname == "" || strings.EqualFold(hostname, "localhost") {
		if label := firstDNSLabel(dnsName); label != "" {
			hostname = label
		} else {
			hostname = hostnameFallback(id)
		}
	}
	ips := make([]string, 0, len(rn.TailscaleIPs))
	seenIP := map[string]bool{}
	for _, rawIP := range rn.TailscaleIPs {
		ip := strings.TrimSpace(rawIP)
		if ip == "" || seenIP[ip] {
			continue
		}
		seenIP[ip] = true
		ips = append(ips, ip)
	}
	n := Node{
		ID:             id,
		NodeID:         rn.NodeID,
		PublicKey:      strings.TrimSpace(rn.PublicKey),
		HostName:       hostname,
		DNSName:        dnsName,
		OS:             strings.TrimSpace(rn.OS),
		IPs:            ips,
		Online:         rn.Online,
		Active:         rn.Active,
		LastSeen:       rn.LastSeen,
		LastHandshake:  rn.LastHandshake,
		CurAddr:        rn.CurAddr,
		Relay:          rn.Relay,
		Tags:           normalizeTags(rn.Tags),
		ExitNode:       rn.ExitNode,
		ExitNodeOption: rn.ExitNodeOption,
		IsSelf:         isSelf,
		Created:        rn.Created,
	}
	// Self is online whenever the backend is Running, even if the status
	// document omits Online for Self.
	if isSelf && backendState == BackendStateRunning {
		n.Online = true
	}
	for _, ipStr := range ips {
		addr, err := netip.ParseAddr(ipStr)
		if err != nil {
			continue
		}
		if addr.Is4() {
			if n.IPv4 == "" {
				n.IPv4 = ipStr
			}
			if isTailscaleIPv4(addr) && !isTailscaleIPv4(mustAddr(n.IPv4)) {
				n.IPv4 = ipStr
			}
		} else if addr.Is6() && !addr.Is4In6() {
			if n.IPv6 == "" {
				n.IPv6 = ipStr
			}
		}
	}
	return n
}

func mustAddr(s string) netip.Addr {
	a, _ := netip.ParseAddr(s)
	return a
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

func isTailscaleIPv4(a netip.Addr) bool {
	return a.IsValid() && a.Is4() && cgnatPrefix.Contains(a)
}

func firstDNSLabel(dnsName string) string {
	if dnsName == "" {
		return ""
	}
	label, _, _ := strings.Cut(dnsName, ".")
	return strings.TrimSpace(label)
}

func hostnameFallback(id string) string {
	if id == "" {
		return ""
	}
	if len(id) > 16 {
		return id[:16]
	}
	return id
}

func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// UnavailableReason turns a LocalAPI error into a short human-readable
// reason suitable for capabilities/system status.
func UnavailableReason(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOENT):
		return "Tailscale socket 不存在（宿主机未安装或未运行 Tailscale）: " + err.Error()
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "无权限访问 Tailscale socket: " + err.Error()
	case errors.Is(err, syscall.ECONNREFUSED):
		return "tailscaled 未运行（连接被拒绝）: " + err.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "Tailscale LocalAPI 请求超时: " + err.Error()
	}
	return "Tailscale LocalAPI 不可用: " + err.Error()
}
