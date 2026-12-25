package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

const (
	mdnsGroupV4 = "224.0.0.251"
)

// MDNSServiceTypes are the DNS-SD service types actively queried on startup
// and on manual scan. The meta-query collects every type announced on the LAN;
// the explicit list covers common home devices even when meta-answers are
// sparse (Phase 0 observed very sparse traffic).
var MDNSServiceTypes = []string{
	"_services._dns-sd._udp.local",
	"_http._tcp.local",
	"_https._tcp.local",
	"_workstation._tcp.local",
	"_companion-link._tcp.local",
	"_airplay._tcp.local",
	"_raop._tcp.local",
	"_ipp._tcp.local",
	"_printer._tcp.local",
	"_smb._tcp.local",
	"_googlecast._tcp.local",
	"_ssh._tcp.local",
	"_sftp-ssh._tcp.local",
	"_homekit._tcp.local",
	"_spotify-connect._tcp.local",
	"_androidtvremote2._tcp.local",
	"_rdlink._tcp.local",
	"_afpovertcp._tcp.local",
	"_device-info._tcp.local",
}

// MDNSSighting is one device-level finding derived from mDNS traffic.
type MDNSSighting struct {
	IP       string     `json:"ip"`
	Hostname string     `json:"hostname,omitempty"`
	Vendor   string     `json:"vendor,omitempty"`
	Services []string   `json:"services,omitempty"`
	Type     DeviceType `json:"type,omitempty"`
	Source   string     `json:"source"` // "mdns-passive" | "mdns-query"
}

// MDNS implements passive mDNS listening and active DNS-SD queries on the LAN
// interface. A single UDP socket bound to 5353 (with SO_REUSEADDR+SO_REUSEPORT
// so it coexists with avahi/systemd-resolved) is shared for receiving
// multicast and for sending queries.
type MDNS struct {
	Info InterfaceInfo
	Logf func(format string, args ...any)

	mu     sync.Mutex
	conn   *net.UDPConn
	pconn  *ipv4.PacketConn
	closed bool

	// resolver caches answers seen so far so PTR/SRV/TXT/A records can be
	// correlated across messages.
	resolveMu    sync.Mutex
	instance     map[string]srvCache // lower-case instance name -> SRV
	hostIPv4     map[string]string   // lower-case host name -> IPv4
	hostServices map[string][]string // lower-case host name -> service labels
}

type srvCache struct {
	Target string
	Port   uint16
}

// NewMDNS creates an mDNS component for the interface. Call Start to bind.
func NewMDNS(info InterfaceInfo) *MDNS {
	return &MDNS{
		Info:         info,
		instance:     map[string]srvCache{},
		hostIPv4:     map[string]string{},
		hostServices: map[string][]string{},
	}
}

// dialMulticast opens a UDP socket on group:port with SO_REUSEADDR and
// SO_REUSEPORT and joins the multicast group on the interface. Used by both
// mDNS (5353) and SSDP (1900).
func dialMulticast(info InterfaceInfo, group string, port int) (*net.UDPConn, *ipv4.PacketConn, error) {
	ifi, err := net.InterfaceByName(info.Name)
	if err != nil {
		return nil, nil, fmt.Errorf("interface %q: %w", info.Name, err)
	}
	lc := net.ListenConfig{Control: reusePortControl}
	pc, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return nil, nil, fmt.Errorf("bind udp4 :%d: %w", port, err)
	}
	udpConn, ok := pc.(*net.UDPConn)
	if !ok {
		pc.Close()
		return nil, nil, errors.New("unexpected packet conn type")
	}
	p := ipv4.NewPacketConn(udpConn)
	if err := p.SetControlMessage(ipv4.FlagInterface, true); err != nil {
		_ = err // optional; filtering falls back to no ifindex check
	}
	grp := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	if err := p.JoinGroup(ifi, grp); err != nil {
		grp2 := &net.UDPAddr{IP: net.ParseIP(group)}
		if err2 := p.JoinGroup(ifi, grp2); err2 != nil {
			udpConn.Close()
			return nil, nil, fmt.Errorf("join multicast %s on %s: %w", group, info.Name, err)
		}
	}
	_ = p.SetMulticastInterface(ifi)
	_ = p.SetMulticastTTL(255)
	_ = p.SetMulticastLoopback(true)
	return udpConn, p, nil
}

// Start binds the mDNS socket and joins 224.0.0.251 on the LAN interface.
func (m *MDNS) Start() error {
	conn, p, err := dialMulticast(m.Info, mdnsGroupV4, 5353)
	if err != nil {
		return fmt.Errorf("scanner: mDNS: %w", err)
	}
	m.mu.Lock()
	m.conn = conn
	m.pconn = p
	m.mu.Unlock()
	return nil
}

// Close closes the socket.
func (m *MDNS) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	if m.conn != nil {
		err := m.conn.Close()
		m.conn = nil
		return err
	}
	return nil
}

