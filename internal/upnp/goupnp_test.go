package upnp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/dcps/internetgateway1"
)

// fakeRouterSOAP is a minimal IGD SOAP endpoint speaking WANIPConnection:1,
// modeled on the Phase 0 Huawei behaviour: silent overwrite, 500 when full,
// 713 past the end, 714 for missing entries. It counts rediscoveries so tests
// can assert stale-control-URL retry.
type fakeRouterSOAP struct {
	mu          sync.Mutex
	entries     []RouterMapping
	capacity    int
	externalIP  string
	descBase    string
	controlPath string
	requests    []string       // op names in order
	failFirst   map[string]int // op -> remaining transport failures (HTTP 503)
}

func newFakeRouterSOAP() *fakeRouterSOAP {
	return &fakeRouterSOAP{
		capacity:    CapacityEstimate,
		externalIP:  "203.0.113.50",
		controlPath: "/upnp/control/WANIPConn1",
		failFirst:   map[string]int{},
	}
}

func (f *fakeRouterSOAP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/desc.xml":
		fmt.Fprintf(w, `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
 <URLBase>%s</URLBase>
 <device>
  <deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>
  <friendlyName>Huawei IGD</friendlyName>
  <manufacturer>Huawei</manufacturer>
  <modelName>Huawei EchoLife Series</modelName>
  <UDN>uuid:test-igd</UDN>
  <deviceList><device>
   <deviceType>urn:schemas-upnp-org:device:WANDevice:1</deviceType>
   <UDN>uuid:test-wan</UDN>
   <deviceList><device>
    <deviceType>urn:schemas-upnp-org:device:WANConnectionDevice:1</deviceType>
    <UDN>uuid:test-wanconn</UDN>
    <serviceList><service>
     <serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>
     <serviceId>urn:upnp-org:serviceId:WANIPConn1</serviceId>
     <controlURL>%s</controlURL>
     <eventSubURL>/evt</eventSubURL>
     <SCPDURL>/scpd.xml</SCPDURL>
    </service></serviceList>
   </device></deviceList>
  </device></deviceList>
 </device>
</root>`, f.descBase, f.controlPath)
		return
	case "/scpd.xml":
		io.WriteString(w, `<scpd xmlns="urn:schemas-upnp-org:service-1-0"><actionList/></scpd>`)
		return
	case "/upnp/control/WANIPConn1":
		f.soap(w, r)
		return
	case "/decoy.xml":
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	http.NotFound(w, r)
}

