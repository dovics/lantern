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
	"_pdl-datastream._tcp.local",
	"_smb._tcp.local",
	"_googlecast._tcp.local",
	"_ssh._tcp.local",
	"_sftp-ssh._tcp.local",
	"_homekit._tcp.local",
	"_hap._tcp.local",
	"_spotify-connect._tcp.local",
	"_androidtvremote2._tcp.local",
	"_rdlink._tcp.local",
	"_afpovertcp._tcp.local",
	"_device-info._tcp.local",
	"_touch-able._tcp.local",
	"_appletv-v2._tcp.local",
	"_sleep-proxy._udp.local",
}

// MDNSSighting is one device-level finding derived from mDNS traffic.
type MDNSSighting struct {
	IP           string                `json:"ip"`
	Hostname     string                `json:"hostname,omitempty"`
	HostnameHint string                `json:"hostname_hint,omitempty"`
	Vendor       string                `json:"vendor,omitempty"`
	Model        string                `json:"model,omitempty"`
	Services     []string              `json:"services,omitempty"`
	MDNSServices []MDNSServiceInstance `json:"mdns_services,omitempty"`
	Type         DeviceType            `json:"type,omitempty"`
	Source       string                `json:"source"` // "mdns-passive" | "mdns-query"
}

// maxMDNSServiceInstances caps the deduplicated instance list stored per device.
const maxMDNSServiceInstances = 32

// MergeMDNSServices returns the union of existing and added service instances
// de-duplicated by (service, port, name) and capped at maxMDNSServiceInstances.
// Order is stable: existing entries first, then new ones in arrival order.
func MergeMDNSServices(existing, added []MDNSServiceInstance) []MDNSServiceInstance {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	out := make([]MDNSServiceInstance, 0, len(existing)+len(added))
	seen := map[string]bool{}
	add := func(list []MDNSServiceInstance) {
		for _, it := range list {
			svc := strings.ToLower(strings.TrimSpace(it.Service))
			name := strings.TrimSpace(it.Name)
			if svc == "" && name == "" {
				continue
			}
			port := it.Port
			if port < 0 || port > 65535 {
				port = 0
			}
			key := fmt.Sprintf("%s|%d|%s", svc, port, strings.ToLower(name))
			if seen[key] {
				continue
			}
			if len(out) >= maxMDNSServiceInstances {
				return
			}
			seen[key] = true
			out = append(out, MDNSServiceInstance{Service: svc, Port: port, Name: name})
		}
	}
	add(existing)
	add(added)
	if len(out) == 0 {
		return nil
	}
	return out
}

// instanceDisplayName returns the human-readable first label of a DNS-SD
// instance name ("Living Room._airplay._tcp.local" -> "Living Room").
func instanceDisplayName(instance string) string {
	s := strings.TrimSuffix(strings.TrimSpace(instance), ".")
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '.'); i > 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// serviceInstanceFrom builds a service instance from an SRV owner name and port.
func serviceInstanceFrom(instanceName string, port uint16) MDNSServiceInstance {
	label := ServiceLabel(ServiceTypeFromInstance(instanceName))
	if label == "" {
		return MDNSServiceInstance{}
	}
	return MDNSServiceInstance{Service: label, Port: int(port), Name: instanceDisplayName(instanceName)}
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
	hostModel    map[string]string   // lower-case host name -> model from TXT/service
	hostVendor   map[string]string   // lower-case host name -> vendor from TXT (e.g. "Apple")
	instModel    map[string]string   // lower-case instance name -> model from TXT (before SRV)
	instVendor   map[string]string   // lower-case instance name -> vendor from TXT
	// hostInstances maps lower-case SRV target host name -> service instances
	// (service label + SRV port + instance name) announced for that host.
	hostInstances map[string][]MDNSServiceInstance
}

type srvCache struct {
	Target string
	Port   uint16
}

