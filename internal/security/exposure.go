package security

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
)

// Exposure scoring weights and risk thresholds (documented in
// docs/phase3-notes.md).
const (
	ScoreHighPerMapping   = 40
	ScoreMediumPerMapping = 15
	ScoreLowPerMapping    = 2
	ScoreMax              = 100
	RiskThresholdHigh     = 60
	RiskThresholdMedium   = 25
)

// Sensitive external ports: exposing these on the WAN is high risk.
var sensitiveExternalPorts = map[int]string{
	21: "FTP", 22: "SSH", 23: "Telnet", 25: "SMTP", 80: "HTTP", 111: "rpcbind",
	135: "MSRPC", 139: "NetBIOS", 443: "HTTPS", 445: "SMB", 1433: "MSSQL",
	2049: "NFS", 2375: "Docker API", 2376: "Docker API (TLS)", 3306: "MySQL",
	3389: "RDP", 5432: "PostgreSQL", 5900: "VNC", 6379: "Redis", 8080: "HTTP 代理/管理",
	8443: "HTTPS 管理", 9200: "Elasticsearch", 11211: "Memcached", 27017: "MongoDB",
	3999: "管理端口",
}

// Sensitive local listening ports (for the informational "exposed but no
// mapping visible locally" list).
var sensitiveLocalPorts = map[int]string{
	21: "ftp", 22: "ssh", 23: "telnet", 25: "smtp", 80: "http", 111: "rpcbind",
	135: "msrpc", 139: "netbios", 443: "https", 445: "smb", 1433: "mssql",
	2049: "nfs", 2080: "管理面板", 2375: "docker-api", 2376: "docker-api-tls",
	3306: "mysql", 3389: "rdp", 3999: "管理端口", 5432: "postgresql", 5900: "vnc",
	6379: "redis", 8080: "http-alt", 8443: "https-alt", 9200: "elasticsearch",
	11211: "memcached", 18080: "lantern", 27017: "mongodb",
}

// mediumLocalPorts are additional ports that are risky but not "high".
var mediumExternalPorts = map[int]string{
	53: "DNS", 3000: "Web 管理", 5000: "Web 管理", 8000: "HTTP 管理", 9000: "Web 管理",
	10000: "Webmin", 32400: "Plex",
}

// ExposureMapping is one UPnP mapping evaluated by the self-check.
type ExposureMapping struct {
	Protocol       string   `json:"protocol"`
	ExternalPort   int      `json:"external_port"`
	InternalIP     string   `json:"internal_ip"`
	InternalPort   int      `json:"internal_port"`
	Description    string   `json:"description"`
	Owned          bool     `json:"owned"`
	Listening      bool     `json:"listening"`
	Deletable      bool     `json:"deletable"`
	ToolOwned      bool     `json:"tool_owned"`
	Risk           string   `json:"risk"`
	Notes          []string `json:"notes"`
	Recommendation string   `json:"recommendation"`
}

// LocalListener is one local listening socket in the exposure snapshot.
type LocalListener struct {
	Proto     string `json:"proto"` // tcp | udp
	Bind      string `json:"bind"`  // 0.0.0.0 | :: | specific ip
	Port      int    `json:"port"`
	Sensitive bool   `json:"sensitive"`
	Service   string `json:"service"`
	Note      string `json:"note"`
}

// ExposureVM is the compact counts block of the exposure snapshot.
type ExposureVM struct {
	UPnPEntries    int `json:"upnp_entries"`
	ExposedEntries int `json:"exposed_entries"`
	HighRisk       int `json:"high_risk"`
	MediumRisk     int `json:"medium_risk"`
	ToolOwned      int `json:"tool_owned"`
}

// ExposureSummary is the aggregate summary of the exposure snapshot.
type ExposureSummary struct {
	Risk                string   `json:"risk"`
	Score               int      `json:"score"`
	ExposedMappings     int      `json:"exposed_mappings"`
	HighRisk            int      `json:"high_risk"`
	SensitiveLocalPorts []int    `json:"sensitive_local_ports"`
	Recommendations     []string `json:"recommendations"`
}

