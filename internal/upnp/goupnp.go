package upnp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/dcps/internetgateway1"
	"github.com/huin/goupnp/httpu"
	"github.com/huin/goupnp/ssdp"
)

const (
	urnWANIPConnection1 = "urn:schemas-upnp-org:service:WANIPConnection:1"
	stIGD1              = "urn:schemas-upnp-org:device:InternetGatewayDevice:1"
	stIGD2              = "urn:schemas-upnp-org:device:InternetGatewayDevice:2"
)

func init() {
	// Device descriptions are fetched by goupnp through this package global;
	// bound it so a hung router cannot stall discovery forever.
	goupnp.HTTPClientDefault = &http.Client{Timeout: 3 * time.Second}
}

// GoupnpIGD implements IGD on top of github.com/huin/goupnp v1.3.1.
type GoupnpIGD struct {
	// LocalIP is the LAN interface address used as the SSDP source (binding
	// the M-SEARCH socket to the LAN interface keeps us off docker0/tailscale).
	// Empty falls back to the default wildcard bind.
	LocalIP string
	Log     *slog.Logger

	DiscoverTimeout time.Duration
	SOAPTimeout     time.Duration

	mu     sync.Mutex
	epoch  uint64
	client *internetgateway1.WANIPConnection1
	info   DeviceInfo

	// discoverHook replaces the SSDP search in tests (nil = real SSDP).
	discoverHook func(ctx context.Context) (DeviceInfo, error)
}

// NewGoupnpIGD returns a GoupnpIGD with Phase 0 defaults (discover 5s, SOAP 5s).
func NewGoupnpIGD(localIP string, log *slog.Logger) *GoupnpIGD {
	if log == nil {
		log = slog.Default()
	}
	return &GoupnpIGD{
		LocalIP:         localIP,
		Log:             log,
		DiscoverTimeout: DefaultDiscoverTimeout,
		SOAPTimeout:     DefaultSOAPTimeout,
	}
}

// Info returns the currently discovered IGD (zero value before discovery).
func (g *GoupnpIGD) Info() DeviceInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.info
}

// Discover performs an SSDP search for the IGD and validates each candidate's
// device description. Candidates whose description cannot be loaded (the
// 192.168.1.17 decoy returns 403) or that do not expose WANIPConnection:1 are
// skipped. The control URL is taken from the freshly fetched description.
func (g *GoupnpIGD) Discover(ctx context.Context) (DeviceInfo, error) {
	timeout := g.DiscoverTimeout
	if timeout <= 0 {
		timeout = DefaultDiscoverTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if g.discoverHook != nil {
		info, err := g.discoverHook(dctx)
		g.applyDiscovered(info, err, nil)
		return info, err
	}

	var candidates []*url.URL
	seen := map[string]bool{}
	// IGD:1 first (the home modem answers it); IGD:2 / WANIPConnection:1 as
	// fallbacks for other routers. Each search gets the remaining budget.
	for _, st := range []string{stIGD1, stIGD2, urnWANIPConnection1} {
		if len(candidates) > 0 || dctx.Err() != nil {
			break
		}
		locs := g.search(dctx, st)
		for _, loc := range locs {
			key := loc.String()
			if !seen[key] {
				seen[key] = true
				candidates = append(candidates, loc)
			}
		}
	}
	if len(candidates) == 0 {
		return DeviceInfo{}, fmt.Errorf("%w: SSDP 未返回可用响应", ErrNoGateway)
	}

	var errs []string
	for _, loc := range candidates {
		if dctx.Err() != nil {
			break
		}
		root, err := goupnp.DeviceByURLCtx(dctx, loc)
		if err != nil {
			// Decoy responder (403) and unreachable locations land here.
			g.logf("ignoring SSDP candidate", "location", loc.String(), "err", err)
			errs = append(errs, fmt.Sprintf("%s: %v", loc.Host, err))
			continue
		}
		if len(root.Device.FindService(urnWANIPConnection1)) == 0 {
			g.logf("ignoring SSDP candidate without WANIPConnection:1", "location", loc.String())
			errs = append(errs, fmt.Sprintf("%s: 无 WANIPConnection:1 服务", loc.Host))
			continue
		}
		clients, err := internetgateway1.NewWANIPConnection1ClientsFromRootDevice(root, loc)
		if err != nil || len(clients) == 0 {
			errs = append(errs, fmt.Sprintf("%s: %v", loc.Host, err))
			continue
		}
		c := clients[0]
		c.ServiceClient.SOAPClient.HTTPClient = http.Client{Timeout: soapTimeout(g.SOAPTimeout)}
		info := DeviceInfo{
			Location:     loc.String(),
			ControlURL:   c.ServiceClient.SOAPClient.EndpointURL.String(),
			UDN:          root.Device.UDN,
			FriendlyName: root.Device.FriendlyName,
			Manufacturer: root.Device.Manufacturer,
			ModelName:    root.Device.ModelName,
			DiscoveredAt: time.Now(),
		}
		g.applyDiscovered(info, nil, c)
		g.logf("IGD discovered", "location", info.Location, "control_url", info.ControlURL,
			"name", info.FriendlyName, "udn", info.UDN)
		return info, nil
	}
	if ctx.Err() != nil {
		return DeviceInfo{}, ctx.Err()
	}
	msg := strings.Join(errs, "; ")
	if msg == "" {
		msg = "所有候选设备均无效"
	}
	return DeviceInfo{}, fmt.Errorf("%w: %s", ErrNoGateway, msg)
}

// installClient installs a client discovered by a test hook (same as the
// real discovery path validates and stores).
func (g *GoupnpIGD) installClient(info DeviceInfo, c *internetgateway1.WANIPConnection1) {
	g.applyDiscovered(info, nil, c)
}

// applyDiscovered stores a newly discovered client/device. When c is nil
// (hook path) the client stays as installed by the hook.
func (g *GoupnpIGD) applyDiscovered(info DeviceInfo, err error, c *internetgateway1.WANIPConnection1) {
	if err != nil {
		return
	}
	g.mu.Lock()
	if c != nil {
		g.client = c
	}
	g.info = info
	g.epoch++
	g.mu.Unlock()
}

// search sends an M-SEARCH for st from the LAN-bound socket and returns the
// unique LOCATION URLs in response order.
func (g *GoupnpIGD) search(ctx context.Context, st string) []*url.URL {
	var (
		hc  *httpu.HTTPUClient
		err error
	)
	if g.LocalIP != "" {
		hc, err = httpu.NewHTTPUClientAddrWithPort(g.LocalIP + ":0")
	} else {
		hc, err = httpu.NewHTTPUClient()
	}
	if err != nil {
		g.logf("SSDP socket", "err", err)
		return nil
	}
	defer hc.Close()

	// RawSearch needs a deadline and sends numSends M-SEARCH datagrams.
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	responses, err := ssdp.RawSearch(sctx, hc, st, 2)
	if err != nil {
		if ctx.Err() == nil {
			g.logf("SSDP search", "st", st, "err", err)
		}
		return nil
	}
	var out []*url.URL
	seen := map[string]bool{}
	for _, r := range responses {
		loc, err := r.Location()
		if err != nil || loc == nil || loc.Host == "" {
			continue
		}
		if loc.Scheme != "http" && loc.Scheme != "https" {
			continue
		}
		key := loc.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, loc)
	}
	return out
}