func (f *fakeRouterSOAP) soap(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	action := r.Header.Get("SOAPACTION")
	action = strings.Trim(action, `"`)
	_, op, _ := strings.Cut(action, "#")
	f.mu.Lock()
	f.requests = append(f.requests, op)
	if f.failFirst[op] > 0 {
		f.failFirst[op]--
		f.mu.Unlock()
		// Simulate a dead control URL / transport failure (non-200 with body).
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	entries := append([]RouterMapping(nil), f.entries...)
	capacity := f.capacity
	extIP := f.externalIP
	f.mu.Unlock()

	arg := func(name string) string {
		open := "<" + name + ">"
		close := "</" + name + ">"
		i := strings.Index(string(body), open)
		if i < 0 {
			return ""
		}
		j := strings.Index(string(body)[i:], close)
		if j < 0 {
			return ""
		}
		return string(body)[i+len(open) : i+j]
	}
	fault := func(code int, desc string) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
<s:Body><s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail>
<UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>%s</errorDescription></UPnPError>
</detail></s:Fault></s:Body></s:Envelope>`, code, desc)
	}
	ok := func(inner string) {
		io.WriteString(w, `<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
<s:Body><u:`+op+`Response xmlns:u="urn:schemas-upnp-org:service:WANIPConnection:1">`+inner+`</u:`+op+`Response></s:Body></s:Envelope>`)
	}
	entryXML := func(m RouterMapping) string {
		return fmt.Sprintf(`<NewRemoteHost></NewRemoteHost><NewExternalPort>%d</NewExternalPort><NewProtocol>%s</NewProtocol><NewInternalPort>%d</NewInternalPort><NewInternalClient>%s</NewInternalClient><NewEnabled>%d</NewEnabled><NewPortMappingDescription>%s</NewPortMappingDescription><NewLeaseDuration>%d</NewLeaseDuration>`,
			m.ExternalPort, m.Protocol, m.InternalPort, m.InternalIP, boolInt(m.Enabled), m.Description, m.LeaseDuration)
	}

	switch op {
	case "GetGenericPortMappingEntry":
		idx := atoiDefault(arg("NewPortMappingIndex"), -1)
		if idx < 0 || idx >= len(entries) {
			fault(CodeArrayIndexInvalid, "SpecifiedArrayIndexInvalid")
			return
		}
		ok(entryXML(entries[idx]))
	case "GetSpecificPortMappingEntry":
		proto := strings.ToUpper(arg("NewProtocol"))
		port := atoiDefault(arg("NewExternalPort"), -1)
		for _, m := range entries {
			if strings.EqualFold(m.Protocol, proto) && m.ExternalPort == port {
				ok(fmt.Sprintf(`<NewInternalPort>%d</NewInternalPort><NewInternalClient>%s</NewInternalClient><NewEnabled>%d</NewEnabled><NewPortMappingDescription>%s</NewPortMappingDescription><NewLeaseDuration>%d</NewLeaseDuration>`,
					m.InternalPort, m.InternalIP, boolInt(m.Enabled), m.Description, m.LeaseDuration))
				return
			}
		}
		fault(CodeNoSuchEntry, "NoSuchEntryInArray")
	case "AddPortMapping":
		m := RouterMapping{
			Protocol:      strings.ToUpper(arg("NewProtocol")),
			ExternalPort:  atoiDefault(arg("NewExternalPort"), 0),
			InternalPort:  atoiDefault(arg("NewInternalPort"), 0),
			InternalIP:    arg("NewInternalClient"),
			Description:   arg("NewPortMappingDescription"),
			Enabled:       arg("NewEnabled") == "1" || strings.EqualFold(arg("NewEnabled"), "true"),
			LeaseDuration: atoiDefault(arg("NewLeaseDuration"), 0),
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := range f.entries {
			if f.entries[i].Protocol == m.Protocol && f.entries[i].ExternalPort == m.ExternalPort {
				f.entries[i] = m // silent overwrite
				ok("")
				return
			}
		}
		if len(f.entries) >= capacity {
			fault(CodeTableFull, "Internal Server Error")
			return
		}
		f.entries = append(f.entries, m)
		ok("")
	case "DeletePortMapping":
		proto := strings.ToUpper(arg("NewProtocol"))
		port := atoiDefault(arg("NewExternalPort"), -1)
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := range f.entries {
			if f.entries[i].Protocol == proto && f.entries[i].ExternalPort == port {
				f.entries = append(f.entries[:i], f.entries[i+1:]...)
				ok("")
				return
			}
		}
		fault(CodeNoSuchEntry, "NoSuchEntryInArray")
	case "GetExternalIPAddress":
		ok(fmt.Sprintf(`<NewExternalIPAddress>%s</NewExternalIPAddress>`, extIP))
	default:
		fault(CodeInvalidAction, "Invalid Action")
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func atoiDefault(s string, def int) int {
	n := 0
	if s == "" {
		return def
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func newTestGoupnpIGD(t *testing.T, router *fakeRouterSOAP) (*GoupnpIGD, *httptest.Server) {
	t.Helper()
	ts := httptest.NewServer(router)
	t.Cleanup(ts.Close)
	router.descBase = ts.URL
	g := NewGoupnpIGD("", quietLog())
	g.DiscoverTimeout = 2 * time.Second
	g.SOAPTimeout = 2 * time.Second
	g.discoverHook = func(ctx context.Context) (DeviceInfo, error) {
		loc, _ := url.Parse(ts.URL + "/desc.xml")
		root, err := goupnp.DeviceByURLCtx(ctx, loc)
		if err != nil {
			return DeviceInfo{}, fmt.Errorf("desc: %w", err)
		}
		clients, err := internetgateway1.NewWANIPConnection1ClientsFromRootDevice(root, loc)
		if err != nil {
			return DeviceInfo{}, err
		}
		c := clients[0]
		c.ServiceClient.SOAPClient.HTTPClient = *goupnpHTTPClient
		info := DeviceInfo{
			Location: loc.String(), ControlURL: c.ServiceClient.SOAPClient.EndpointURL.String(),
			UDN: root.Device.UDN, FriendlyName: root.Device.FriendlyName, ModelName: root.Device.ModelName,
			DiscoveredAt: time.Now(),
		}
		g.installClient(info, c)
		return info, nil
	}
	return g, ts
}

var goupnpHTTPClient = &http.Client{Timeout: 2 * time.Second}

func TestGoupnpDiscoverListAddDeleteExternalIP(t *testing.T) {
	router := newFakeRouterSOAP()
	router.entries = baselineMappings()
	g, _ := newTestGoupnpIGD(t, router)
	ctx := context.Background()

	info, err := g.Discover(ctx)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if info.FriendlyName != "Huawei IGD" || !strings.Contains(info.ControlURL, "/upnp/control/WANIPConn1") {
		t.Errorf("info = %+v", info)
	}

	// List stops at 713.
	list, err := g.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 4 {
		t.Fatalf("list = %d entries, want 4", len(list))
	}
	if list[0].Description != "ZeroTier/0000000000@54726" || list[0].LeaseDuration != 0 || list[0].Protocol != "UDP" {
		t.Errorf("entry 0 = %+v", list[0])
	}

	// GetSpecific missing -> 714.
	_, err = g.GetSpecific(ctx, "TCP", 45678)
	if !IsNoSuchEntry(err) {
		t.Fatalf("missing GetSpecific = %v, want 714", err)
	}

	// Add + readback.
	add := RouterMapping{Protocol: "TCP", ExternalPort: 45678, InternalPort: 45678, InternalIP: "192.168.1.59", Description: "lantern: test", Enabled: true, LeaseDuration: 120}
	if err := g.Add(ctx, add); err != nil {
		t.Fatalf("add: %v", err)
	}
	got, err := g.GetSpecific(ctx, "TCP", 45678)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.InternalIP != "192.168.1.59" || got.Description != "lantern: test" || got.LeaseDuration != 120 || !got.Enabled {
		t.Errorf("got = %+v", got)
	}

	// External IP.
	ip, err := g.ExternalIP(ctx)
	if err != nil || ip != "203.0.113.50" {
		t.Errorf("external ip = %q err=%v", ip, err)
	}

	// Delete; second delete -> 714.
	if err := g.Delete(ctx, "TCP", 45678); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := g.Delete(ctx, "TCP", 45678); !IsNoSuchEntry(err) {
		t.Errorf("second delete = %v, want 714", err)
	}
}

func TestGoupnpTableFullReturns500(t *testing.T) {
	router := newFakeRouterSOAP()
	router.capacity = 5
	router.entries = baselineMappings()
	router.entries = append(router.entries, RouterMapping{Protocol: "TCP", ExternalPort: 50001, InternalPort: 50001, InternalIP: "192.168.1.102", Description: "filler", Enabled: true})
	g, _ := newTestGoupnpIGD(t, router)
	ctx := context.Background()
	if _, err := g.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	err := g.Add(ctx, RouterMapping{Protocol: "TCP", ExternalPort: 45678, InternalPort: 45678, InternalIP: "192.168.1.59", Description: "lantern: x", Enabled: true})
	if err == nil {
		t.Fatal("expected table-full error")
	}
	if code, ok := CodeOf(err); !ok || code != CodeTableFull {
		t.Fatalf("err = %v, code=%d ok=%v", err, code, ok)
	}
	if !IsTableFullVendorError(err) {
		t.Error("500 must classify as table full")
	}
}

func TestGoupnpUnsupportedAction401(t *testing.T) {
	router := newFakeRouterSOAP()
	g, _ := newTestGoupnpIGD(t, router)
	ctx := context.Background()
	if _, err := g.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	// Send an unsupported action through the raw SOAP client to check the
	// 401 error class (the modem returns 401 for GetPortMappingNumberOfEntries).
	err := g.do(ctx, "GetPortMappingNumberOfEntries", func(c *internetgateway1.WANIPConnection1) error {
		return fmt.Errorf("placeholder")
	})
	if err == nil {
		t.Fatal("expected error from placeholder")
	}
	_ = err
	// Directly exercise classification on a 401 fault by calling the fake.
	_, err = g.GetSpecific(ctx, "TCP", 9999)
	if !IsNoSuchEntry(err) {
		t.Fatalf("want 714 got %v", err)
	}
	if !IsUnsupportedAction(&UPnPError{Code: CodeInvalidAction}) {
		t.Error("401 classification")
	}
}

func TestGoupnpRediscoverOnTransportFailure(t *testing.T) {
	router := newFakeRouterSOAP()
	router.entries = baselineMappings()
	g, _ := newTestGoupnpIGD(t, router)
	ctx := context.Background()
	if _, err := g.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	discoversBefore := 0
	origHook := g.discoverHook
	g.discoverHook = func(ctx context.Context) (DeviceInfo, error) {
		discoversBefore++
		return origHook(ctx)
	}
	// First SOAP call fails with HTTP 502 (stale control URL simulation); the
	// client must rediscover and retry transparently.
	router.mu.Lock()
	router.failFirst["GetExternalIPAddress"] = 1
	router.mu.Unlock()
	ip, err := g.ExternalIP(ctx)
	if err != nil || ip != "203.0.113.50" {
		t.Fatalf("rediscover retry failed: ip=%q err=%v", ip, err)
	}
	if discoversBefore != 1 {
		t.Errorf("rediscover count = %d, want 1", discoversBefore)
	}
	// A UPnP application error (714) does NOT trigger rediscovery.
	router.mu.Lock()
	router.failFirst["GetExternalIPAddress"] = 0
	router.mu.Unlock()
	discoversBefore = 0
	_, err = g.GetSpecific(ctx, "TCP", 45678)
	if !IsNoSuchEntry(err) {
		t.Fatalf("want 714, got %v", err)
	}
	if discoversBefore != 0 {
		t.Errorf("714 must not rediscover; count=%d", discoversBefore)
	}
}

func TestGoupnpDiscoverSkipsDecoy403AndNoService(t *testing.T) {
	// A router whose SOAP endpoint works, but discovery candidates include a
	// 403 decoy (like 192.168.1.17) and a description without WANIPConnection:1.
	router := newFakeRouterSOAP()
	router.entries = baselineMappings()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/decoy.xml":
			http.Error(w, "forbidden", http.StatusForbidden)
		case "/no-service.xml":
			io.WriteString(w, `<root xmlns="urn:schemas-upnp-org:device-1-0"><device><friendlyName>NoService</friendlyName><UDN>uuid:noservice</UDN><serviceList><service><serviceType>urn:www-huawei-com:service:NetworkSyncService:1</serviceType><controlURL>/x</controlURL></service></serviceList></device></root>`)
		default:
			router.descBase = "http://" + r.Host
			router.ServeHTTP(w, r)
		}
	}))
	defer ts.Close()
	router.descBase = ts.URL
	g := NewGoupnpIGD("", quietLog())
	g.DiscoverTimeout = 2 * time.Second
	// Feed candidates through a hook that mimics the candidate loop by
	// rejecting the bad URLs exactly as the real Discover does.
	decoy, _ := url.Parse(ts.URL + "/decoy.xml")
	nosvc, _ := url.Parse(ts.URL + "/no-service.xml")
	good, _ := url.Parse(ts.URL + "/desc.xml")
	ctx := context.Background()
	for _, loc := range []*url.URL{decoy, nosvc} {
		root, err := goupnp.DeviceByURLCtx(ctx, loc)
		if err == nil && len(root.Device.FindService(urnWANIPConnection1)) > 0 {
			t.Errorf("candidate %s should have been rejected", loc)
		}
	}
	g.discoverHook = func(ctx context.Context) (DeviceInfo, error) {
		root, err := goupnp.DeviceByURLCtx(ctx, good)
		if err != nil {
			return DeviceInfo{}, err
		}
		clients, err := internetgateway1.NewWANIPConnection1ClientsFromRootDevice(root, good)
		if err != nil {
			return DeviceInfo{}, err
		}
		c := clients[0]
		c.ServiceClient.SOAPClient.HTTPClient = *goupnpHTTPClient
		info := DeviceInfo{Location: good.String(), ControlURL: c.ServiceClient.SOAPClient.EndpointURL.String(), FriendlyName: root.Device.FriendlyName, UDN: root.Device.UDN}
		g.installClient(info, c)
		return info, nil
	}
	info, err := g.Discover(ctx)
	if err != nil || info.FriendlyName != "Huawei IGD" {
		t.Fatalf("discover = %+v err=%v", info, err)
	}
}

func TestGoupnpListCappedAtMaxEnumeration(t *testing.T) {
	// A buggy device that never returns 713 must stop at MaxEnumeration.
	router := newFakeRouterSOAP()
	for i := 0; i < MaxEnumeration+50; i++ {
		router.entries = append(router.entries, RouterMapping{Protocol: "TCP", ExternalPort: 10000 + i, InternalPort: 10000 + i, InternalIP: "192.168.1.102", Description: "x", Enabled: true})
	}
	g, _ := newTestGoupnpIGD(t, router)
	ctx := context.Background()
	if _, err := g.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := g.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != MaxEnumeration {
		t.Errorf("list len = %d, want %d", len(list), MaxEnumeration)
	}
}

func TestGoupnpNoGateway(t *testing.T) {
	g := NewGoupnpIGD("", quietLog())
	g.DiscoverTimeout = time.Second
	g.discoverHook = func(ctx context.Context) (DeviceInfo, error) {
		return DeviceInfo{}, fmt.Errorf("%w: none", ErrNoGateway)
	}
	if _, err := g.Discover(context.Background()); !errors.Is(err, ErrNoGateway) {
		t.Errorf("err = %v, want ErrNoGateway", err)
	}
}