// ProbeResult describes the optional external probe (LANTERN_EXPOSURE_PROBE_URL).
type ProbeResult struct {
	URL       string `json:"url"`
	Status    int    `json:"status"`
	Title     string `json:"title,omitempty"`
	Error     string `json:"error,omitempty"`
	CheckedAt int64  `json:"checked_at"`
}

// ExposureSnapshot is the GET /api/security/exposure payload.
type ExposureSnapshot struct {
	Available      bool              `json:"available"`
	Reason         string            `json:"reason"`
	CheckedAt      int64             `json:"checked_at"`
	PublicIP       string            `json:"public_ip"`
	UPnPAvailable  bool              `json:"upnp_available"`
	VM             ExposureVM        `json:"vm"`
	Mappings       []ExposureMapping `json:"mappings"`
	LocalListeners []LocalListener   `json:"local_listeners"`
	Summary        ExposureSummary   `json:"summary"`
	Notes          []string          `json:"notes"`
	Probe          *ProbeResult      `json:"probe,omitempty"`
}

// ProcSocket is one parsed listening socket from /proc/net/{tcp,tcp6,udp,udp6}.
type ProcSocket struct {
	Proto string
	Bind  string
	Port  int
}

// ParseProcNet parses /proc/net/tcp, tcp6, udp or udp6 content and returns
// the listening/bound sockets: state 0A (TCP LISTEN) or 07 (UDP bound).
// Loopback and multicast binds are dropped; IPv4-mapped IPv6 addresses are
// normalized to IPv4. Bind is "0.0.0.0", "::" or the specific IP.
func ParseProcNet(content, proto, stateHex string) []ProcSocket {
	stateHex = strings.ToUpper(strings.TrimSpace(stateHex))
	out := []ProcSocket{}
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
				continue
			}
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if stateHex != "" && strings.ToUpper(fields[3]) != stateHex {
			continue
		}
		addrHex, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		port64, perr := strconv.ParseUint(portHex, 16, 16)
		if perr != nil {
			continue
		}
		bind, ok := parseProcBind(addrHex)
		if !ok || bind == "" {
			continue
		}
		out = append(out, ProcSocket{Proto: proto, Bind: bind, Port: int(port64)})
	}
	return out
}

// parseProcBind converts a /proc/net address hex field (8 chars IPv4 or 32
// chars IPv6) into a bind string. Empty means "filter this socket out".
func parseProcBind(hexStr string) (string, bool) {
	switch len(hexStr) {
	case 8:
		raw := make([]byte, 4)
		for i := 0; i < 4; i++ {
			b, err := strconv.ParseUint(hexStr[i*2:i*2+2], 16, 8)
			if err != nil {
				return "", false
			}
			raw[3-i] = byte(b)
		}
		addr, ok := netip.AddrFromSlice(raw)
		if !ok {
			return "", false
		}
		if addr.IsUnspecified() {
			return "0.0.0.0", true
		}
		if addr.IsLoopback() || addr.IsMulticast() {
			return "", false
		}
		return addr.String(), true
	case 32:
		ip, ok := parseProcIPv6Hex(hexStr)
		if !ok {
			return "", false
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return "", false
		}
		if addr.Is4In6() {
			v4 := addr.Unmap()
			if v4.IsUnspecified() {
				return "0.0.0.0", true
			}
			if v4.IsLoopback() || v4.IsMulticast() {
				return "", false
			}
			return v4.String(), true
		}
		if addr.IsUnspecified() {
			return "::", true
		}
		if addr.IsLoopback() || addr.IsMulticast() || addr.IsLinkLocalUnicast() {
			return "", false
		}
		return addr.String(), true
	}
	return "", false
}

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

