package metrics

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// Default IPv6 observation parameters.
const (
	DefaultIPv6Interval  = 600 * time.Second
	DefaultIPv6Retention = 30 * 24 * time.Hour
)

// Wildcard-sensitive ports: if the host has a global IPv6 address and a
// wildcard ([::]) listener on one of these, exposed_risk is "high".
var sensitiveV6Ports = map[int]bool{
	22: true, 80: true, 443: true, 3389: true, 445: true, 2080: true, 18080: true,
	21: true, 23: true, 3306: true, 5432: true, 6379: true, 5900: true,
}

// V6Address is one host IPv6 address with interface and scope.
type V6Address struct {
	Iface string `json:"iface"`
	Addr  string `json:"addr"`
	Scope string `json:"scope"` // global | ula | link_local
}

// V6Listener is one IPv6 listening socket (from /proc/net/{tcp,udp}6).
type V6Listener struct {
	Proto    string `json:"proto"` // tcp | udp
	Bind     string `json:"bind"`  // "[::]" or "[<addr>]"
	Port     int    `json:"port"`
	Wildcard bool   `json:"wildcard"`
}

// IPv6Host is the host-level portion of the snapshot.
type IPv6Host struct {
	GlobalAvailable      bool         `json:"global_available"`
	Addresses            []V6Address  `json:"addresses"`
	GlobalIPs            []string     `json:"global_ips"`
	Listening            []V6Listener `json:"listening"`
	ListeningWildcardCnt int          `json:"listening_wildcard_count"`
}

// IPv6Device is one device's observed IPv6 addresses matched by MAC.
type IPv6Device struct {
	DeviceID  int64    `json:"device_id"`
	Name      string   `json:"name"`
	IP        string   `json:"ip"`
	MAC       string   `json:"mac"`
	LinkLocal []string `json:"link_local"`
	Global    []string `json:"global"`
	ULA       []string `json:"ula"`
}

// IPv6Neighbor is a neighbor-table IPv6 address not matched to any device.
type IPv6Neighbor struct {
	MAC  string `json:"mac"`
	Addr string `json:"addr"`
}

// IPv6Summary is the aggregate exposure summary.
type IPv6Summary struct {
	DevicesWithGlobal    int    `json:"devices_with_global"`
	DevicesWithLinkLocal int    `json:"devices_with_link_local"`
	WildcardV6Listeners  int    `json:"wildcard_v6_listeners"`
	ExposedRisk          string `json:"exposed_risk"` // none | low | medium | high
}

// IPv6Snapshot is the JSON document stored in ipv6_snapshots and served by
// GET/POST /api/metrics/ipv6.
type IPv6Snapshot struct {
	Available       bool           `json:"available"`
	Reason          string         `json:"reason"`
	CheckedAt       int64          `json:"checked_at"`
	IntervalSec     int64          `json:"interval_sec"`
	Host            IPv6Host       `json:"host"`
	Devices         []IPv6Device   `json:"devices"`
	NeighborsMiss   []IPv6Neighbor `json:"neighbors_without_device"`
	Summary         IPv6Summary    `json:"summary"`
	Notes           []string       `json:"notes"`
	Recommendations []string       `json:"recommendations"`
}

// IPv6Collector produces a snapshot from the host. The default reads
// net.Interfaces, /proc/net/{tcp,udp}6, the IPv6 neighbor table and devices.
type IPv6Collector interface {
	Collect(ctx context.Context) IPv6Snapshot
}

// V6Neighbor is one IPv6 neighbor table entry (MAC → address).
type V6Neighbor struct {
	MAC   string
	Addr  string
	Iface string
	State string
}

// ipv6Collector is the default collector.
type ipv6Collector struct {
	store      *store.Store
	procNetDir string
	now        func() time.Time
	interval   time.Duration
	listIfaces func() ([]net.Interface, error)
	ifaceAddrs func(net.Interface) ([]net.Addr, error)
	listNeighs func() ([]V6Neighbor, error)
	readProc   func(path string) ([]byte, error)
}

