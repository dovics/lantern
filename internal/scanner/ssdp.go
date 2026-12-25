package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

const (
	ssdpGroupV4 = "239.255.255.250"
	ssdpPort    = 1900
)

// SSDP targets sent during an active search. Phase 0 found IGD:1 answers and
// no IGD:2 on the home router; ssdp:all collects everything else.
var SSDPTargets = []string{
	"ssdp:all",
	"upnp:rootdevice",
	"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
	"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
}

// SSDPSighting is a device-level finding derived from SSDP. The MAC is
// usually unknown here (SSDP is IP-based); the monitor correlates it via the
// neighbor table.
type SSDPSighting struct {
	IP       string     `json:"ip"`
	Hostname string     `json:"hostname,omitempty"`
	Vendor   string     `json:"vendor,omitempty"`
	Model    string     `json:"model,omitempty"`
	Services []string   `json:"services,omitempty"`
	Type     DeviceType `json:"type,omitempty"`
	Source   string     `json:"source"` // "ssdp-passive" | "ssdp-query"
}

// SSDP performs passive SSDP listening and active M-SEARCH on the LAN.
type SSDP struct {
	Info InterfaceInfo
	Logf func(format string, args ...any)

	mu    sync.Mutex
	conn  *net.UDPConn
	pconn *ipv4.PacketConn

	httpClient *http.Client

	// descCache caches fetched device descriptions keyed by LOCATION so a
	// repeated response does not refetch the XML.
	descMu    sync.Mutex
	descCache map[string]cachedDesc
	// discovered maps IP -> accumulated sighting state during a query window.
}

type cachedDesc struct {
	desc      UPnPDeviceDescription
	fetchedAt time.Time
	err       error
}

// NewSSDP creates an SSDP component for the LAN interface.
func NewSSDP(info InterfaceInfo) *SSDP {
	return &SSDP{
		Info:      info,
		descCache: map[string]cachedDesc{},
		httpClient: &http.Client{
			Timeout: 1500 * time.Millisecond,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 2 {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
	}
}

func (s *SSDP) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// Start binds UDP 1900 (reuse) and joins 239.255.255.250 on the interface.
func (s *SSDP) Start() error {
	conn, p, err := dialMulticast(s.Info, ssdpGroupV4, ssdpPort)
	if err != nil {
		return fmt.Errorf("scanner: SSDP: %w", err)
	}
	s.mu.Lock()
	s.conn = conn
	s.pconn = p
	s.mu.Unlock()
	return nil
}

// Close closes the socket.
func (s *SSDP) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		err := s.conn.Close()
		s.conn = nil
		return err
	}
	return nil
}

// Listen receives SSDP NOTIFY / responses until ctx is canceled and calls
// onSighting for each new device finding. Run in its own goroutine after Start.
func (s *SSDP) Listen(ctx context.Context, onSighting func(SSDPSighting)) {
	s.mu.Lock()
	conn, p := s.conn, s.pconn
	s.mu.Unlock()
	if conn == nil || p == nil {
		return
	}
	go func() {
		<-ctx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()
	buf := make([]byte, 4096)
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
		if cm != nil && cm.IfIndex != 0 && s.Info.Index != 0 && cm.IfIndex != s.Info.Index {
			continue
		}
		srcIP := srcIPv4(src)
		resp, ok := ParseSSDPMessage(buf[:n])
		if !ok || srcIP == "" {
			continue
		}
		if sit := s.sighting(ctx, srcIP, resp, "ssdp-passive"); sit != nil {
			onSighting(*sit)
		}
	}
}

// sighting turns one SSDP response into a sighting: it extracts a service
// label from the ST/USN and fetches the LOCATION description (best-effort,
// 403/failures ignored) for friendlyName/manufacturer/modelName.
func (s *SSDP) sighting(ctx context.Context, ip string, resp SSDPResponse, source string) *SSDPSighting {
	sit := &SSDPSighting{IP: ip, Source: source}
	urn := resp.ST
	if urn == "" {
		urn = resp.USN
	}
	if label := SSDPURNLabel(urn); label != "" {
		sit.Services = MergeServices(sit.Services, []string{label})
	}
	if resp.Location != "" {
		// Only fetch descriptions from the host that sent the response (avoid
		// being pointed at arbitrary URLs by spoofed packets).
		if locHost := locationHost(resp.Location); locHost != "" && locHost != ip {
			// Some devices (e.g. bridges) answer with a different host; skip
			// cross-host fetches to avoid SSRF and stale data.
			return sit
		}
		desc, err := s.fetchDescription(ctx, resp.Location)
		if err == nil {
			if desc.FriendlyName != "" {
				sit.Hostname = desc.FriendlyName
			}
			if desc.Manufacturer != "" {
				sit.Vendor = desc.Manufacturer
			}
			if desc.ModelName != "" {
				sit.Model = desc.ModelName
			} else if desc.ModelDescription != "" {
				sit.Model = desc.ModelDescription
			}
			// Derive services from the device description's service list.
			for _, svc := range desc.Services {
				if label := SSDPURNLabel(svc); label != "" {
					sit.Services = MergeServices(sit.Services, []string{label})
				}
			}
			if desc.IsIGD {
				sit.Services = MergeServices(sit.Services, []string{"igd"})
			}
		}
	}
	if sit.Hostname == "" && sit.Vendor == "" && sit.Model == "" && len(sit.Services) == 0 {
		return nil
	}
	return sit
}

