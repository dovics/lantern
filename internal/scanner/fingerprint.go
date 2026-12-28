package scanner

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultFingerprintPorts are the TCP ports probed during device fingerprinting
// (discovery scans only, never per liveness round). The original 33 ports cover
// printers, NAS / file sharing, remote administration, Apple lockdown/AirPlay,
// Google Cast, media servers, MQTT and typical management UIs; the added ports
// cover common dev/admin dashboards (3000/3001/8081/8088/8090/9000/9001/9090/
// 9091/10000/18080), Proxmox (8006/9000 filtered), VNC (5901), RTSP cameras
// (554/8554), Ollama (11434), MongoDB (27017), APT (8080 already), Kubernetes
// API (6443/9042 for Cassandra), printer IPP-over-TLS (631 already), Chrome
// DevTools (9222), Cockpit (9090), Home Assistant (8123), MinIO (9000), Pi-hole
// (8080/53), common range mappings (30000, 49155-49160) and more. The total is
// kept well under 100 so startup discovery stays fast (350ms per port, bounded
// per-host concurrency).
var DefaultFingerprintPorts = []int{
	22, 80, 88, 139, 443, 445, 515, 548, 554, 631,
	1883, 2869, 3000, 3001, 3389, 3689, 4533,
	5000, 5001, 5002, 5353, 5900, 5901, 5985, 62078,
	7000, 7001, 8006, 8008, 8009, 8080, 8081, 8088, 8090, 8096, 8123,
	8443, 8554, 8880, 8883, 8888, 9000, 9001, 9042, 9090, 9091, 9100,
	9222, 9443, 10000, 11434, 18080, 27017, 30000, 32400,
	49152, 49153, 49154, 49155, 49156, 49157, 49158, 49159, 49160,
}

// FingerprintResult is the lightweight TCP/HTTP fingerprint of one host.
type FingerprintResult struct {
	IP        string     `json:"ip"`
	OpenPorts []int      `json:"open_ports"`
	HTTP      []HTTPHint `json:"http,omitempty"`
	Err       error      `json:"-"`
}

// Fingerprinter performs bounded, short-timeout TCP connect checks and
// header-only HTTP probes against known LAN devices. It is meant to be run
// once during a discovery scan (startup / manual), not in the probe loop.
type Fingerprinter struct {
	Ports     []int
	Timeout   time.Duration
	MaxHosts  int
	UserAgent string
}

// defaultHTTPProbePorts are the plain-HTTP management ports probed for headers
// / <title> when they answered a TCP connect. TLS-only ports (443, 5001, 8443,
// 9443) are intentionally excluded: plain HTTP probes against them fail and
// self-signed HTTPS certificates are not accepted.
var defaultHTTPProbePorts = []int{
	80, 631, 2869, 3000, 3001, 5000, 5002, 8006, 8008, 8080, 8081, 8088, 8090,
	8096, 8123, 8880, 8888, 9000, 9001, 9090, 9091, 10000, 11434, 18080, 27017,
	30000,
}

// NewFingerprinter returns a fingerprinter using DefaultFingerprintPorts and a
// 350ms per-port timeout.
func NewFingerprinter() *Fingerprinter {
	return &Fingerprinter{Ports: DefaultFingerprintPorts, Timeout: 350 * time.Millisecond, MaxHosts: 128, UserAgent: "LANtern/1.0"}
}