func (c *ipv6Collector) Collect(ctx context.Context) IPv6Snapshot {
	now := c.now()
	snap := IPv6Snapshot{
		Available:   true,
		CheckedAt:   now.Unix(),
		IntervalSec: int64(c.interval / time.Second),
		Host: IPv6Host{
			Addresses: []V6Address{},
			GlobalIPs: []string{},
			Listening: []V6Listener{},
		},
		Devices:         []IPv6Device{},
		NeighborsMiss:   []IPv6Neighbor{},
		Notes:           []string{},
		Recommendations: []string{},
	}

	// 1. Host interfaces and address classification.
	var v6Addrs []V6Address
	seenAddr := map[string]bool{}
	if ifaces, err := c.listIfaces(); err == nil {
		for _, ifi := range ifaces {
			addrs, aerr := c.ifaceAddrs(ifi)
			if aerr != nil {
				continue
			}
			for _, a := range addrs {
				ipnet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip := ipnet.IP.To16()
				if ip == nil || ipnet.IP.To4() != nil {
					continue
				}
				addr, perr := netip.ParseAddr(ip.String())
				if perr != nil {
					continue
				}
				scope := classifyV6Scope(addr)
				if scope == "" {
					continue // loopback, link-local multicast, etc.
				}
				key := ifi.Name + "|" + addr.String()
				if seenAddr[key] {
					continue
				}
				seenAddr[key] = true
				a16 := addr.WithZone("").String()
				v6Addrs = append(v6Addrs, V6Address{Iface: ifi.Name, Addr: a16, Scope: scope})
				if scope == "global" {
					snap.Host.GlobalIPs = append(snap.Host.GlobalIPs, a16)
				}
			}
		}
	}
	sort.Slice(v6Addrs, func(i, j int) bool {
		if v6Addrs[i].Iface != v6Addrs[j].Iface {
			return v6Addrs[i].Iface < v6Addrs[j].Iface
		}
		return v6Addrs[i].Addr < v6Addrs[j].Addr
	})
	snap.Host.Addresses = v6Addrs
	snap.Host.GlobalAvailable = len(snap.Host.GlobalIPs) > 0
	sort.Strings(snap.Host.GlobalIPs)

	// 2. Host listening IPv6 sockets from /proc/net/{tcp,udp}6.
	var listeners []V6Listener
	for _, spec := range []struct {
		proto string
		file  string
		state string
	}{{"tcp", "tcp6", "0A"}, {"udp", "udp6", "07"}} {
		path := filepath.Join(c.procNetDir, spec.file)
		data, rerr := c.readProc(path)
		if rerr != nil {
			// A missing proc file (e.g. IPv6 disabled in kernel) is not fatal.
			continue
		}
		listeners = append(listeners, ParseProcNet6(string(data), spec.proto, spec.state)...)
	}
	listeners = dedupListeners(listeners)
	snap.Host.Listening = listeners
	for _, l := range listeners {
		if l.Wildcard {
			snap.Host.ListeningWildcardCnt++
		}
	}

	// 3. IPv6 neighbors and device matching.
	neighs, nerr := c.listNeighs()
	byMAC := map[string][]string{}
	neighborMACs := map[string]bool{}
	for _, n := range neighs {
		mac := strings.ToLower(strings.TrimSpace(n.MAC))
		addr, perr := netip.ParseAddr(n.Addr)
		if perr != nil || mac == "" || isUnusableMAC(mac) {
			continue
		}
		if addr.IsLoopback() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
			continue
		}
		a := addr.WithZone("").String()
		byMAC[mac] = appendUnique(byMAC[mac], a)
		neighborMACs[mac] = true
	}
	_ = nerr
	devices, derr := c.store.ListDevices(ctx)
	if derr != nil {
		snap.Reason = "读取设备列表失败: " + derr.Error()
	}
	matchedMAC := map[string]bool{}
	for _, d := range devices {
		if d.IsTailnet() {
			continue
		}
		mac := strings.ToLower(strings.TrimSpace(d.MAC))
		entry := IPv6Device{
			DeviceID: d.ID, Name: d.DisplayName(), IP: d.IP, MAC: mac,
			LinkLocal: []string{}, Global: []string{}, ULA: []string{},
		}
		if mac != "" {
			matchedMAC[mac] = true
			for _, a := range byMAC[mac] {
				addr, perr := netip.ParseAddr(a)
				if perr != nil {
					continue
				}
				switch classifyV6Scope(addr) {
				case "global":
					entry.Global = appendUnique(entry.Global, a)
				case "ula":
					entry.ULA = appendUnique(entry.ULA, a)
				case "link_local":
					entry.LinkLocal = appendUnique(entry.LinkLocal, a)
				}
			}
		}
		// The device's own IP may be IPv6 (not typical for LAN devices, but
		// included when present).
		if addr, perr := netip.ParseAddr(strings.TrimSpace(d.IP)); perr == nil && addr.Is6() {
			a := addr.WithZone("").String()
			switch classifyV6Scope(addr) {
			case "global":
				entry.Global = appendUnique(entry.Global, a)
			case "ula":
				entry.ULA = appendUnique(entry.ULA, a)
			case "link_local":
				entry.LinkLocal = appendUnique(entry.LinkLocal, a)
			}
		}
		if len(entry.LinkLocal) > 0 || len(entry.Global) > 0 || len(entry.ULA) > 0 {
			sort.Strings(entry.LinkLocal)
			sort.Strings(entry.Global)
			sort.Strings(entry.ULA)
			snap.Devices = append(snap.Devices, entry)
		}
	}
	// Devices sorted by device id (ListDevices order is gateway/ip; use id).
	sort.Slice(snap.Devices, func(i, j int) bool { return snap.Devices[i].DeviceID < snap.Devices[j].DeviceID })

	var miss []IPv6Neighbor
	for mac, addrs := range byMAC {
		if matchedMAC[mac] {
			continue
		}
		for _, a := range addrs {
			miss = append(miss, IPv6Neighbor{MAC: mac, Addr: a})
		}
	}
	sort.Slice(miss, func(i, j int) bool {
		if miss[i].MAC != miss[j].MAC {
			return miss[i].MAC < miss[j].MAC
		}
		return miss[i].Addr < miss[j].Addr
	})
	if miss != nil {
		snap.NeighborsMiss = miss
	}

	// 4. Summary.
	for _, d := range snap.Devices {
		if len(d.Global) > 0 {
			snap.Summary.DevicesWithGlobal++
		}
		if len(d.LinkLocal) > 0 {
			snap.Summary.DevicesWithLinkLocal++
		}
	}
	snap.Summary.WildcardV6Listeners = snap.Host.ListeningWildcardCnt
	snap.Summary.ExposedRisk = exposedRisk(snap.Host.GlobalAvailable, snap.Host.Listening)

	// 5. Notes and recommendations (internal perspective only).
	snap.Notes = append(snap.Notes, "仅从本机（x99）内部视角观测：ISP/光猫防火墙可能拦截入站 IPv6 连接，无法从内部验证公网可达性。")
	if !snap.Host.GlobalAvailable {
		snap.Notes = append(snap.Notes, "本机未检测到全局 IPv6 地址（2000::/3），当前无 IPv6 公网暴露面。")
	} else {
		snap.Notes = append(snap.Notes, fmt.Sprintf("本机存在 %d 个全局 IPv6 地址；通配监听 [::] 的套接字 %d 个。",
			len(snap.Host.GlobalIPs), snap.Host.ListeningWildcardCnt))
	}
	if snap.Host.ListeningWildcardCnt > 0 {
		snap.Notes = append(snap.Notes, "容器以 host 网络运行，/proc/net/tcp6、udp6 反映宿主机网络命名空间的 IPv6 监听；进程名不可见。")
	}
	snap.Recommendations = append(snap.Recommendations,
		"如无 IPv6 需求，可在光猫关闭 IPv6 或启用其防火墙，减少暴露面。",
		"若需使用 IPv6，请确认光猫/路由器入站防火墙默认拦截，并只对必要端口放行。")
	if snap.Summary.ExposedRisk == "high" {
		snap.Recommendations = append(snap.Recommendations,
			"检测到全局 IPv6 + 通配监听且包含常见敏感端口，建议尽快在光猫启用入站防火墙或改为仅监听指定地址。")
	}
	if snap.Summary.DevicesWithLinkLocal > 0 {
		snap.Recommendations = append(snap.Recommendations,
			"邻居表中的设备 IPv6 多为 fe80:: 链路本地地址，仅在局域网内有效，不构成公网暴露。")
	}
	return snap
}