// Listen reads mDNS packets until ctx is canceled and calls onSighting for
// each device-level finding. It must be run after Start succeeded, in its own
// goroutine.
func (m *MDNS) Listen(ctx context.Context, onSighting func(MDNSSighting)) {
	m.mu.Lock()
	conn, p := m.conn, m.pconn
	m.mu.Unlock()
	if conn == nil || p == nil {
		return
	}
	go func() {
		<-ctx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()
	buf := make([]byte, 9000)
	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		n, cm, src, err := p.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		if cm != nil && cm.IfIndex != 0 && m.Info.Index != 0 && cm.IfIndex != m.Info.Index {
			continue
		}
		srcIP := srcIPv4(src)
		msg, perr := ParseMDNS(buf[:n])
		if perr != nil || msg == nil {
			continue
		}
		for _, s := range m.ingest(msg, srcIP, "mdns-passive") {
			onSighting(s)
		}
	}
}

func srcIPv4(src net.Addr) string {
	if src == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(src.String())
	if err != nil {
		host = src.String()
	}
	if ip, perr := netip.ParseAddr(host); perr == nil && !IsIgnoredIPv4(ip) {
		return ip.String()
	}
	return ""
}

func isServiceHostName(name string) bool {
	// Service types and instance names start with "_" or contain "._".
	return strings.HasPrefix(name, "_") || strings.Contains(name, "._")
}

// ingest updates internal caches from a parsed message and returns sightings
// for the source IP and for other IPs resolved via records.
func (m *MDNS) ingest(msg *MDNSMessage, srcIP, source string) []MDNSSighting {
	type agg struct {
		hostname string
		services []string
	}
	byIP := map[string]*agg{}
	get := func(ip string) *agg {
		a := byIP[ip]
		if a == nil {
			a = &agg{}
			byIP[ip] = a
		}
		return a
	}
	addSvc := func(ip, label string) {
		if label == "" || ip == "" {
			return
		}
		a := get(ip)
		a.services = MergeServices(a.services, []string{label})
	}
	setHost := func(ip, name string) {
		name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
		if ip == "" || name == "" || isServiceHostName(name) {
			return
		}
		display := strings.TrimSuffix(name, ".local")
		if display == "" {
			return
		}
		a := get(ip)
		if a.hostname == "" {
			a.hostname = display
		}
	}

	m.resolveMu.Lock()
	defer m.resolveMu.Unlock()

	// Collect SRV/TXT/PTR/A records.
	for _, rec := range msg.Records {
		switch rec.Type {
		case RecordSRV:
			if rec.SRV == nil || rec.Name == "" {
				continue
			}
			m.instance[rec.Name] = srvCache{Target: rec.SRV.Target, Port: rec.SRV.Port}
			svcLabel := ServiceLabel(ServiceTypeFromInstance(rec.Name))
			if svcLabel != "" {
				m.hostServices[rec.SRV.Target] = MergeServices(m.hostServices[rec.SRV.Target], []string{svcLabel})
				if ip := m.hostIPv4[rec.SRV.Target]; ip != "" {
					addSvc(ip, svcLabel)
					setHost(ip, rec.SRV.Target)
				}
			}
		case RecordPTR:
			if rec.PTR == "" || rec.Name == "_services._dns-sd._udp.local" {
				continue
			}
			svcLabel := ServiceLabel(rec.Name)
			inst := rec.PTR
			if c, ok := m.instance[inst]; ok {
				if ip := m.hostIPv4[c.Target]; ip != "" {
					addSvc(ip, svcLabel)
					setHost(ip, c.Target)
				}
			}
		case RecordA:
			if rec.A == "" || rec.Name == "" || isServiceHostName(rec.Name) {
				continue
			}
			m.hostIPv4[rec.Name] = rec.A
			for _, s := range m.hostServices[rec.Name] {
				addSvc(rec.A, s)
			}
			if rec.A == srcIP {
				setHost(rec.A, rec.Name)
			}
		case RecordTXT:
			svcLabel := ServiceLabel(ServiceTypeFromInstance(rec.Name))
			if c, ok := m.instance[rec.Name]; ok && svcLabel != "" {
				m.hostServices[c.Target] = MergeServices(m.hostServices[c.Target], []string{svcLabel})
				if ip := m.hostIPv4[c.Target]; ip != "" {
					addSvc(ip, svcLabel)
					setHost(ip, c.Target)
				}
			}
		}
	}

	// The source IP of a response is itself a live device: if it announced
	// service info about itself, credit the source.
	if srcIP != "" {
		if _, ok := byIP[srcIP]; !ok && m.hasHostForIP(srcIP) {
			get(srcIP)
		}
		if a := byIP[srcIP]; a != nil && a.hostname == "" {
			if h := m.hostIPv4ToName(srcIP); h != "" {
				a.hostname = h
			}
		}
	}

	out := make([]MDNSSighting, 0, len(byIP))
	for ip, a := range byIP {
		if ip == "" || (a.hostname == "" && len(a.services) == 0 && ip != srcIP) {
			continue
		}
		out = append(out, MDNSSighting{IP: ip, Hostname: a.hostname, Services: a.services, Source: source})
	}
	return out
}

func (m *MDNS) hasHostForIP(ip string) bool {
	for _, addr := range m.hostIPv4 {
		if addr == ip {
			return true
		}
	}
	return false
}

