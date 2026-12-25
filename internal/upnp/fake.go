package upnp

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// FakeIGD is an in-memory IGD modeling the home Huawei modem's Phase 0
// behaviour: silent overwrite on the same (protocol, external_port),
// "500 Internal Server Error" when the table is full, 714 for missing
// entries, 713 past the end of the enumeration. It is used by unit tests and
// API handler tests, and can inject failures.
type FakeIGD struct {
	mu           sync.Mutex
	capacity     int
	entries      map[string]RouterMapping
	order        []string // insertion order, mimics router enumeration order
	externalIP   string
	available    bool
	discoverErr  error
	info         DeviceInfo
	opErrs       map[string]error // op -> next-call error (one-shot)
	opErrPersist map[string]error
	adds         []RouterMapping
	deletes      []string
	discovers    int
	listErr      error
	extIPErr     error
	beforeAdd    func(m RouterMapping) error
	// deleteKeep, when set, is consulted by Delete: keep=true leaves the
	// entry in the table and returns the hook's error (which may be nil, e.g.
	// a router that acknowledges DeletePortMapping without removing entries).
	deleteKeep func(m RouterMapping) (error, bool)
}

// NewFakeIGD creates a FakeIGD with the Phase 0 capacity estimate (64) and a
// default external IP.
func NewFakeIGD() *FakeIGD {
	return &FakeIGD{
		capacity:     CapacityEstimate,
		entries:      map[string]RouterMapping{},
		externalIP:   "203.0.113.10",
		available:    true,
		opErrs:       map[string]error{},
		opErrPersist: map[string]error{},
		info: DeviceInfo{
			Location:     "http://192.168.1.1:49652/49652gatedesc.xml",
			ControlURL:   "http://192.168.1.1:49652/upnp/control/WANIPConn1",
			UDN:          "uuid:00000000-0000-4000-8000-000000000001",
			FriendlyName: "Huawei IGD",
			Manufacturer: "Huawei",
			ModelName:    "Huawei EchoLife Series",
		},
	}
}

// Seed adds entries directly as if the router already had them (e.g. the 5
// baseline Tailscale/ZeroTier mappings). They do not count as LANtern adds.
func (f *FakeIGD) Seed(ms []RouterMapping) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range ms {
		m.Protocol = normalizeProto(m.Protocol)
		k := m.Key()
		if _, ok := f.entries[k]; !ok {
			f.order = append(f.order, k)
		}
		f.entries[k] = m
	}
}

// SetAvailable toggles whether discovery succeeds (network outage simulation).
func (f *FakeIGD) SetAvailable(v bool) {
	f.mu.Lock()
	f.available = v
	f.mu.Unlock()
}

// SetExternalIP sets the IP returned by ExternalIP.
func (f *FakeIGD) SetExternalIP(ip string) {
	f.mu.Lock()
	f.externalIP = ip
	f.mu.Unlock()
}

// SetExternalIPError makes ExternalIP return err (nil clears it).
func (f *FakeIGD) SetExternalIPError(err error) {
	f.mu.Lock()
	f.extIPErr = err
	f.mu.Unlock()
}

// SetListError makes List fail with err (nil clears it).
func (f *FakeIGD) SetListError(err error) {
	f.mu.Lock()
	f.listErr = err
	f.mu.Unlock()
}

// FailNext makes the next call of op (Discover, List, GetSpecific, Add,
// Delete, ExternalIP) return err once.
func (f *FakeIGD) FailNext(op string, err error) {
	f.mu.Lock()
	f.opErrs[op] = err
	f.mu.Unlock()
}

// FailAlways makes every call of op return err (nil clears it).
func (f *FakeIGD) FailAlways(op string, err error) {
	f.mu.Lock()
	if err == nil {
		delete(f.opErrPersist, op)
	} else {
		f.opErrPersist[op] = err
	}
	f.mu.Unlock()
}

// SetBeforeAdd installs a hook invoked before a successful add (nil clears).
func (f *FakeIGD) SetBeforeAdd(fn func(RouterMapping) error) {
	f.mu.Lock()
	f.beforeAdd = fn
	f.mu.Unlock()
}

// SetDeleteKeep installs a hook consulted by Delete (nil clears it).
// Returning keep=true leaves the entry in place and makes Delete return the
// returned error; returning keep=false proceeds with the removal (and still
// returns the returned error, which may be nil), modeling a router whose
// DeletePortMapping reports a fault after removing the entry.
func (f *FakeIGD) SetDeleteKeep(fn func(m RouterMapping) (error, bool)) {
	f.mu.Lock()
	f.deleteKeep = fn
	f.mu.Unlock()
}