func isUnusableMAC(mac string) bool {
	return scanner.IsZeroMAC(mac) || scanner.IsBroadcastMAC(mac) || scanner.IsMulticastMAC(mac)
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// classifyV6Scope returns "global", "ula", "link_local" or "" for addresses
// that should not be counted (loopback, multicast, unspecified, v4-mapped).
func classifyV6Scope(addr netip.Addr) string {
	if !addr.Is6() || addr.Is4In6() {
		return ""
	}
	addr = addr.WithZone("")
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() {
		return ""
	}
	switch {
	case isGlobalUnicastV6(addr):
		return "global"
	case isULAV6(addr):
		return "ula"
	case addr.IsLinkLocalUnicast():
		return "link_local"
	}
	return ""
}

// isGlobalUnicastV6 reports whether addr is in 2000::/3.
func isGlobalUnicastV6(addr netip.Addr) bool {
	b := addr.As16()
	return b[0]&0xe0 == 0x20
}

// isULAV6 reports whether addr is in fc00::/7 (includes Tailscale's fd7a::/..).
func isULAV6(addr netip.Addr) bool {
	b := addr.As16()
	return b[0]&0xfe == 0xfc
}

// ParseProcNet6 parses a /proc/net/tcp6 or udp6 dump and returns listening
// sockets for the given state ("0A" for TCP LISTEN, "07" for bound UDP):
// wildcard :: or specific global addresses; loopback and link-local are
// filtered out.
func ParseProcNet6(content, proto, stateHex string) []V6Listener {
	stateHex = strings.ToUpper(strings.TrimSpace(stateHex))
	out := []V6Listener{}
	sc := bufio.NewScanner(strings.NewReader(content))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if first {
			first = false
			if strings.HasPrefix(strings.ToLower(line), "sl") {
				continue // header
			}
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		// fields: sl local_address rem_address st ...
		local := fields[1]
		st := strings.ToUpper(fields[3])
		if stateHex != "" && st != stateHex {
			continue
		}
		addrHex, portHex, ok := strings.Cut(local, ":")
		if !ok || len(addrHex) != 32 {
			continue
		}
		port64, perr := strconv.ParseUint(portHex, 16, 16)
		if perr != nil {
			continue
		}
		addr, ok := parseProcIPv6Hex(addrHex)
		if !ok {
			continue
		}
		wildcard := addr == "::"
		if !wildcard {
			ip, perr := netip.ParseAddr(addr)
			if perr != nil {
				continue
			}
			if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
				continue
			}
			// Keep specific global/ULA binds only (loopback, link-local and
			// multicast were filtered above).
			if !isGlobalUnicastV6(ip) && !isULAV6(ip) {
				continue
			}
		}
		bind := "[" + addr + "]"
		out = append(out, V6Listener{Proto: proto, Bind: bind, Port: int(port64), Wildcard: wildcard})
	}
	return out
}