func locationHost(loc string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.String()
	}
	return host
}

func (s *SSDP) fetchDescription(ctx context.Context, location string) (UPnPDeviceDescription, error) {
	s.descMu.Lock()
	if c, ok := s.descCache[location]; ok {
		age := time.Since(c.fetchedAt)
		if (c.err == nil && age < 10*time.Minute) || (c.err != nil && age < 30*time.Second) {
			s.descMu.Unlock()
			return c.desc, c.err
		}
	}
	s.descMu.Unlock()

	desc, err := fetchUPnPDescription(ctx, s.httpClient, location)
	s.descMu.Lock()
	s.descCache[location] = cachedDesc{desc: desc, fetchedAt: time.Now(), err: err}
	s.descMu.Unlock()
	return desc, err
}

func fetchUPnPDescription(ctx context.Context, client *http.Client, location string) (UPnPDeviceDescription, error) {
	u, err := url.Parse(location)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return UPnPDeviceDescription{}, fmt.Errorf("invalid location %q", location)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return UPnPDeviceDescription{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return UPnPDeviceDescription{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return UPnPDeviceDescription{}, fmt.Errorf("description HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return UPnPDeviceDescription{}, err
	}
	desc, err := ParseUPnPDeviceDescription(body)
	if err != nil {
		return UPnPDeviceDescription{}, err
	}
	return desc, nil
}

// Query sends M-SEARCH datagrams for all SSDPTargets from the bound socket
// and collects responses during the window, fetching descriptions to build
// sightings. Returns an error only when the socket is not open.
func (s *SSDP) Query(ctx context.Context, window time.Duration) ([]SSDPSighting, error) {
	s.mu.Lock()
	conn, p := s.conn, s.pconn
	s.mu.Unlock()
	if conn == nil || p == nil {
		return nil, fmt.Errorf("%w: SSDP socket not open", ErrCapabilityUnavailable)
	}
	if window <= 0 {
		window = 2 * time.Second
	}
	dst := &net.UDPAddr{IP: net.ParseIP(ssdpGroupV4), Port: ssdpPort}
	for _, st := range SSDPTargets {
		pkt := BuildMSearch(st, 2)
		_ = conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		_, _ = p.WriteTo(pkt, nil, dst)
	}

	type agg struct {
		hostname string
		vendor   string
		model    string
		services []string
	}
	byIP := map[string]*agg{}
	order := []string{}
	mu := sync.Mutex{}
	seenResp := map[string]bool{}
	deadline := time.Now().Add(window)
	readCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	go func() {
		<-readCtx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()

	buf := make([]byte, 4096)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		n, _, src, err := p.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			break
		}
		srcIP := srcIPv4(src)
		resp, ok := ParseSSDPMessage(buf[:n])
		if !ok || srcIP == "" {
			continue
		}
		// Deduplicate identical (src, USN, ST) responses.
		key := srcIP + "|" + resp.USN + "|" + resp.ST
		mu.Lock()
		if seenResp[key] {
			mu.Unlock()
			continue
		}
		seenResp[key] = true
		mu.Unlock()
		sit := s.sighting(ctx, srcIP, resp, "ssdp-query")
		if sit == nil {
			continue
		}
		mu.Lock()
		a := byIP[srcIP]
		if a == nil {
			a = &agg{}
			byIP[srcIP] = a
			order = append(order, srcIP)
		}
		if a.hostname == "" && sit.Hostname != "" {
			a.hostname = sit.Hostname
		}
		if a.vendor == "" && sit.Vendor != "" {
			a.vendor = sit.Vendor
		}
		if a.model == "" && sit.Model != "" {
			a.model = sit.Model
		}
		a.services = MergeServices(a.services, sit.Services)
		mu.Unlock()
	}

	mu.Lock()
	defer mu.Unlock()
	out := make([]SSDPSighting, 0, len(order))
	for _, ip := range order {
		a := byIP[ip]
		if a.hostname == "" && a.vendor == "" && a.model == "" && len(a.services) == 0 {
			continue
		}
		out = append(out, SSDPSighting{
			IP: ip, Hostname: a.hostname, Vendor: a.vendor, Model: a.model, Services: a.services, Source: "ssdp-query",
		})
	}
	return out, nil
}

// IsIGDService reports whether a service label list contains the IGD marker.
func IsIGDService(services []string) bool {
	for _, s := range services {
		if strings.EqualFold(s, "igd") {
			return true
		}
	}
	return false
}