// Fingerprint probes ip's ports concurrently and returns the open ports plus
// header-only HTTP hints from plain-HTTP candidates. It never authenticates,
// never follows redirects and never reads more than 1 KiB of a body.
func (f *Fingerprinter) Fingerprint(ctx context.Context, ip string) FingerprintResult {
	res := FingerprintResult{IP: ip, OpenPorts: []int{}}
	if _, ok := ParseIdentityIP(ip); !ok {
		return res
	}
	ports := f.Ports
	if len(ports) == 0 {
		ports = DefaultFingerprintPorts
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 350 * time.Millisecond
	}
	type attempt struct {
		port int
		ok   bool
	}
	results := make(chan attempt, len(ports))
	dialCtx, cancel := context.WithTimeout(ctx, timeout+300*time.Millisecond)
	defer cancel()
	// Bound the per-host concurrency so a large custom port list (or the
	// expanded default list) cannot spawn hundreds of thousands of sockets.
	sem := make(chan struct{}, 256)
	var wg sync.WaitGroup
	for _, port := range ports {
		wg.Add(1)
		go func(port int) {
			defer wg.Done()
			defer func() { <-sem }()
			sem <- struct{}{}
			if dialCtx.Err() != nil {
				return
			}
			d := net.Dialer{Timeout: timeout}
			conn, err := d.DialContext(dialCtx, "tcp4", net.JoinHostPort(ip, strconv.Itoa(port)))
			if err != nil {
				return
			}
			_ = conn.Close()
			results <- attempt{port: port, ok: true}
		}(port)
	}
	wg.Wait()
	close(results)
	for a := range results {
		if a.ok {
			res.OpenPorts = append(res.OpenPorts, a.port)
		}
	}
	sort.Ints(res.OpenPorts)

	// Header-only HTTP probe on plain-HTTP candidates that answered.
	httpPorts := defaultHTTPProbePorts
	var openSet = map[int]bool{}
	for _, p := range res.OpenPorts {
		openSet[p] = true
	}
	var httpWg sync.WaitGroup
	var mu sync.Mutex
	for _, p := range httpPorts {
		if !openSet[p] {
			continue
		}
		httpWg.Add(1)
		go func(port int) {
			defer httpWg.Done()
			if hint, ok := f.probeHTTP(dialCtx, ip, port); ok {
				mu.Lock()
				res.HTTP = append(res.HTTP, hint)
				mu.Unlock()
			}
		}(p)
	}
	httpWg.Wait()
	sort.Slice(res.HTTP, func(i, j int) bool { return res.HTTP[i].Port < res.HTTP[j].Port })
	return res
}

// FingerprintWithPorts is Fingerprint with an explicit port list (used for
// quick rescans with custom ports). The HTTP header probe still applies to the
// well-known plain-HTTP candidates plus the ports from the list that are in
// that candidate set; extra custom ports are only TCP-checked.
func (f *Fingerprinter) FingerprintWithPorts(ctx context.Context, ip string, ports []int) FingerprintResult {
	if len(ports) == 0 {
		return f.Fingerprint(ctx, ip)
	}
	f2 := *f
	f2.Ports = ports
	return f2.Fingerprint(ctx, ip)
}

// ProbeHTTPHints runs the header-only HTTP probe against every open port in
// openPorts that is a known plain-HTTP candidate, on the given IP. It is used
// after a rescan / full port scan to refresh http_title/http_server/http_port.
func (f *Fingerprinter) ProbeHTTPHints(ctx context.Context, ip string, openPorts []int) []HTTPHint {
	if len(openPorts) == 0 {
		return nil
	}
	openSet := map[int]bool{}
	for _, p := range openPorts {
		openSet[p] = true
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 350 * time.Millisecond
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()
	var hints []HTTPHint
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range defaultHTTPProbePorts {
		if !openSet[p] {
			continue
		}
		wg.Add(1)
		go func(port int) {
			defer wg.Done()
			if hint, ok := f.probeHTTP(dialCtx, ip, port); ok {
				mu.Lock()
				hints = append(hints, hint)
				mu.Unlock()
			}
		}(p)
	}
	wg.Wait()
	sort.Slice(hints, func(i, j int) bool { return hints[i].Port < hints[j].Port })
	return hints
}

// FingerprintMany probes multiple hosts with bounded concurrency.
func (f *Fingerprinter) FingerprintMany(ctx context.Context, ips []string) []FingerprintResult {
	if len(ips) == 0 {
		return nil
	}
	maxHosts := f.MaxHosts
	if maxHosts <= 0 {
		maxHosts = 128
	}
	if len(ips) > maxHosts {
		ips = ips[:maxHosts]
	}
	out := make([]FingerprintResult, len(ips))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i, ip := range ips {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, ip string) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i] = f.Fingerprint(ctx, ip)
		}(i, ip)
	}
	wg.Wait()
	return out
}

var httpTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// probeHTTP issues one GET / to http://ip:port/, reads only headers and at
// most 1 KiB of the body, and extracts status/Server/realm/title.
func (f *Fingerprinter) probeHTTP(ctx context.Context, ip string, port int) (HTTPHint, bool) {
	hint := HTTPHint{Port: port}
	client := &http.Client{
		Timeout: 500 * time.Millisecond,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DisableKeepAlives: true,
			Proxy:             nil,
		},
	}
	ua := f.UserAgent
	if ua == "" {
		ua = "LANtern/1.0"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s:%d/", ip, port), nil)
	if err != nil {
		return hint, false
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	if err != nil {
		return hint, false
	}
	defer resp.Body.Close()
	hint.Status = resp.StatusCode
	hint.Server = strings.TrimSpace(resp.Header.Get("Server"))
	if auth := resp.Header.Get("WWW-Authenticate"); auth != "" {
		if m := regexp.MustCompile(`(?i)realm="([^"]*)"`).FindStringSubmatch(auth); len(m) == 2 {
			hint.Realm = strings.TrimSpace(m[1])
		}
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if m := httpTitleRe.FindSubmatch(body); len(m) == 2 {
		hint.Title = strings.TrimSpace(strings.Join(strings.Fields(string(m[1])), " "))
	}
	if hint.Server == "" && hint.Realm == "" && hint.Title == "" && hint.Status == 0 {
		return hint, false
	}
	return hint, true
}

// --- reverse DNS ---

// ReverseDNSResolver resolves PTR names for LAN IPs with short timeouts. It
// tries the preferred server (typically the router at 192.168.1.1) first and
// falls back to the system resolver when configured.
type ReverseDNSResolver struct {
	// Servers are tried in order (e.g. ["192.168.1.1"]) with Timeout each.
	Servers []string
	Timeout time.Duration
	// UseSystem enables a final lookup with the host resolver.
	UseSystem bool
}

// LookupPTR returns the short hostname for ip (trailing dot stripped and the
// domain suffix removed when the name is a FQDN), or "" when no PTR exists.
func (r *ReverseDNSResolver) LookupPTR(ctx context.Context, ip string) string {
	if _, ok := ParseIdentityIP(ip); !ok {
		return ""
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	for _, srv := range r.Servers {
		res := &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{Timeout: timeout}
				return d.DialContext(ctx, "udp", net.JoinHostPort(srv, "53"))
			},
		}
		lctx, cancel := context.WithTimeout(ctx, timeout)
		names, err := res.LookupAddr(lctx, ip)
		cancel()
		if err == nil {
			if n := cleanPTRName(names); n != "" {
				return n
			}
		}
	}
	if r.UseSystem {
		lctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		names, err := net.DefaultResolver.LookupAddr(lctx, ip)
		if err == nil {
			return cleanPTRName(names)
		}
	}
	return ""
}

// LookupPTRMany resolves a batch concurrently.
func (r *ReverseDNSResolver) LookupPTRMany(ctx context.Context, ips []string) map[string]string {
	out := map[string]string{}
	if len(ips) == 0 {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, ip := range ips {
		wg.Add(1)
		sem <- struct{}{}
		go func(ip string) {
			defer wg.Done()
			defer func() { <-sem }()
			if name := r.LookupPTR(ctx, ip); name != "" {
				mu.Lock()
				out[ip] = name
				mu.Unlock()
			}
		}(ip)
	}
	wg.Wait()
	return out
}

func cleanPTRName(names []string) string {
	for _, raw := range names {
		n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if n == "" {
			continue
		}
		// Drop generic router-provided placeholders.
		if n == "_gateway" || strings.HasSuffix(n, ".in-addr.arpa") {
			continue
		}
		if i := strings.IndexByte(n, '.'); i > 0 {
			n = n[:i]
		}
		if n != "" {
			return n
		}
	}
	return ""
}

// --- NetBIOS NBSTAT ---

// netbiosNodeStatus builds an NBSTAT (node status) query for the wildcard name.
func netbiosNodeStatus(txid uint16) []byte {
	pkt := make([]byte, 0, 50)
	pkt = append(pkt, byte(txid>>8), byte(txid))
	pkt = append(pkt, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0)
	pkt = append(pkt, 32) // encoded length of 16-byte NetBIOS name
	// '*' + 15 NULs, each byte split into two nibbles + 'A'
	raw := make([]byte, 16)
	raw[0] = '*'
	for _, b := range raw {
		pkt = append(pkt, 'A'+(b>>4), 'A'+(b&0x0f))
	}
	pkt = append(pkt, 0)
	pkt = append(pkt, 0, 0x21, 0, 1) // type NBSTAT, class INET
	return pkt
}

// ParseNetBIOSNodeStatus extracts the first WORKSTATION (0x00) or UNIQUE
// computer name from an NBSTAT response.
func ParseNetBIOSNodeStatus(raw []byte) string {
	if len(raw) < 57 {
		return ""
	}
	// Header (12) + question name (34) + type/class/ttl/rdlength (10) =>
	// answer starts at 56; byte 56 is the name count.
	qd := int(raw[4])<<8 | int(raw[5])
	an := int(raw[6])<<8 | int(raw[7])
	if an == 0 {
		return ""
	}
	off := 12
	// Skip questions.
	for i := 0; i < qd && off < len(raw); i++ {
		for off < len(raw) && raw[off] != 0 {
			if raw[off]&0xc0 == 0xc0 {
				off += 2
				goto qdone
			}
			off += int(raw[off]) + 1
		}
		off++
	qdone:
		off += 4
	}
	// Skip answer name + type/class/ttl/rdlength (10 bytes) to RDATA.
	off = skipDNSName(raw, off)
	if off+10 > len(raw) {
		return ""
	}
	off += 10
	if off >= len(raw) {
		return ""
	}
	count := int(raw[off])
	off++
	var fallback string
	for i := 0; i < count && off+18 <= len(raw); i++ {
		entry := raw[off : off+18]
		name := strings.TrimRight(string(entry[:15]), " \x00")
		suffix := entry[15]
		off += 18
		if name == "" || strings.HasPrefix(name, "\x00") {
			continue
		}
		// Strip a trailing workgroup suffix "<00>" style junk.
		name = strings.TrimSpace(name)
		if suffix == 0x00 {
			return name
		}
		if suffix == 0x20 && fallback == "" {
			fallback = name
		}
	}
	return fallback
}

func skipDNSName(raw []byte, off int) int {
	for off < len(raw) {
		l := int(raw[off])
		if l == 0 {
			return off + 1
		}
		if l&0xc0 == 0xc0 {
			return off + 2
		}
		off += 1 + l
	}
	return off
}

// NetBIOSLookup sends an NBSTAT query to ip:137 and parses the host name. It
// blocks up to timeout (default 400ms) and returns "" on timeout/error.
func NetBIOSLookup(ctx context.Context, ip string, timeout time.Duration) string {
	if _, ok := ParseIdentityIP(ip); !ok {
		return ""
	}
	if timeout <= 0 {
		timeout = 400 * time.Millisecond
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "udp4", net.JoinHostPort(addr.String(), "137"))
	if err != nil {
		return ""
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write(netbiosNodeStatus(uint16(time.Now().UnixNano()))); err != nil {
		return ""
	}
	buf := make([]byte, 1024)
	n, err := conn.Read(buf)
	if err != nil {
		return ""
	}
	return ParseNetBIOSNodeStatus(buf[:n])
}

// NetBIOSLookupMany queries several hosts concurrently.
func NetBIOSLookupMany(ctx context.Context, ips []string, timeout time.Duration) map[string]string {
	out := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, ip := range ips {
		wg.Add(1)
		sem <- struct{}{}
		go func(ip string) {
			defer wg.Done()
			defer func() { <-sem }()
			if name := NetBIOSLookup(ctx, ip, timeout); name != "" {
				mu.Lock()
				out[ip] = name
				mu.Unlock()
			}
		}(ip)
	}
	wg.Wait()
	return out
}