// parseProcIPv6Hex converts the 32-hex-char /proc/net address to a canonical
// IPv6 string. The kernel prints four 32-bit words in host byte order; each
// 8-hex-char group is byte-swapped to network order.
func parseProcIPv6Hex(hexStr string) (string, bool) {
	if len(hexStr) != 32 {
		return "", false
	}
	var raw [16]byte
	for w := 0; w < 4; w++ {
		word := hexStr[w*8 : (w+1)*8]
		for i := 0; i < 4; i++ {
			b, err := strconv.ParseUint(word[i*2:i*2+2], 16, 8)
			if err != nil {
				return "", false
			}
			raw[w*4+3-i] = byte(b)
		}
	}
	addr, ok := netip.AddrFromSlice(raw[:])
	if !ok {
		return "", false
	}
	return addr.WithZone("").String(), true
}

func dedupListeners(in []V6Listener) []V6Listener {
	seen := map[string]bool{}
	out := make([]V6Listener, 0, len(in))
	for _, l := range in {
		key := fmt.Sprintf("%s|%s|%d", l.Proto, l.Bind, l.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if out[i].Proto != out[j].Proto {
			return out[i].Proto < out[j].Proto
		}
		return out[i].Bind < out[j].Bind
	})
	return out
}

// exposedRisk classifies exposure:
//   - no global address -> "none"
//   - global and no wildcard listener -> "low"
//   - global and wildcard listener without sensitive ports -> "medium"
//   - global and wildcard listener on a sensitive port -> "high"
func exposedRisk(globalAvailable bool, listeners []V6Listener) string {
	if !globalAvailable {
		return "none"
	}
	wildcard := 0
	sensitive := false
	for _, l := range listeners {
		if !l.Wildcard {
			continue
		}
		wildcard++
		if sensitiveV6Ports[l.Port] {
			sensitive = true
		}
	}
	switch {
	case wildcard == 0:
		return "low"
	case sensitive:
		return "high"
	default:
		return "medium"
	}
}