func (m *MDNS) hostIPv4ToName(ip string) string {
	for name, addr := range m.hostIPv4 {
		if addr == ip {
			return strings.TrimSuffix(name, ".local")
		}
	}
	return ""
}

// Query sends PTR queries for the standard service types (and the meta-query),
// then follow-up PTR queries for service types discovered via the meta-query,
// SRV/TXT queries for learned instances and A queries for SRV targets. It
// collects sightings from all responses during the window. It returns an error
// only if the socket is not open.
func (m *MDNS) Query(ctx context.Context, window time.Duration) ([]MDNSSighting, error) {
	m.mu.Lock()
	conn, p := m.conn, m.pconn
	m.mu.Unlock()
	if conn == nil || p == nil {
		return nil, fmt.Errorf("%w: mDNS socket not open", ErrCapabilityUnavailable)
	}
	if window <= 0 {
		window = 3 * time.Second
	}
	dst := &net.UDPAddr{IP: net.ParseIP(mdnsGroupV4), Port: 5353}
	send := func(pkt []byte) {
		_ = conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		_, _ = p.WriteTo(pkt, nil, dst)
	}

	coll := &queryCollector{byIP: map[string]*MDNSSighting{}, srcSeen: map[string]bool{}}
	coll.add = func(s MDNSSighting) {
		cur := coll.byIP[s.IP]
		if cur == nil {
			cur = &MDNSSighting{IP: s.IP, Source: s.Source}
			coll.byIP[s.IP] = cur
		}
		if s.Hostname != "" && cur.Hostname == "" {
			cur.Hostname = s.Hostname
		}
		cur.Services = MergeServices(cur.Services, s.Services)
	}

	deadline := time.Now().Add(window)

	// Initial PTR sweep.
	for _, svc := range MDNSServiceTypes {
		if pkt, err := BuildMDNSQuery(0, []string{svc}, dnsmessage.TypePTR, false); err == nil {
			send(pkt)
		}
	}

	followedUp := map[string]bool{}
	readCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	go func() {
		<-readCtx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()
	buf := make([]byte, 9000)
	lastFollowup := time.Now()
	for ctx.Err() == nil && time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		n, _, src, err := p.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if time.Since(lastFollowup) > 400*time.Millisecond {
					lastFollowup = time.Now()
					m.sendFollowups(send, coll, followedUp)
				}
				continue
			}
			break
		}
		srcIP := srcIPv4(src)
		msg, perr := ParseMDNS(buf[:n])
		if perr != nil || msg == nil {
			continue
		}
		for _, s := range m.ingest(msg, srcIP, "mdns-query") {
			coll.add(s)
		}
		for _, rec := range msg.Records {
			switch rec.Type {
			case RecordPTR:
				if rec.PTR == "" {
					continue
				}
				if rec.Name == "_services._dns-sd._udp.local" {
					// Meta answer: the PTR target is a service type.
					coll.types = MergeServices(coll.types, []string{rec.PTR})
				} else {
					coll.instances = MergeServices(coll.instances, []string{rec.PTR})
				}
			case RecordSRV:
				if rec.SRV != nil && rec.SRV.Target != "" {
					coll.targets = MergeServices(coll.targets, []string{rec.SRV.Target})
				}
			case RecordA:
				// If the source answered with an A record for itself, credit it.
				if rec.A == srcIP && srcIP != "" {
					coll.srcSeen[srcIP] = true
				}
			}
		}
		m.sendFollowups(send, coll, followedUp)
	}

	out := make([]MDNSSighting, 0, len(coll.byIP))
	for _, s := range coll.byIP {
		if s.Hostname == "" && len(s.Services) == 0 {
			continue
		}
		out = append(out, *s)
	}
	return out, nil
}

type queryCollector struct {
	byIP      map[string]*MDNSSighting
	add       func(MDNSSighting)
	instances []string
	types     []string
	targets   []string
	srcSeen   map[string]bool
}

func (m *MDNS) sendFollowups(send func([]byte), coll *queryCollector, followedUp map[string]bool) {
	// PTR queries for service types discovered through the meta-query.
	for _, svcType := range coll.types {
		key := "type:" + svcType
		if followedUp[key] {
			continue
		}
		followedUp[key] = true
		if pkt, err := BuildMDNSQuery(0, []string{svcType}, dnsmessage.TypePTR, false); err == nil {
			send(pkt)
		}
	}
	// SRV/TXT for each learned instance.
	for _, inst := range coll.instances {
		key := "srv:" + inst
		if followedUp[key] {
			continue
		}
		followedUp[key] = true
		for _, qt := range []dnsmessage.Type{dnsmessage.TypeSRV, dnsmessage.TypeTXT} {
			if pkt, err := BuildMDNSQuery(0, []string{inst}, qt, false); err == nil {
				send(pkt)
			}
		}
	}
	// A queries for SRV targets.
	for _, target := range coll.targets {
		key := "a:" + target
		if followedUp[key] || target == "" {
			continue
		}
		followedUp[key] = true
		if pkt, err := BuildMDNSQuery(0, []string{target}, dnsmessage.TypeA, false); err == nil {
			send(pkt)
		}
	}
}