// SimulateHuaweiDeleteRule models the home Huawei modem: DeletePortMapping for
// an entry whose internal client is not one of localIPs returns UPnP 714
// (NoSuchEntryInArray) while the entry stays in the table. Entries targeting a
// local IP delete normally (nil clears the rule when called with no IPs).
func (f *FakeIGD) SimulateHuaweiDeleteRule(localIPs ...string) {
	if len(localIPs) == 0 {
		f.SetDeleteKeep(nil)
		return
	}
	allowed := map[string]bool{}
	for _, ip := range localIPs {
		allowed[ip] = true
	}
	f.SetDeleteKeep(func(m RouterMapping) (error, bool) {
		if allowed[m.InternalIP] {
			return nil, false
		}
		return &UPnPError{Op: "DeletePortMapping", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}, true
	})
}

// Entries returns a snapshot of the current router table in enumeration order.
func (f *FakeIGD) Entries() []RouterMapping {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]RouterMapping, 0, len(f.order))
	for _, k := range f.order {
		if m, ok := f.entries[k]; ok {
			out = append(out, m)
		}
	}
	return out
}

// Adds returns every successful Add call (in order).
func (f *FakeIGD) Adds() []RouterMapping {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]RouterMapping(nil), f.adds...)
}

// Deletes returns every successful Delete key ("PROTO/port").
func (f *FakeIGD) Deletes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deletes...)
}

// Discovers returns how many times Discover was called.
func (f *FakeIGD) Discovers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discovers
}

// RemoveDirect deletes an entry as if it vanished on the router (lease expiry
// or modem reboot), without recording a Delete call.
func (f *FakeIGD) RemoveDirect(protocol string, externalPort int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := MappingKey(protocol, externalPort)
	delete(f.entries, k)
	for i, o := range f.order {
		if o == k {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
}

func (f *FakeIGD) takeErr(op string) error {
	if err := f.opErrs[op]; err != nil {
		delete(f.opErrs, op)
		return err
	}
	return f.opErrPersist[op]
}

func (f *FakeIGD) Discover(ctx context.Context) (DeviceInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discovers++
	if err := f.takeErr("Discover"); err != nil {
		return DeviceInfo{}, err
	}
	if !f.available {
		return DeviceInfo{}, fmt.Errorf("%w: fake router unavailable", ErrNoGateway)
	}
	f.info.DiscoveredAt = time.Now()
	return f.info, nil
}

func (f *FakeIGD) Info() DeviceInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.available {
		return DeviceInfo{}
	}
	return f.info
}

func (f *FakeIGD) List(ctx context.Context) ([]RouterMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr("List"); err != nil {
		return nil, err
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	if !f.available {
		return nil, ErrNoGateway
	}
	out := make([]RouterMapping, 0, len(f.order))
	for _, k := range f.order {
		if m, ok := f.entries[k]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *FakeIGD) GetSpecific(ctx context.Context, protocol string, externalPort int) (RouterMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr("GetSpecific"); err != nil {
		return RouterMapping{}, err
	}
	k := MappingKey(protocol, externalPort)
	m, ok := f.entries[k]
	if !ok {
		return RouterMapping{}, &UPnPError{Op: "GetSpecificPortMappingEntry", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}
	}
	return m, nil
}

func (f *FakeIGD) Add(ctx context.Context, m RouterMapping) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr("Add"); err != nil {
		return err
	}
	if !f.available {
		return ErrNoGateway
	}
	m.Protocol = normalizeProto(m.Protocol)
	if f.beforeAdd != nil {
		if err := f.beforeAdd(m); err != nil {
			return err
		}
	}
	k := m.Key()
	_, exists := f.entries[k]
	if !exists && len(f.entries) >= f.capacity {
		// Huawei behavior: table full -> 500 Internal Server Error.
		return &UPnPError{Op: "AddPortMapping", Code: CodeTableFull, Desc: "Internal Server Error"}
	}
	if !exists {
		f.order = append(f.order, k)
	}
	f.entries[k] = m
	f.adds = append(f.adds, m)
	return nil
}

func (f *FakeIGD) Delete(ctx context.Context, protocol string, externalPort int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr("Delete"); err != nil {
		return err
	}
	if !f.available {
		return ErrNoGateway
	}
	k := MappingKey(protocol, externalPort)
	m, ok := f.entries[k]
	if !ok {
		return &UPnPError{Op: "DeletePortMapping", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}
	}
	deleteErr := error(nil)
	if f.deleteKeep != nil {
		if err, keep := f.deleteKeep(m); keep {
			return err
		} else {
			deleteErr = err
		}
	}
	delete(f.entries, k)
	for i, o := range f.order {
		if o == k {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
	f.deletes = append(f.deletes, k)
	return deleteErr
}

func (f *FakeIGD) ExternalIP(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr("ExternalIP"); err != nil {
		return "", err
	}
	if f.extIPErr != nil {
		return "", f.extIPErr
	}
	if !f.available {
		return "", ErrNoGateway
	}
	return f.externalIP, nil
}

// Keys returns the sorted keys of the fake table (helpers for tests).
func (f *FakeIGD) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.entries))
	for k := range f.entries {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func normalizeProto(p string) string {
	switch p {
	case "udp", "UDP":
		return "UDP"
	default:
		return "TCP"
	}
}