// IPv6Service observes IPv6 exposure and stores snapshots.
type IPv6Service struct {
	svc       *Service
	store     *store.Store
	log       *slog.Logger
	now       func() time.Time
	opts      Options
	collector IPv6Collector

	mu     sync.Mutex // serializes collection/writes
	lastAt int64
	trigCh chan struct{}
}

func newIPv6Service(s *Service) *IPv6Service {
	v := &IPv6Service{
		svc: s, store: s.store, log: s.log, now: s.now, opts: s.opts,
		trigCh: make(chan struct{}, 1),
	}
	if s.opts.IPv6Collector != nil {
		v.collector = s.opts.IPv6Collector
	} else {
		v.collector = &ipv6Collector{
			store:      s.store,
			procNetDir: s.opts.ProcNetDir,
			now:        s.now,
			interval:   s.opts.IPv6Interval,
			listIfaces: net.Interfaces,
			ifaceAddrs: func(ifi net.Interface) ([]net.Addr, error) { return ifi.Addrs() },
			listNeighs: listIPv6Neighbors,
			readProc:   os.ReadFile,
		}
	}
	return v
}

// loop takes periodic snapshots.
func (v *IPv6Service) loop(ctx context.Context) {
	interval := v.opts.IPv6Interval
	if interval <= 0 {
		<-ctx.Done()
		return
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if _, err := v.Snapshot(ctx, false); err != nil && ctx.Err() == nil {
				v.log.Warn("metrics: ipv6 snapshot failed", "err", err)
			}
			timer.Reset(interval)
		case <-v.trigCh:
			if _, err := v.Snapshot(ctx, false); err != nil && ctx.Err() == nil {
				v.log.Warn("metrics: ipv6 snapshot failed", "err", err)
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(interval)
		}
	}
}