// current returns the active client, discovering first if needed.
func (g *GoupnpIGD) current(ctx context.Context) (*internetgateway1.WANIPConnection1, uint64, error) {
	g.mu.Lock()
	c, e := g.client, g.epoch
	g.mu.Unlock()
	if c != nil {
		return c, e, nil
	}
	if _, err := g.Discover(ctx); err != nil {
		return nil, 0, err
	}
	g.mu.Lock()
	c, e = g.client, g.epoch
	g.mu.Unlock()
	if c == nil {
		return nil, 0, ErrNoGateway
	}
	return c, e, nil
}

// invalidate drops the cached client if it is still the given epoch.
func (g *GoupnpIGD) invalidate(epoch uint64) {
	g.mu.Lock()
	if g.epoch == epoch {
		g.client = nil
	}
	g.mu.Unlock()
}

// do runs fn against the current client. A failure that is not a UPnP SOAP
// fault (transport error, HTTP failure, stale control URL) triggers one fresh
// discovery and retry; application-level UPnP errors (714, 713, 500, ...) are
// returned as-is without rediscovery.
func (g *GoupnpIGD) do(ctx context.Context, op string, fn func(*internetgateway1.WANIPConnection1) error) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		c, epoch, err := g.current(ctx)
		if err != nil {
			return asRouterError(op, err)
		}
		err = fn(c)
		if err == nil {
			return nil
		}
		lastErr = classifySOAPError(op, err)
		if _, ok := AsUPnPError(lastErr); ok {
			return lastErr
		}
		if ctx.Err() != nil || attempt == 1 {
			return lastErr
		}
		// Stale control URL / transport failure: rediscover and retry once.
		g.invalidate(epoch)
		g.logf("UPnP op failed; rediscovering", "op", op, "err", lastErr)
		if _, derr := g.Discover(ctx); derr != nil {
			return fmt.Errorf("%v; rediscover: %w", lastErr, derr)
		}
	}
	return lastErr
}