// NewMDNS creates an mDNS component for the interface. Call Start to bind.
func NewMDNS(info InterfaceInfo) *MDNS {
	return &MDNS{
		Info:          info,
		instance:      map[string]srvCache{},
		hostIPv4:      map[string]string{},
		hostServices:  map[string][]string{},
		hostModel:     map[string]string{},
		hostVendor:    map[string]string{},
		instModel:     map[string]string{},
		instVendor:    map[string]string{},
		hostInstances: map[string][]MDNSServiceInstance{},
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
		hostname  string
		hint      string
		model     string
		vendor    string
		services  []string
		instances []MDNSServiceInstance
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
	addInst := func(ip string, inst MDNSServiceInstance) {
		if ip == "" || (inst.Service == "" && inst.Name == "") {
			return
		}
		a := get(ip)
		a.instances = MergeMDNSServices(a.instances, []MDNSServiceInstance{inst})
	}
	addHostInstances := func(ip, host string) {
		if ip == "" || host == "" {
			return
		}
		for _, inst := range m.hostInstances[host] {
			addInst(ip, inst)
		}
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
			inst := serviceInstanceFrom(rec.Name, rec.SRV.Port)
			if inst.Service != "" {
				m.hostInstances[rec.SRV.Target] = MergeMDNSServices(m.hostInstances[rec.SRV.Target], []MDNSServiceInstance{inst})
				if ip := m.hostIPv4[rec.SRV.Target]; ip != "" {
					addInst(ip, inst)
				}
			}
			if mdl := m.instModel[rec.Name]; mdl != "" && m.hostModel[rec.SRV.Target] == "" {
				m.hostModel[rec.SRV.Target] = mdl
			}
			if vnd := m.instVendor[rec.Name]; vnd != "" && m.hostVendor[rec.SRV.Target] == "" {
				m.hostVendor[rec.SRV.Target] = vnd
			}
			svcLabel := ServiceLabel(ServiceTypeFromInstance(rec.Name))
			if svcLabel != "" {
				m.hostServices[rec.SRV.Target] = MergeServices(m.hostServices[rec.SRV.Target], []string{svcLabel})
				if ip := m.hostIPv4[rec.SRV.Target]; ip != "" {
					addSvc(ip, svcLabel)
					setHost(ip, rec.SRV.Target)
					if mdl := m.hostModel[rec.SRV.Target]; mdl != "" {
						a := get(ip)
						if a.model == "" {
							a.model = mdl
						}
					}
				}
			}
		case RecordPTR:
			if rec.PTR == "" || rec.Name == "_services._dns-sd._udp.local" {
				continue
			}
			// Reverse PTR: x.x.x.x.in-addr.arpa -> hostname hint. Kept as a
			// hint so it never fights an SRV-target hostname for the primary
			// display name.
			if ip := ipFromReverseName(rec.Name); ip != "" {
				host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(rec.PTR)), ".")
				if host != "" {
					if a := get(ip); a.hint == "" {
						a.hint = strings.TrimSuffix(host, ".local")
					}
				}
				continue
			}
			svcLabel := ServiceLabel(rec.Name)
			inst := rec.PTR
			if c, ok := m.instance[inst]; ok {
				if ip := m.hostIPv4[c.Target]; ip != "" {
					addSvc(ip, svcLabel)
					if si := serviceInstanceFrom(inst, c.Port); si.Service != "" {
						addInst(ip, si)
					}
					setHost(ip, c.Target)
					if mdl := m.hostModel[c.Target]; mdl != "" {
						a := get(ip)
						if a.model == "" {
							a.model = mdl
						}
					}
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
			addHostInstances(rec.A, rec.Name)
			if mdl := m.hostModel[rec.Name]; mdl != "" {
				a := get(rec.A)
				if a.model == "" {
					a.model = mdl
				}
			}
			if vnd := m.hostVendor[rec.Name]; vnd != "" {
				a := get(rec.A)
				if a.vendor == "" {
					a.vendor = vnd
				}
			}
			if rec.A == srcIP {
				setHost(rec.A, rec.Name)
			}
		case RecordTXT:
			svcLabel := ServiceLabel(ServiceTypeFromInstance(rec.Name))
			model, vendor := txtModelVendor(rec.Name, rec.TXT)
			if rec.Name != "" {
				if model != "" && m.instModel[rec.Name] == "" {
					m.instModel[rec.Name] = model
				}
				if vendor != "" && m.instVendor[rec.Name] == "" {
					m.instVendor[rec.Name] = vendor
				}
			}
			// A responder's TXT record describes itself: credit the source IP
			// directly (handles _device-info TXT that has no SRV record).
			if srcIP != "" && (model != "" || vendor != "") {
				a := get(srcIP)
				if a.model == "" && model != "" {
					a.model = model
				}
				if a.vendor == "" && vendor != "" {
					a.vendor = vendor
				}
			}
			if model != "" && rec.Name != "" {
				// TXT owner is normally the service instance name; map its SRV
				// target to the model when known.
				if c, ok := m.instance[rec.Name]; ok {
					if m.hostModel[c.Target] == "" {
						m.hostModel[c.Target] = model
					}
					if vendor != "" && m.hostVendor[c.Target] == "" {
						m.hostVendor[c.Target] = vendor
					}
				}
			}
			if c, ok := m.instance[rec.Name]; ok && svcLabel != "" {
				m.hostServices[c.Target] = MergeServices(m.hostServices[c.Target], []string{svcLabel})
				if ip := m.hostIPv4[c.Target]; ip != "" {
					addSvc(ip, svcLabel)
					if si := serviceInstanceFrom(rec.Name, c.Port); si.Service != "" {
						addInst(ip, si)
					}
					setHost(ip, c.Target)
					if model != "" {
						a := get(ip)
						if a.model == "" {
							a.model = model
						}
					}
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
		if ip == "" || (a.hostname == "" && a.hint == "" && a.model == "" && a.vendor == "" && len(a.services) == 0 && len(a.instances) == 0 && ip != srcIP) {
			continue
		}
		out = append(out, MDNSSighting{IP: ip, Hostname: a.hostname, HostnameHint: a.hint, Vendor: a.vendor, Model: a.model, Services: a.services, MDNSServices: a.instances, Source: source})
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
	return m.QueryWithReverse(ctx, window, nil)
}

// QueryWithReverse is Query plus reverse PTR queries for the given IPv4
// addresses (device IPs discovered from ARP/neighbor) and a second sweep of
// the service-type PTR queries one second after the first, which raises the
// answer rate on devices that drop the first multicast round.
func (m *MDNS) QueryWithReverse(ctx context.Context, window time.Duration, reverseIPs []string) ([]MDNSSighting, error) {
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
		if s.HostnameHint != "" && cur.HostnameHint == "" {
			cur.HostnameHint = s.HostnameHint
		}
		if s.Model != "" && cur.Model == "" {
			cur.Model = s.Model
		}
		if s.Vendor != "" && cur.Vendor == "" {
			cur.Vendor = s.Vendor
		}
		cur.Services = MergeServices(cur.Services, s.Services)
		cur.MDNSServices = MergeMDNSServices(cur.MDNSServices, s.MDNSServices)
	}

	deadline := time.Now().Add(window)

	// Initial PTR sweep.
	for _, svc := range MDNSServiceTypes {
		if pkt, err := BuildMDNSQuery(0, []string{svc}, dnsmessage.TypePTR, false); err == nil {
			send(pkt)
		}
	}
	sendReverse := func() {
		for _, ip := range reverseIPs {
			if rev := ReverseNameForIP(ip); rev != "" {
				if pkt, err := BuildMDNSQuery(0, []string{rev}, dnsmessage.TypePTR, false); err == nil {
					send(pkt)
				}
			}
		}
	}
	sendReverse()
	secondSweepDone := false
	secondSweepAt := time.Now().Add(time.Second)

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
				if !secondSweepDone && time.Now().After(secondSweepAt) {
					secondSweepDone = true
					for _, svc := range MDNSServiceTypes {
						if pkt, err := BuildMDNSQuery(0, []string{svc}, dnsmessage.TypePTR, false); err == nil {
							send(pkt)
						}
					}
					sendReverse()
				}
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
		if s.Hostname == "" && s.HostnameHint == "" && s.Model == "" && s.Vendor == "" && len(s.Services) == 0 && len(s.MDNSServices) == 0 {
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

// UnicastQuery sends QU (unicast-response) mDNS queries directly to each IP in
// ips for the standard service types plus the reverse PTR name of each IP, and
// collects responses for window (two rounds: immediately and after 1s). It is
// a fallback for environments where the shared multicast :5353 socket does not
// receive every reply (e.g. multiple mDNS listeners with SO_REUSEPORT, or
// devices that only answer direct queries). Responses are ingested into the
// same resolver caches as Query.
func (m *MDNS) UnicastQuery(ctx context.Context, ips []string, window time.Duration) []MDNSSighting {
	if len(ips) == 0 {
		return nil
	}
	if window <= 0 {
		window = 3 * time.Second
	}
	bindIP := "0.0.0.0"
	if m.Info.IP != "" {
		bindIP = m.Info.IP
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(bindIP), Port: 0})
	if err != nil {
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("0.0.0.0"), Port: 0})
		if err != nil {
			return nil
		}
	}
	defer conn.Close()

	// Prebuild packets: one per service type (QU), plus reverse PTR per IP.
	var svcPkts [][]byte
	for _, svc := range MDNSServiceTypes {
		if pkt, err := BuildMDNSQueryQU([]string{svc}, dnsmessage.TypePTR); err == nil {
			svcPkts = append(svcPkts, pkt)
		}
	}
	type target struct {
		ip   string
		addr *net.UDPAddr
		rev  []byte
	}
	targets := make([]target, 0, len(ips))
	for _, ip := range ips {
		addr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(ip, "5353"))
		if err != nil {
			continue
		}
		t := target{ip: ip, addr: addr}
		if rev := ReverseNameForIP(ip); rev != "" {
			if pkt, err := BuildMDNSQueryQU([]string{rev}, dnsmessage.TypePTR); err == nil {
				t.rev = pkt
			}
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		return nil
	}
	sendRound := func() {
		for _, t := range targets {
			for _, pkt := range svcPkts {
				_, _ = conn.WriteToUDP(pkt, t.addr)
			}
			if t.rev != nil {
				_, _ = conn.WriteToUDP(t.rev, t.addr)
			}
		}
	}
	sendRound()
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetReadDeadline(time.Now())
		case <-time.After(time.Second):
			sendRound()
		}
	}()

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
		if s.HostnameHint != "" && cur.HostnameHint == "" {
			cur.HostnameHint = s.HostnameHint
		}
		if s.Model != "" && cur.Model == "" {
			cur.Model = s.Model
		}
		if s.Vendor != "" && cur.Vendor == "" {
			cur.Vendor = s.Vendor
		}
		cur.Services = MergeServices(cur.Services, s.Services)
		cur.MDNSServices = MergeMDNSServices(cur.MDNSServices, s.MDNSServices)
	}

	deadline := time.Now().Add(window)
	buf := make([]byte, 9000)
	// Follow-up SRV/TXT/A queries for instances learned so far, sent to the
	// responder that announced them.
	instanceIP := map[string]string{}
	followedUp := map[string]bool{}
	sendFollowups := func() {
		for inst, ip := range instanceIP {
			if followedUp[inst] {
				continue
			}
			followedUp[inst] = true
			addr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(ip, "5353"))
			if err != nil {
				continue
			}
			for _, qt := range []dnsmessage.Type{dnsmessage.TypeSRV, dnsmessage.TypeTXT} {
				if pkt, err := BuildMDNSQueryQU([]string{inst}, qt); err == nil {
					_, _ = conn.WriteToUDP(pkt, addr)
				}
			}
		}
	}
	lastFollowup := time.Now()
	for ctx.Err() == nil && time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if time.Since(lastFollowup) > 350*time.Millisecond {
					lastFollowup = time.Now()
					sendFollowups()
				}
				continue
			}
			break
		}
		srcIP := srcIPv4(addr)
		msg, perr := ParseMDNS(buf[:n])
		if perr != nil || msg == nil {
			continue
		}
		for _, s := range m.ingest(msg, srcIP, "mdns-unicast") {
			coll.add(s)
		}
		for _, rec := range msg.Records {
			if rec.Type == RecordPTR && rec.PTR != "" && rec.Name != "_services._dns-sd._udp.local" && ipFromReverseName(rec.Name) == "" {
				if _, ok := instanceIP[rec.PTR]; !ok && srcIP != "" {
					instanceIP[rec.PTR] = srcIP
				}
			}
		}
	}
	out := make([]MDNSSighting, 0, len(coll.byIP))
	for _, s := range coll.byIP {
		if s.Hostname == "" && s.HostnameHint == "" && s.Model == "" && s.Vendor == "" && len(s.Services) == 0 && len(s.MDNSServices) == 0 {
			continue
		}
		out = append(out, *s)
	}
	return out
}