// IntervalSec returns the configured snapshot interval in seconds.
func (v *IPv6Service) IntervalSec() int64 { return int64(v.opts.IPv6Interval / time.Second) }

// Snapshot collects a fresh snapshot, stores it and broadcasts the metrics
// SSE event. manual=true returns errors instead of only logging them.
func (v *IPv6Service) Snapshot(ctx context.Context, manual bool) (IPv6Snapshot, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if ctx.Err() != nil {
		return IPv6Snapshot{}, ctx.Err()
	}
	var snap IPv6Snapshot
	func() {
		defer func() {
			if r := recover(); r != nil {
				snap = IPv6Snapshot{Available: false, Reason: fmt.Sprintf("采集异常: %v", r)}
			}
		}()
		snap = v.collector.Collect(ctx)
	}()
	// The snapshot timestamp is always the collection time from the
	// service's clock (collectors may run on a different clock in tests).
	snap.CheckedAt = v.now().Unix()
	if snap.IntervalSec == 0 {
		snap.IntervalSec = int64(v.opts.IPv6Interval / time.Second)
	}
	if snap.Host.Addresses == nil {
		snap.Host.Addresses = []V6Address{}
	}
	if snap.Host.GlobalIPs == nil {
		snap.Host.GlobalIPs = []string{}
	}
	if snap.Host.Listening == nil {
		snap.Host.Listening = []V6Listener{}
	}
	if snap.Devices == nil {
		snap.Devices = []IPv6Device{}
	}
	if snap.NeighborsMiss == nil {
		snap.NeighborsMiss = []IPv6Neighbor{}
	}
	if snap.Notes == nil {
		snap.Notes = []string{}
	}
	if snap.Recommendations == nil {
		snap.Recommendations = []string{}
	}
	doc, err := jsonMarshal(snap)
	if err != nil {
		return snap, err
	}
	if err := v.store.InsertIPv6Snapshot(ctx, snap.CheckedAt, string(doc)); err != nil {
		if manual {
			return snap, err
		}
		v.log.Warn("metrics: insert ipv6 snapshot", "err", err)
	}
	if cutoff := v.now().Add(-v.opts.IPv6Retention).Unix(); cutoff > 0 {
		_, _ = v.store.PurgeIPv6SnapshotsBefore(ctx, cutoff)
	}
	v.lastAt = snap.CheckedAt // v.mu is already held by Snapshot
	v.svc.broadcast("ipv6", snap.CheckedAt)
	return snap, nil
}

// Latest returns the latest stored snapshot; when none exists it generates
// one on the fly (manual=false).
func (v *IPv6Service) Latest(ctx context.Context) (IPv6Snapshot, error) {
	ts, doc, ok, err := v.store.LatestIPv6Snapshot(ctx)
	if err != nil {
		return IPv6Snapshot{}, err
	}
	if ok {
		var snap IPv6Snapshot
		if jerr := jsonUnmarshal([]byte(doc), &snap); jerr == nil && ts > 0 {
			// Ensure interval_sec reflects the current configuration.
			snap.IntervalSec = int64(v.opts.IPv6Interval / time.Second)
			return snap, nil
		}
	}
	return v.Snapshot(ctx, false)
}

// Available / unavailable snapshot helper (tests / unsupported platforms).
func unavailableIPv6Snapshot(now int64, interval int64, reason string) IPv6Snapshot {
	return IPv6Snapshot{
		Available: false, Reason: reason, CheckedAt: now, IntervalSec: interval,
		Host:    IPv6Host{Addresses: []V6Address{}, GlobalIPs: []string{}, Listening: []V6Listener{}},
		Devices: []IPv6Device{}, NeighborsMiss: []IPv6Neighbor{},
		Summary: IPv6Summary{ExposedRisk: "none"},
		Notes:   []string{reason}, Recommendations: []string{},
	}
}

func jsonMarshal(v any) ([]byte, error)   { return json.Marshal(v) }
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