// List enumerates GetGenericPortMappingEntry(0..) until UPnP error 713 or the
// MaxEnumeration safety cap.
func (g *GoupnpIGD) List(ctx context.Context) ([]RouterMapping, error) {
	out := []RouterMapping{}
	for i := 0; i < MaxEnumeration; i++ {
		var (
			m   RouterMapping
			end bool
		)
		err := g.do(ctx, "GetGenericPortMappingEntry", func(c *internetgateway1.WANIPConnection1) error {
			_, extPort, proto, intPort, intClient, enabled, desc, lease, err :=
				c.GetGenericPortMappingEntryCtx(ctx, uint16(i))
			if err != nil {
				return err
			}
			m = RouterMapping{
				Protocol:      strings.ToUpper(strings.TrimSpace(proto)),
				ExternalPort:  int(extPort),
				InternalPort:  int(intPort),
				InternalIP:    strings.TrimSpace(intClient),
				Description:   desc,
				Enabled:       enabled,
				LeaseDuration: int(lease),
			}
			return nil
		})
		if err != nil {
			if IsCode(err, CodeArrayIndexInvalid) {
				end = true
			} else {
				return nil, asRouterError("枚举端口映射", err)
			}
		}
		if end {
			break
		}
		out = append(out, m)
	}
	return out, nil
}

// specificError wraps a 714 lookup miss into a UPnPError for callers.
func specificError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := AsUPnPError(err); ok {
		return err
	}
	return asRouterError("GetSpecificPortMappingEntry", err)
}

// GetSpecific looks up (protocol, external_port); missing -> UPnPError 714.
func (g *GoupnpIGD) GetSpecific(ctx context.Context, protocol string, externalPort int) (RouterMapping, error) {
	var m RouterMapping
	proto := strings.ToUpper(strings.TrimSpace(protocol))
	err := g.do(ctx, "GetSpecificPortMappingEntry", func(c *internetgateway1.WANIPConnection1) error {
		intPort, intClient, enabled, desc, lease, err :=
			c.GetSpecificPortMappingEntryCtx(ctx, "", uint16(externalPort), proto)
		if err != nil {
			return err
		}
		m = RouterMapping{
			Protocol:      proto,
			ExternalPort:  externalPort,
			InternalPort:  int(intPort),
			InternalIP:    strings.TrimSpace(intClient),
			Description:   desc,
			Enabled:       enabled,
			LeaseDuration: int(lease),
		}
		return nil
	})
	if err != nil {
		return RouterMapping{}, specificError(err)
	}
	return m, nil
}

// Add writes the mapping with AddPortMapping (overwrites silently on the same
// protocol+external port; callers must pre-check ownership).
func (g *GoupnpIGD) Add(ctx context.Context, m RouterMapping) error {
	proto := strings.ToUpper(strings.TrimSpace(m.Protocol))
	err := g.do(ctx, "AddPortMapping", func(c *internetgateway1.WANIPConnection1) error {
		return c.AddPortMappingCtx(ctx, "",
			uint16(m.ExternalPort), proto, uint16(m.InternalPort), m.InternalIP,
			m.Enabled, m.Description, uint32(m.LeaseDuration))
	})
	if err != nil {
		if _, ok := AsUPnPError(err); ok {
			return err
		}
		return asRouterError("AddPortMapping", err)
	}
	return nil
}

// Delete removes the mapping with DeletePortMapping; missing -> UPnPError 714.
func (g *GoupnpIGD) Delete(ctx context.Context, protocol string, externalPort int) error {
	proto := strings.ToUpper(strings.TrimSpace(protocol))
	err := g.do(ctx, "DeletePortMapping", func(c *internetgateway1.WANIPConnection1) error {
		return c.DeletePortMappingCtx(ctx, "", uint16(externalPort), proto)
	})
	if err != nil {
		if _, ok := AsUPnPError(err); ok {
			return err
		}
		return asRouterError("DeletePortMapping", err)
	}
	return nil
}

// ExternalIP calls GetExternalIPAddress and validates the result is an IPv4
// address (or at least a non-empty global address string).
func (g *GoupnpIGD) ExternalIP(ctx context.Context) (string, error) {
	var ip string
	err := g.do(ctx, "GetExternalIPAddress", func(c *internetgateway1.WANIPConnection1) error {
		v, err := c.GetExternalIPAddressCtx(ctx)
		if err != nil {
			return err
		}
		ip = strings.TrimSpace(v)
		return nil
	})
	if err != nil {
		if _, ok := AsUPnPError(err); ok {
			return "", err
		}
		return "", asRouterError("GetExternalIPAddress", err)
	}
	if ip == "" {
		return "", errors.New("upnp: router returned an empty external IP")
	}
	return ip, nil
}

func (g *GoupnpIGD) logf(msg string, args ...any) {
	if g.Log != nil {
		g.Log.Info("upnp: "+msg, args...)
	}
}

func soapTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultSOAPTimeout
	}
	return d
}