// ReadProcListeners parses /proc/net/{tcp,tcp6,udp,udp6} in dir (missing files
// are skipped) and returns the deduplicated listening sockets.
func ReadProcListeners(dir string, readFile func(string) ([]byte, error)) []ProcSocket {
	if readFile == nil {
		readFile = os.ReadFile
	}
	if dir == "" {
		dir = "/proc/net"
	}
	var all []ProcSocket
	for _, spec := range []struct{ proto, file, state string }{
		{"tcp", "tcp", "0A"}, {"tcp", "tcp6", "0A"},
		{"udp", "udp", "07"}, {"udp", "udp6", "07"},
	} {
		data, err := readFile(filepath.Join(dir, spec.file))
		if err != nil {
			continue
		}
		all = append(all, ParseProcNet(string(data), spec.proto, spec.state)...)
	}
	seen := map[string]bool{}
	out := make([]ProcSocket, 0, len(all))
	for _, s := range all {
		key := fmt.Sprintf("%s|%s|%d", s.Proto, s.Bind, s.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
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

// localIPv4Set returns this host's non-loopback IPv4 addresses (or the
// override when non-nil).
func (s *Service) localIPv4Set() map[string]bool {
	if s.opts.LocalIPs != nil {
		set := map[string]bool{}
		for _, ip := range s.opts.LocalIPs {
			if a, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil && a.Is4() {
				set[a.String()] = true
			}
		}
		return set
	}
	set := map[string]bool{}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsUnspecified() && !v4.IsLinkLocalUnicast() {
				set[v4.String()] = true
			}
		}
	}
	if s.opts.SelfIP != "" {
		if a, err := netip.ParseAddr(s.opts.SelfIP); err == nil && a.Is4() {
			set[a.String()] = true
		}
	}
	return set
}

// isToolOwned reports whether a mapping looks like it belongs to a known
// P2P/overlay tool (Tailscale, ZeroTier, etc.).
func isToolOwned(desc string) bool {
	d := strings.ToLower(strings.TrimSpace(desc))
	for _, marker := range []string{"tailscale", "zerotier", "zero tier", "wireguard", "openvpn", "syncthing", "frp", "ngrok"} {
		if strings.Contains(d, marker) {
			return true
		}
	}
	return false
}

// evaluateMappings builds the evaluated mapping list and VM block from raw
// mappings and local listeners (pure function for tests).
func evaluateMappings(raw []MappingView, localIPv4s map[string]bool, listeners []ProcSocket) ([]ExposureMapping, ExposureVM) {
	// (proto, port) → set of bind addresses listening there.
	type key struct {
		proto string
		port  int
	}
	binds := map[key]map[string]bool{}
	for _, l := range listeners {
		k := key{strings.ToLower(l.Proto), l.Port}
		if binds[k] == nil {
			binds[k] = map[string]bool{}
		}
		binds[k][l.Bind] = true
	}
	vm := ExposureVM{UPnPEntries: len(raw)}
	out := make([]ExposureMapping, 0, len(raw))
	for _, m := range raw {
		proto := strings.ToUpper(strings.TrimSpace(m.Protocol))
		if proto != "TCP" && proto != "UDP" {
			proto = "TCP"
		}
		lproto := strings.ToLower(proto)
		em := ExposureMapping{
			Protocol:     proto,
			ExternalPort: m.ExternalPort,
			InternalIP:   m.InternalIP,
			InternalPort: m.InternalPort,
			Description:  m.Description,
			Owned:        m.Owned,
			Deletable:    m.Deletable,
			Notes:        []string{},
		}
		targetLocal := localIPv4s[m.InternalIP]
		if targetLocal {
			// Listening: this host has a socket on (proto, internalPort) bound
			// to the wildcard address or to the mapping's internal IP.
			set := binds[key{lproto, m.InternalPort}]
			em.Listening = set["0.0.0.0"] || set["::"] || set[m.InternalIP]
		} else {
			em.Notes = append(em.Notes, "内部目标不是本机（"+m.InternalIP+"），本机无法确认其监听状态")
		}
		tool := isToolOwned(m.Description)
		em.ToolOwned = tool

		// Risk classification: sensitive external port → high; known
		// management/medium port or stale mapping (target is local but no
		// listener) → medium; known P2P tool mapping / ordinary mapping → low.
		risk := RiskLow
		var rec string
		if svc, sensitive := sensitiveExternalPorts[m.ExternalPort]; sensitive {
			risk = RiskHigh
			em.Notes = append(em.Notes, fmt.Sprintf("外部端口 %d（%s）为敏感/高风险端口", m.ExternalPort, svc))
			rec = fmt.Sprintf("公网暴露 %s 端口风险高：如非必要请删除该映射，或限制来源 IP/启用认证", svc)
		} else if svc, med := mediumExternalPorts[m.ExternalPort]; med {
			risk = RiskMedium
			em.Notes = append(em.Notes, fmt.Sprintf("外部端口 %d（%s）为常见服务管理端口", m.ExternalPort, svc))
			rec = "确认该服务确实需要公网访问；否则建议删除映射或启用鉴权"
		}
		if tool {
			em.Notes = append(em.Notes, "Tailscale/ZeroTier 自动穿透映射")
		}
		if targetLocal && !em.Listening {
			if risk == RiskLow {
				risk = RiskMedium
			}
			em.Notes = append(em.Notes, "本机未监听对应内部端口，映射可能已失效但仍占用外部端口")
			if rec == "" {
				rec = "内部目标端口无监听，建议清理这条失效映射"
			}
		}
		if m.ExternalPort <= 0 || m.ExternalPort > 65535 {
			risk = RiskMedium
			em.Notes = append(em.Notes, "外部端口异常")
		}
		em.Risk = risk
		em.Recommendation = rec
		switch risk {
		case RiskHigh:
			vm.HighRisk++
		case RiskMedium:
			vm.MediumRisk++
		}
		if tool {
			vm.ToolOwned++
		}
		vm.ExposedEntries++
		out = append(out, em)
	}
	return out, vm
}

// scoreExposure computes the exposure score and risk level from evaluated
// mappings.
func scoreExposure(mappings []ExposureMapping) (score int, risk string) {
	for _, m := range mappings {
		switch m.Risk {
		case RiskHigh:
			score += ScoreHighPerMapping
		case RiskMedium:
			score += ScoreMediumPerMapping
		case RiskLow:
			score += ScoreLowPerMapping
		}
	}
	if score > ScoreMax {
		score = ScoreMax
	}
	switch {
	case score >= RiskThresholdHigh:
		risk = RiskHigh
	case score >= RiskThresholdMedium:
		risk = RiskMedium
	case score > 0:
		risk = RiskLow
	default:
		risk = RiskNone
	}
	return score, risk
}

// localListeners collects the local wildcard listeners and flags sensitive
// ports. Only sockets bound to 0.0.0.0/:: (potentially reachable from other
// interfaces) are listed.
func localListeners(listeners []ProcSocket) ([]LocalListener, []int) {
	out := []LocalListener{}
	sensitive := []int{}
	seenSens := map[int]bool{}
	for _, l := range listeners {
		wildcard := l.Bind == "0.0.0.0" || l.Bind == "::" || l.Bind == "[::]"
		if !wildcard {
			continue
		}
		svc, sens := sensitiveLocalPorts[l.Port]
		bind := l.Bind
		if bind == "[::]" {
			bind = "::"
		}
		ll := LocalListener{
			Proto: l.Proto, Bind: bind, Port: l.Port, Sensitive: sens, Service: svc,
		}
		if sens {
			ll.Note = "本机监听，是否公网可达取决于光猫端口映射/DMZ"
			if !seenSens[l.Port] {
				seenSens[l.Port] = true
				sensitive = append(sensitive, l.Port)
			}
		}
		out = append(out, ll)
	}
	sort.Ints(sensitive)
	return out, sensitive
}

// CheckExposure runs a fresh public-exposure self-check (UPnP mappings +
// local listening sockets), persists it, broadcasts an SSE event when the
// risk level changed, and returns the snapshot. It does not touch the
// internet (except the optional LANTERN_EXPOSURE_PROBE_URL when configured).
func (s *Service) CheckExposure(ctx context.Context) (ExposureSnapshot, error) {
	s.exposureMu.Lock()
	defer s.exposureMu.Unlock()
	if ctx.Err() != nil {
		return ExposureSnapshot{}, ctx.Err()
	}
	snap := s.collectExposure(ctx)
	prevRisk := ""
	if prev, ok, err := s.loadExposure(ctx); err == nil && ok {
		prevRisk = prev.Summary.Risk
	}
	s.mu.Lock()
	if prevRisk == "" {
		prevRisk = s.lastExposureRisk
	}
	s.lastExposureRisk = snap.Summary.Risk
	s.mu.Unlock()
	doc, err := json.Marshal(snap)
	if err != nil {
		return snap, err
	}
	if err := s.store.SaveExposureSnapshot(ctx, string(doc)); err != nil {
		s.log.Warn("security: save exposure snapshot failed", "err", err)
	}
	if prevRisk != "" && prevRisk != snap.Summary.Risk {
		s.broadcastExposureRisk(prevRisk, snap)
	}
	return snap, nil
}

func (s *Service) collectExposure(ctx context.Context) ExposureSnapshot {
	now := s.now().Unix()
	snap := ExposureSnapshot{
		Available:      true,
		CheckedAt:      now,
		Mappings:       []ExposureMapping{},
		LocalListeners: []LocalListener{},
		Notes:          []string{},
	}
	localIPs := s.localIPv4Set()
	listeners := ReadProcListeners(s.opts.ProcNetDir, os.ReadFile)

	// UPnP mappings.
	var raw []MappingView
	if s.opts.UPnP == nil {
		snap.UPnPAvailable = false
		snap.Reason = "UPnP 未启用，仅检查本机监听端口"
		snap.Notes = append(snap.Notes, "UPnP 服务未启用：无法枚举路由器端口映射，结果仅含本机监听视角。")
	} else {
		uctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		mappings, avail, reason := s.opts.UPnP.ExposureMappings(uctx)
		cancel()
		snap.UPnPAvailable = avail
		if !avail {
			snap.Reason = reason
			snap.Notes = append(snap.Notes, "UPnP 路由器不可用："+reason+"；结果仅含本机监听视角。")
		}
		raw = mappings
	}
	if s.opts.UPnP != nil {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		snap.PublicIP = s.opts.UPnP.PublicIP(pctx)
		cancel()
	}

	mappings, vm := evaluateMappings(raw, localIPs, listeners)
	snap.Mappings = mappings
	snap.VM = vm
	ll, sensPorts := localListeners(listeners)
	snap.LocalListeners = ll
	score, risk := scoreExposure(mappings)
	snap.Summary = ExposureSummary{
		Risk:                risk,
		Score:               score,
		ExposedMappings:     len(mappings),
		HighRisk:            vm.HighRisk,
		SensitiveLocalPorts: sensPorts,
		Recommendations:     []string{},
	}
	if snap.Summary.SensitiveLocalPorts == nil {
		snap.Summary.SensitiveLocalPorts = []int{}
	}
	recs := snap.Summary.Recommendations
	recs = append(recs, "公网无需访问的服务请不要保留映射")
	if vm.HighRisk > 0 {
		recs = append(recs, fmt.Sprintf("检测到 %d 条高风险映射（敏感外网端口），建议优先清理或限制访问来源", vm.HighRisk))
	}
	if vm.MediumRisk > 0 {
		recs = append(recs, fmt.Sprintf("有 %d 条映射指向未监听或管理类端口，请确认是否仍然需要", vm.MediumRisk))
	}
	if vm.ToolOwned > 0 {
		recs = append(recs, "Tailscale/ZeroTier 自动穿透映射由对应工具维护，如不再使用该工具可在原设备退出后清理")
	}
	if len(sensPorts) > 0 {
		recs = append(recs, fmt.Sprintf("本机有 %d 个敏感端口在通配地址监听，请确认光猫未对其做端口转发/DMZ，并尽量只监听必要地址", len(sensPorts)))
	}
	snap.Summary.Recommendations = recs

	snap.Notes = append(snap.Notes,
		"本自检基于 x99 本地视角（UPnP 映射 + 本机监听端口），无法从公网侧验证运营商/光猫防火墙是否放行；如提供外部回调验证可另行扩展",
	)
	if len(listeners) > 0 {
		snap.Notes = append(snap.Notes,
			fmt.Sprintf("检测到本机通配监听端口 %d 个（来自 /proc/net/{tcp,tcp6,udp,udp6}）；容器 host 网络下反映宿主监听，进程名不可见。", len(ll)))
	}

	// Optional external probe (only when explicitly configured).
	if url := strings.TrimSpace(s.opts.ExposureProbeURL); url != "" {
		snap.Probe = s.runProbe(ctx, url)
	}
	return snap
}

// runProbe performs a single GET against the configured probe URL (e.g. a
// self-hosted external echo endpoint). 3s timeout, no redirects, body capped.
func (s *Service) runProbe(ctx context.Context, url string) *ProbeResult {
	res := &ProbeResult{URL: url, CheckedAt: s.now().Unix()}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, url, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	client := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	res.Title = extractHTMLTitle(string(body))
	return res
}

func extractHTMLTitle(s string) string {
	lower := strings.ToLower(s)
	start := strings.Index(lower, "<title>")
	if start < 0 {
		return ""
	}
	start += len("<title>")
	end := strings.Index(lower[start:], "</title>")
	if end < 0 {
		return ""
	}
	title := strings.TrimSpace(s[start : start+end])
	if len(title) > 120 {
		title = title[:120]
	}
	return title
}

func (s *Service) loadExposure(ctx context.Context) (ExposureSnapshot, bool, error) {
	doc, ok, err := s.store.LoadExposureSnapshot(ctx)
	if err != nil || !ok {
		return ExposureSnapshot{}, false, err
	}
	var snap ExposureSnapshot
	if err := json.Unmarshal([]byte(doc), &snap); err != nil {
		return ExposureSnapshot{}, false, nil
	}
	if snap.Mappings == nil {
		snap.Mappings = []ExposureMapping{}
	}
	if snap.LocalListeners == nil {
		snap.LocalListeners = []LocalListener{}
	}
	if snap.Summary.SensitiveLocalPorts == nil {
		snap.Summary.SensitiveLocalPorts = []int{}
	}
	if snap.Summary.Recommendations == nil {
		snap.Summary.Recommendations = []string{}
	}
	if snap.Notes == nil {
		snap.Notes = []string{}
	}
	return snap, true, nil
}

// Exposure returns the latest persisted snapshot, running a fresh check when
// none exists yet.
func (s *Service) Exposure(ctx context.Context) (ExposureSnapshot, error) {
	if snap, ok, err := s.loadExposure(ctx); err == nil && ok {
		return snap, nil
	}
	return s.CheckExposure(ctx)
}

func (s *Service) broadcastExposureRisk(prevRisk string, snap ExposureSnapshot) {
	if s.center == nil {
		return
	}
	now := s.now().Unix()
	s.center.Broadcast(notify.Event{
		Type: notify.EventSecurity,
		Payload: map[string]any{
			"kind": KindExposureRiskChange, "severity": severityForRisk(snap.Summary.Risk),
			"title": fmt.Sprintf("公网暴露风险变化：%s → %s", prevRisk, snap.Summary.Risk),
			"detail": fmt.Sprintf("暴露自检风险级别由 %s 变为 %s（评分 %d，映射 %d 条）",
				prevRisk, snap.Summary.Risk, snap.Summary.Score, snap.VM.UPnPEntries),
			"prev_risk": prevRisk, "risk": snap.Summary.Risk, "score": snap.Summary.Score,
			"at": now, "ts": now,
		},
		At: now,
	})
	// Also record a low-severity informational event? No: exposure risk is a
	// posture change, surfaced via SSE + status.exposure only.
}

func severityForRisk(risk string) string {
	switch risk {
	case RiskHigh:
		return SeverityHigh
	case RiskMedium:
		return SeverityMedium
	case RiskLow:
		return SeverityLow
	}
	return SeverityInfo
}

var _ = scanner.IsZeroMAC
