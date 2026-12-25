package upnp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// baselineMappings reproduces the 5 non-owned mappings that exist on the home
// modem (4 Tailscale + 1 ZeroTier), including the live description variants.
func baselineMappings() []RouterMapping {
	return []RouterMapping{
		{Protocol: "UDP", ExternalPort: 54726, InternalPort: 54726, InternalIP: "192.168.1.100", Description: "ZeroTier/0000000000@54726", Enabled: true, LeaseDuration: 0},
		{Protocol: "UDP", ExternalPort: 41641, InternalPort: 41641, InternalIP: "192.168.1.115", Description: "tailscale-device", Enabled: true, LeaseDuration: 7200},
		{Protocol: "UDP", ExternalPort: 14940, InternalPort: 41641, InternalIP: "192.168.1.18", Description: "tailscale-portmap", Enabled: true, LeaseDuration: 7200},
		{Protocol: "UDP", ExternalPort: 30399, InternalPort: 41641, InternalIP: "192.168.1.59", Description: "tailscale-portmap", Enabled: true, LeaseDuration: 7200},
	}
}

type testEnv struct {
	t      *testing.T
	st     *store.Store
	center *notify.Center
	igd    *FakeIGD
	svc    *Service
}

func newTestEnv(t *testing.T, igd *FakeIGD, mutate func(*Options)) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "upnp-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if igd == nil {
		igd = NewFakeIGD()
		igd.Seed(baselineMappings())
	}
	center := notify.NewCenter(st)
	opts := Options{
		Store:    st,
		Center:   center,
		IGD:      igd,
		Logger:   quietLog(),
		LocalIPs: []string{"192.168.1.59"},
	}
	if mutate != nil {
		mutate(&opts)
	}
	svc := New(opts)
	return &testEnv{t: t, st: st, center: center, igd: igd, svc: svc}
}

func (e *testEnv) notifications() []store.Notification {
	e.t.Helper()
	items, _, err := e.st.ListNotifications(context.Background(), 100)
	if err != nil {
		e.t.Fatalf("list notifications: %v", err)
	}
	return items
}

func TestErrorsClassification(t *testing.T) {
	tableFull := &UPnPError{Op: "AddPortMapping", Code: CodeTableFull, Desc: "Internal Server Error"}
	noSuch := &UPnPError{Op: "GetSpecificPortMappingEntry", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}
	idx := &UPnPError{Op: "GetGenericPortMappingEntry", Code: CodeArrayIndexInvalid}
	unsupported := &UPnPError{Op: "GetPortMappingNumberOfEntries", Code: CodeInvalidAction}

	if got, ok := CodeOf(tableFull); !ok || got != 500 {
		t.Fatalf("CodeOf(tableFull) = %d, %v", got, ok)
	}
	if !IsTableFullVendorError(tableFull) || !IsTableFullVendorError(&UPnPError{Code: CodeNoPortMapsAvailable}) {
		t.Error("table-full classification should accept 500 and 728")
	}
	if IsTableFullVendorError(&UPnPError{Code: CodeConflictInMapping}) {
		t.Error("718 ConflictInMapping must not be classified as table-full")
	}
	if IsTableFullVendorError(errors.New("plain")) {
		t.Error("plain error must not be table-full")
	}
	if !IsNoSuchEntry(noSuch) || IsNoSuchEntry(tableFull) {
		t.Error("714 classification wrong")
	}
	if !IsCode(idx, CodeArrayIndexInvalid) {
		t.Error("713 classification wrong")
	}
	if !IsUnsupportedAction(unsupported) {
		t.Error("401 classification wrong")
	}
	if !strings.Contains(tableFull.Error(), "code=500") {
		t.Errorf("error string = %q", tableFull.Error())
	}
	// Wrapped errors still classify.
	wrapped := fmt.Errorf("wrapper: %w", noSuch)
	if !IsNoSuchEntry(wrapped) {
		t.Error("wrapped 714 not detected")
	}
}

func TestOwnedDescriptionAndPrefix(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"", "lantern"},
		{"nas-web", "lantern: nas-web"},
		{"lantern: nas-web", "lantern: nas-web"},
		{"  spaced  ", "lantern: spaced"},
	}
	for _, c := range cases {
		if got := OwnedDescription(c.name); got != c.want {
			t.Errorf("OwnedDescription(%q) = %q, want %q", c.name, got, c.want)
		}
		if !HasOwnedDescription(OwnedDescription(c.name)) {
			t.Errorf("OwnedDescription(%q) not recognized", c.name)
		}
	}
	if HasOwnedDescription("tailscale-portmap") || HasOwnedDescription("ZeroTier/0000000000@54726") {
		t.Error("non-owned descriptions must not match")
	}
	if HasOwnedDescription("lanternhouse") {
		t.Error("prefix must be 'lantern' or 'lantern: '")
	}
	if DisplayName("lantern: nas-web") != "nas-web" || DisplayName("lantern") != "" || DisplayName("tailscale") != "tailscale" {
		t.Error("DisplayName wrong")
	}
	if got := OwnedDescription(strings.Repeat("x", 200)); len(got) > MaxDescriptionLen {
		t.Errorf("description too long: %d", len(got))
	}
	if got := OwnedDescription("中文名称测试"); !strings.HasPrefix(got, "lantern: ") {
		t.Errorf("unicode description = %q", got)
	}
}

func TestIsOwnedRouterMapping(t *testing.T) {
	row := &OwnedLedgerRow{ID: 7, Protocol: "TCP", ExternalPort: 45001, InternalPort: 45001, InternalIP: "192.168.1.59", Description: "lantern: web"}
	cases := []struct {
		name string
		m    RouterMapping
		row  *OwnedLedgerRow
		want bool
	}{
		{"ledger exact match", RouterMapping{Protocol: "TCP", ExternalPort: 45001, InternalPort: 45001, InternalIP: "192.168.1.59", Description: "lantern: web"}, row, true},
		{"ledger match even if desc stripped", RouterMapping{Protocol: "TCP", ExternalPort: 45001, InternalPort: 45001, InternalIP: "192.168.1.59", Description: "web"}, row, true},
		{"ledger mismatch target", RouterMapping{Protocol: "TCP", ExternalPort: 45001, InternalPort: 45002, InternalIP: "192.168.1.59", Description: "other"}, row, false},
		{"prefix without ledger row", RouterMapping{Protocol: "TCP", ExternalPort: 45001, InternalPort: 1, InternalIP: "192.168.1.128", Description: "lantern: orphan"}, nil, true},
		{"non-owned", RouterMapping{Protocol: "UDP", ExternalPort: 54726, InternalPort: 54726, InternalIP: "192.168.1.100", Description: "ZeroTier/x@54726"}, nil, false},
	}
	for _, c := range cases {
		if got := IsOwnedRouterMapping(c.m, c.row); got != c.want {
			t.Errorf("%s: IsOwnedRouterMapping = %v, want %v", c.name, got, c.want)
		}
	}
	// Deterministic non-owned ids: negative, stable.
	a := NonOwnedID("UDP", 54726)
	b := NonOwnedID("udp", 54726)
	if a >= 0 || a != b {
		t.Errorf("NonOwnedID = %d / %d", a, b)
	}
	if NonOwnedID("TCP", 54726) == a {
		t.Error("different protocol should yield different id")
	}
	for _, c := range []struct {
		proto string
		port  int
	}{{"TCP", 1}, {"UDP", 45678}, {"TCP", 65535}, {"UDP", 65535}} {
		p, port, ok := DecodeNonOwnedID(NonOwnedID(c.proto, c.port))
		if !ok || p != c.proto || port != c.port {
			t.Errorf("roundtrip %s/%d = %s/%d/%v", c.proto, c.port, p, port, ok)
		}
	}
	if _, _, ok := DecodeNonOwnedID(0); ok {
		t.Error("0 must not decode")
	}
	if _, _, ok := DecodeNonOwnedID(-1_000_000_001); ok {
		t.Error("out-of-range synthesized id must not decode")
	}
}

func TestLeaseRemaining(t *testing.T) {
	now := int64(1_000_000)
	if LeaseRemaining(0, now-100, now) != nil {
		t.Error("permanent lease must return nil")
	}
	got := LeaseRemaining(120, now-30, now)
	if got == nil || *got != 90 {
		t.Errorf("remaining = %v, want 90", got)
	}
	got = LeaseRemaining(120, now-500, now)
	if got == nil || *got != 0 {
		t.Errorf("expired remaining = %v, want 0", got)
	}
}

func TestListMergesRouterAndLedger_AllBaselineNotOwned(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	resp, err := e.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Count != 4 || len(resp.Mappings) != 4 {
		t.Fatalf("count = %d, want 4", resp.Count)
	}
	for _, m := range resp.Mappings {
		if m.Owned {
			t.Errorf("baseline mapping %s/%d reported owned", m.Protocol, m.ExternalPort)
		}
		if m.Source != SourceUPnP {
			t.Errorf("source = %q, want upnp", m.Source)
		}
		if m.ID >= 0 {
			t.Errorf("non-owned id should be negative, got %d", m.ID)
		}
		if !m.Present {
			t.Errorf("mapping %d should be present", m.ExternalPort)
		}
	}
	if !resp.Router.Available || resp.Router.Used != 4 || resp.Router.Capacity != 64 {
		t.Errorf("router status = %+v", resp.Router)
	}
	if resp.Router.ControlURL == "" {
		t.Error("control_url should be filled")
	}
	// No writes happened.
	if len(e.igd.Adds()) != 0 || len(e.igd.Deletes()) != 0 {
		t.Errorf("list performed writes: adds=%d deletes=%d", len(e.igd.Adds()), len(e.igd.Deletes()))
	}
}

func TestListDegradedWhenRouterUnavailable(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	// Create an owned mapping first.
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45001, InternalPort: 45001, InternalIP: "192.168.1.59", Name: "web"}); err != nil {
		t.Fatal(err)
	}
	e.igd.SetAvailable(false)
	resp, err := e.svc.List(ctx)
	if err != nil {
		t.Fatalf("List should degrade, not error: %v", err)
	}
	if resp.Router.Available {
		t.Error("router.available should be false")
	}
	if resp.Router.LastError == "" {
		t.Error("router.last_error should be set")
	}
	if resp.Count != 1 || !resp.Mappings[0].Owned || resp.Mappings[0].Present {
		t.Errorf("degraded list should return ledger cache: %+v", resp.Mappings)
	}
}

func TestCreatePrecheckConflictAndOwnedUpdate(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()

	// 1) Conflict with an existing non-owned entry (exact baseline key).
	_, err := e.svc.Create(ctx, CreateRequest{Protocol: "UDP", ExternalPort: 54726, InternalPort: 9000, InternalIP: "192.168.1.59", Name: "steal"})
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("want ConflictError, got %v", err)
	}
	if ce.Existing.Protocol != "UDP" || ce.Existing.ExternalPort != 54726 || ce.Existing.InternalIP != "192.168.1.100" {
		t.Errorf("conflict existing = %+v", ce.Existing)
	}
	if len(e.igd.Adds()) != 0 {
		t.Fatal("conflict path must not call AddPortMapping")
	}
	// Baseline untouched.
	entries := e.igd.Entries()
	if entries[0].Description != "ZeroTier/0000000000@54726" {
		t.Errorf("baseline ZeroTier modified: %+v", entries[0])
	}

	// 2) New mapping -> 201-equivalent, owned, prefixed description.
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45001, InternalPort: 8080, InternalIP: "192.168.1.59", Name: "nas-web", LeaseDuration: 120})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !pm.Owned || pm.Source != SourceLantern || pm.ID <= 0 || pm.Name != "nas-web" {
		t.Errorf("created mapping = %+v", pm)
	}
	routerEntry, err := e.igd.GetSpecific(ctx, "TCP", 45001)
	if err != nil {
		t.Fatalf("router entry missing: %v", err)
	}
	if routerEntry.Description != "lantern: nas-web" || routerEntry.LeaseDuration != 120 || routerEntry.InternalIP != "192.168.1.59" || routerEntry.InternalPort != 8080 {
		t.Errorf("router entry = %+v", routerEntry)
	}
	if pm.LeaseRemaining == nil || *pm.LeaseRemaining > 120 || *pm.LeaseRemaining < 115 {
		t.Errorf("lease_remaining = %v", pm.LeaseRemaining)
	}

	// 3) Same port again without overwrite: owned existing -> allowed update.
	pm2, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45001, InternalPort: 8081, InternalIP: "192.168.1.59", Name: "nas-web-v2", LeaseDuration: 0})
	if err != nil {
		t.Fatalf("owned update: %v", err)
	}
	if pm2.ID != pm.ID || pm2.InternalPort != 8081 || pm2.LeaseDuration != 0 || pm2.Name != "nas-web-v2" {
		t.Errorf("updated mapping = %+v", pm2)
	}
	ledger, err := e.st.ListOwnedMappings(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].InternalPort != 8081 {
		t.Errorf("ledger after update = %+v, err=%v", ledger, err)
	}

	// 4) Empty name keeps the previous owned description.
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45001, InternalPort: 8082, InternalIP: "192.168.1.59"}); err != nil {
		t.Fatalf("update with empty name: %v", err)
	}
	if r, _ := e.igd.GetSpecific(ctx, "TCP", 45001); r.Description != "lantern: nas-web-v2" {
		t.Errorf("description after empty-name update = %q", r.Description)
	}

	// 5) overwrite=true on a non-owned baseline port is allowed and replaces it.
	pm3, err := e.svc.Create(ctx, CreateRequest{Protocol: "UDP", ExternalPort: 54726, InternalPort: 9000, InternalIP: "192.168.1.59", Name: "zt-replaced", Overwrite: true})
	if err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if !pm3.Owned {
		t.Errorf("overwritten mapping should become owned: %+v", pm3)
	}
	if r, _ := e.igd.GetSpecific(ctx, "UDP", 54726); r.InternalIP != "192.168.1.59" || r.Description != "lantern: zt-replaced" {
		t.Errorf("overwrite did not apply: %+v", r)
	}
}

func TestCreateValidation(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	bad := []CreateRequest{
		{Protocol: "ICMP", ExternalPort: 1, InternalPort: 1, InternalIP: "192.168.1.59"},
		{Protocol: "TCP", ExternalPort: 0, InternalPort: 1, InternalIP: "192.168.1.59"},
		{Protocol: "TCP", ExternalPort: 65536, InternalPort: 1, InternalIP: "192.168.1.59"},
		{Protocol: "TCP", ExternalPort: 1000, InternalPort: 0, InternalIP: "192.168.1.59"},
		{Protocol: "TCP", ExternalPort: 1000, InternalPort: 80, InternalIP: "not-an-ip"},
		{Protocol: "TCP", ExternalPort: 1000, InternalPort: 80, InternalIP: "::1"},
		{Protocol: "TCP", ExternalPort: 1000, InternalPort: 80, InternalIP: "192.168.1.59", LeaseDuration: -1},
	}
	for i, req := range bad {
		_, err := e.svc.Create(ctx, req)
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("case %d: want ValidationError, got %v", i, err)
		}
	}
	// Default protocol TCP, lowercase tolerated.
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "tcp", ExternalPort: 45002, InternalPort: 80, InternalIP: " 192.168.1.59 "})
	if err != nil {
		t.Fatalf("lowercase protocol: %v", err)
	}
	if pm.Protocol != "TCP" || pm.InternalIP != "192.168.1.59" {
		t.Errorf("normalized = %+v", pm)
	}
	// Unknown device_id -> validation error.
	id := int64(999)
	_, err = e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45003, InternalPort: 80, InternalIP: "192.168.1.59", DeviceID: &id})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Errorf("unknown device: want ValidationError, got %v", err)
	}
}

func TestTableFullCapacity64(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	// Seed 60 more entries -> 64 total (baseline 4 + 60).
	extra := make([]RouterMapping, 0, 60)
	for i := 0; i < 60; i++ {
		extra = append(extra, RouterMapping{Protocol: "TCP", ExternalPort: 50000 + i, InternalPort: 50000 + i, InternalIP: "192.168.1.102", Description: "filler", Enabled: true})
	}
	e.igd.Seed(extra)
	if got := len(e.igd.Entries()); got != 64 {
		t.Fatalf("seeded entries = %d", got)
	}

	// Create must refuse before touching the router: 409 table full.
	_, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45001, InternalPort: 45001, InternalIP: "192.168.1.59", Name: "new"})
	if !errors.Is(err, ErrTableFull) {
		t.Fatalf("want ErrTableFull, got %v", err)
	}
	if len(e.igd.Adds()) != 0 {
		t.Fatal("AddPortMapping must not be called when enumeration already shows 64 entries")
	}
	if st := e.svc.Status(); !st.Degraded || st.Used != 64 {
		t.Errorf("status after table full = %+v", st)
	}
	// User-visible notification.
	found := false
	for _, n := range e.notifications() {
		if n.Kind == "upnp" && strings.Contains(n.Title, "映射表已满") {
			found = true
		}
	}
	if !found {
		t.Error("expected a table-full notification")
	}

	// Updating an existing owned mapping is still possible at capacity.
	// Free one slot first? No: make an owned mapping while there is room,
	// then verify update at capacity.
	e2 := newTestEnv(t, nil, nil)
	if _, err := e2.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45010, InternalPort: 45010, InternalIP: "192.168.1.59", Name: "keep"}); err != nil {
		t.Fatal(err)
	}
	extra2 := make([]RouterMapping, 0, 59)
	for i := 0; i < 59; i++ {
		extra2 = append(extra2, RouterMapping{Protocol: "TCP", ExternalPort: 51000 + i, InternalPort: 51000 + i, InternalIP: "192.168.1.102", Description: "filler", Enabled: true})
	}
	e2.igd.Seed(extra2)
	if len(e2.igd.Entries()) != 64 {
		t.Fatalf("e2 entries = %d", len(e2.igd.Entries()))
	}
	if _, err := e2.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45010, InternalPort: 45011, InternalIP: "192.168.1.59", Name: "keep"}); err != nil {
		t.Errorf("owned update at capacity should still work: %v", err)
	}
	// A brand-new mapping is still refused.
	if _, err := e2.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45012, InternalPort: 45012, InternalIP: "192.168.1.59"}); !errors.Is(err, ErrTableFull) {
		t.Errorf("new mapping at capacity: want ErrTableFull, got %v", err)
	}
}

// blindSpecificIGD models the home Huawei modem's quirk: GetSpecific returns
// 714 for entries whose internal client is not the caller (so Tailscale /
// ZeroTier entries look "absent" through GetSpecific even though they are in
// the enumeration).
type blindSpecificIGD struct{ *FakeIGD }

func (b *blindSpecificIGD) GetSpecific(ctx context.Context, protocol string, externalPort int) (RouterMapping, error) {
	entries, err := b.FakeIGD.List(ctx)
	if err != nil {
		return RouterMapping{}, err
	}
	k := MappingKey(protocol, externalPort)
	for _, e := range entries {
		if e.Key() == k {
			if e.InternalIP == "192.168.1.59" {
				return e, nil
			}
			return RouterMapping{},
				&UPnPError{Op: "GetSpecificPortMappingEntry", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}
		}
	}
	return RouterMapping{}, &UPnPError{Op: "GetSpecificPortMappingEntry", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}
}

func TestCreateConflictWhenGetSpecificIsBlind(t *testing.T) {
	fake := NewFakeIGD()
	fake.Seed(baselineMappings())
	e := newTestEnv(t, fake, nil)
	e.svc.igd = &blindSpecificIGD{FakeIGD: fake}
	ctx := context.Background()

	// UDP 54726 exists (ZeroTier, internal IP .100): GetSpecific says 714 but
	// the enumeration lists it -> must still be a 409 conflict with the real
	// existing entry, and never silently overwrite.
	_, err := e.svc.Create(ctx, CreateRequest{Protocol: "UDP", ExternalPort: 54726, InternalPort: 9000, InternalIP: "192.168.1.59", Name: "steal"})
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("want ConflictError, got %v", err)
	}
	if ce.Existing.InternalIP != "192.168.1.100" || ce.Existing.InternalPort != 54726 || ce.Existing.Name == "" {
		t.Errorf("existing = %+v", ce.Existing)
	}
	if len(fake.Adds()) != 0 {
		t.Fatal("AddPortMapping called despite conflict")
	}
	// Readback and delete-by-key also rely on the enumeration.
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45678, InternalPort: 45678, InternalIP: "192.168.1.59", Name: "ok"})
	if err != nil || !pm.Owned {
		t.Fatalf("create with blind GetSpecific: %+v err=%v", pm, err)
	}
	// Deleting a non-owned baseline entry by query must still report NotOwned.
	var ne *NotOwnedError
	if err := e.svc.Delete(ctx, DeleteRequest{Protocol: "UDP", ExternalPort: 14940}); !errors.As(err, &ne) {
		t.Errorf("delete non-owned with blind GetSpecific: want NotOwnedError, got %v", err)
	}
}

func TestTableFullVendor500Race(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	// Enumeration reports 4, but the router rejects the write with 500 (race:
	// another client filled the table between our enum and add).
	e.igd.FailNext("Add", &UPnPError{Op: "AddPortMapping", Code: CodeTableFull, Desc: "Internal Server Error"})
	_, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45020, InternalPort: 45020, InternalIP: "192.168.1.59"})
	if !errors.Is(err, ErrTableFull) {
		t.Fatalf("want ErrTableFull for vendor 500, got %v", err)
	}
	// No ledger row was written.
	if rows, _ := e.st.ListOwnedMappings(ctx); len(rows) != 0 {
		t.Errorf("ledger should stay empty, got %+v", rows)
	}
	// Degraded flag set.
	if st := e.svc.Status(); !st.Degraded {
		t.Errorf("expected degraded mode: %+v", st)
	}
}

func TestCreateRouterError502(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	e.igd.FailAlways("Add", errors.New("boom"))
	_, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45030, InternalPort: 45030, InternalIP: "192.168.1.59"})
	var re *RouterError
	if !errors.As(err, &re) {
		t.Fatalf("want RouterError, got %v", err)
	}
	if re.Detail() == "" {
		t.Error("RouterError.Detail empty")
	}
	// Router unreachable -> RouterError too.
	e.igd.FailAlways("Add", nil)
	e.igd.SetAvailable(false)
	_, err = e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45031, InternalPort: 45031, InternalIP: "192.168.1.59"})
	if !errors.As(err, &re) {
		t.Fatalf("unreachable: want RouterError, got %v", err)
	}
}

func TestDeleteOwnershipProtection(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	// Create owned mapping.
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45040, InternalPort: 80, InternalIP: "192.168.1.59", Name: "del-me"})
	if err != nil {
		t.Fatal(err)
	}

	// Deleting a non-owned mapping without force -> NotOwnedError, router untouched.
	err = e.svc.Delete(ctx, DeleteRequest{Protocol: "UDP", ExternalPort: 54726})
	var ne *NotOwnedError
	if !errors.As(err, &ne) {
		t.Fatalf("want NotOwnedError, got %v", err)
	}
	if ne.Existing.Description != "ZeroTier/0000000000@54726" {
		t.Errorf("not-owned existing = %+v", ne.Existing)
	}
	if len(e.igd.Deletes()) != 0 {
		t.Fatal("non-owned delete must not call DeletePortMapping without force")
	}
	if _, err := e.igd.GetSpecific(ctx, "UDP", 54726); err != nil {
		t.Fatal("baseline entry must still be present")
	}

	// Negative synthesized id from GET (non-owned) without force -> 409.
	list, _ := e.svc.List(ctx)
	var nonOwnedID int64
	for _, m := range list.Mappings {
		if !m.Owned {
			nonOwnedID = m.ID
			break
		}
	}
	if nonOwnedID >= 0 {
		t.Fatalf("non-owned id = %d", nonOwnedID)
	}
	// Negative id decodes to (protocol, external_port) on its own.
	if proto, port, ok := DecodeNonOwnedID(nonOwnedID); !ok || proto != "UDP" || port != 54726 {
		t.Errorf("DecodeNonOwnedID = %q,%d,%v", proto, port, ok)
	}
	if err := e.svc.Delete(ctx, DeleteRequest{ID: nonOwnedID}); !errors.As(err, &ne) {
		t.Errorf("negative id without force: want NotOwnedError, got %v", err)
	}
	// A mismatching query pair is a validation error.
	var ve *ValidationError
	if err := e.svc.Delete(ctx, DeleteRequest{ID: nonOwnedID, Protocol: "TCP", ExternalPort: 54726}); !errors.As(err, &ve) {
		t.Errorf("mismatched query: want ValidationError, got %v", err)
	}

	// Owned delete by ledger id works.
	if err := e.svc.Delete(ctx, DeleteRequest{ID: pm.ID}); err != nil {
		t.Fatalf("delete owned: %v", err)
	}
	if _, err := e.igd.GetSpecific(ctx, "TCP", 45040); !IsNoSuchEntry(err) {
		t.Errorf("owned entry should be gone, got %v", err)
	}
	rows, _ := e.st.ListOwnedMappings(ctx)
	if len(rows) != 0 {
		t.Errorf("ledger should be empty, got %+v", rows)
	}
	// Deleting again -> not found.
	if err := e.svc.Delete(ctx, DeleteRequest{ID: pm.ID}); !errors.Is(err, ErrMappingNotFound) {
		t.Errorf("second delete: want ErrMappingNotFound, got %v", err)
	}

	// Owned delete by query params (no id).
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45041, InternalPort: 80, InternalIP: "192.168.1.59"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(ctx, DeleteRequest{Protocol: "TCP", ExternalPort: 45041}); err != nil {
		t.Fatalf("delete by query: %v", err)
	}

	// Force delete of a non-owned mapping (explicit user action) works and
	// leaves the ledger alone.
	if err := e.svc.Delete(ctx, DeleteRequest{Protocol: "UDP", ExternalPort: 54726, Force: true}); err != nil {
		t.Fatalf("force delete: %v", err)
	}
	if _, err := e.igd.GetSpecific(ctx, "UDP", 54726); !IsNoSuchEntry(err) {
		t.Errorf("force-deleted entry should be gone, got %v", err)
	}
	// Other baseline entries untouched.
	if len(e.igd.Entries()) != 3 {
		t.Errorf("entries = %d, want 3", len(e.igd.Entries()))
	}
}

func TestDeleteLedgerOnlyWhenRouterLost(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45050, InternalPort: 80, InternalIP: "192.168.1.59"})
	if err != nil {
		t.Fatal(err)
	}
	e.igd.RemoveDirect("TCP", 45050)
	// Entry already gone on the router: delete cleans the ledger idempotently.
	if err := e.svc.Delete(ctx, DeleteRequest{ID: pm.ID}); err != nil {
		t.Fatalf("delete ledger-only: %v", err)
	}
	if rows, _ := e.st.ListOwnedMappings(ctx); len(rows) != 0 {
		t.Errorf("ledger should be empty: %+v", rows)
	}
}

func TestReconcileRebuildsMissingOwnedAndNotifies(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45060, InternalPort: 45060, InternalIP: "192.168.1.59", Name: "svc", LeaseDuration: 0})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate modem reboot: all mappings lost (baseline too).
	for _, m := range e.igd.Entries() {
		e.igd.RemoveDirect(m.Protocol, m.ExternalPort)
	}
	if len(e.igd.Entries()) != 0 {
		t.Fatal("fake router should be empty")
	}
	// One reconcile pass (as startup / periodic / sync does).
	if err := e.svc.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.reconcileLocked(ctx, "startup")
	e.svc.release()
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if n != 1 {
		t.Errorf("rebuilt = %d, want 1", n)
	}
	got, err := e.igd.GetSpecific(ctx, "TCP", 45060)
	if err != nil {
		t.Fatalf("rebuilt entry missing: %v", err)
	}
	if got.Description != "lantern: svc" || got.InternalIP != "192.168.1.59" || got.InternalPort != 45060 {
		t.Errorf("rebuilt entry = %+v", got)
	}
	// Notification says "已自动重建 1 条端口映射".
	found := false
	for _, n := range e.notifications() {
		if n.Kind == "upnp" && strings.Contains(n.Title, "已自动重建 1 条端口映射") {
			found = true
			if !strings.Contains(n.Body, "TCP 45060") {
				t.Errorf("notification body = %q", n.Body)
			}
		}
	}
	if !found {
		t.Errorf("missing rebuild notification; got %+v", e.notifications())
	}
	// Non-owned mappings are never rebuilt even if they vanished.
	if len(e.igd.Entries()) != 1 {
		t.Errorf("router entries = %d, want only the owned one", len(e.igd.Entries()))
	}
	// Ledger row last_applied_at was touched.
	rows, _ := e.st.ListOwnedMappings(ctx)
	if len(rows) != 1 || rows[0].LastAppliedAt < pm.UpdatedAt {
		t.Errorf("ledger after rebuild = %+v", rows)
	}
	// Second reconcile with entry present: no rebuild, no new notification.
	before := len(e.notifications())
	_ = e.svc.acquire(ctx)
	n, err = e.svc.reconcileLocked(ctx, "periodic")
	e.svc.release()
	if err != nil || n != 0 {
		t.Errorf("second reconcile = %d, %v", n, err)
	}
	if after := len(e.notifications()); after != before {
		t.Errorf("unexpected notification on stable reconcile: %d -> %d", before, after)
	}
}

func TestReconcileLeaseRenewal(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var clockMu sync.Mutex
	clock := now
	nowFn := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }

	e := newTestEnv(t, nil, func(o *Options) { o.Now = nowFn })
	ctx := context.Background()
	// Short lease 10s: renew period = 5s.
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45070, InternalPort: 45070, InternalIP: "192.168.1.59", Name: "short", LeaseDuration: 10}); err != nil {
		t.Fatal(err)
	}
	addsAfterCreate := len(e.igd.Adds())
	// Within 5s: no renewal.
	clock = now.Add(3 * time.Second)
	_ = e.svc.acquire(ctx)
	n, err := e.svc.reconcileLocked(ctx, "periodic")
	e.svc.release()
	if err != nil || n != 0 || len(e.igd.Adds()) != addsAfterCreate {
		t.Fatalf("early reconcile should not renew: n=%d err=%v adds=%d", n, err, len(e.igd.Adds()))
	}
	// After 5s: renewed via AddPortMapping with identical params.
	clock = now.Add(6 * time.Second)
	_ = e.svc.acquire(ctx)
	n, err = e.svc.reconcileLocked(ctx, "periodic")
	e.svc.release()
	if err != nil {
		t.Fatalf("renew reconcile: %v", err)
	}
	if len(e.igd.Adds()) != addsAfterCreate+1 {
		t.Fatalf("adds = %d, want %d", len(e.igd.Adds()), addsAfterCreate+1)
	}
	last := e.igd.Adds()[len(e.igd.Adds())-1]
	if last.ExternalPort != 45070 || last.LeaseDuration != 10 || last.Description != "lantern: short" {
		t.Errorf("renewal params = %+v", last)
	}
	if n != 0 {
		t.Errorf("renewal is not a rebuild: n=%d", n)
	}
	rows, _ := e.st.ListOwnedMappings(ctx)
	if rows[0].LastAppliedAt != clock.Unix() {
		t.Errorf("last_applied_at = %d, want %d", rows[0].LastAppliedAt, clock.Unix())
	}
}

func TestReconcilePermanentMappingNotRenewed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var clockMu sync.Mutex
	clock := now
	nowFn := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }

	e := newTestEnv(t, nil, func(o *Options) { o.Now = nowFn })
	ctx := context.Background()
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45071, InternalPort: 45071, InternalIP: "192.168.1.59", LeaseDuration: 0}); err != nil {
		t.Fatal(err)
	}
	adds := len(e.igd.Adds())
	clock = now.Add(24 * time.Hour)
	_ = e.svc.acquire(ctx)
	_, err := e.svc.reconcileLocked(ctx, "periodic")
	e.svc.release()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.igd.Adds()) != adds {
		t.Errorf("permanent mapping should not be renewed; adds %d -> %d", adds, len(e.igd.Adds()))
	}
}

func TestReconcileAdoptsPrefixedButNeverNonOwned(t *testing.T) {
	igd := NewFakeIGD()
	igd.Seed(append(baselineMappings(), RouterMapping{
		Protocol: "TCP", ExternalPort: 45080, InternalPort: 45080, InternalIP: "192.168.1.59",
		Description: "lantern: adopted", Enabled: true, LeaseDuration: 0,
	}))
	e := newTestEnv(t, igd, nil)
	ctx := context.Background()
	_ = e.svc.acquire(ctx)
	_, err := e.svc.reconcileLocked(ctx, "periodic")
	e.svc.release()
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := e.st.ListOwnedMappings(ctx)
	if len(rows) != 1 || rows[0].ExternalPort != 45080 || rows[0].Description != "lantern: adopted" {
		t.Fatalf("adopted ledger = %+v", rows)
	}
	// Baseline entries were not adopted.
	resp, _ := e.svc.List(ctx)
	owned := 0
	for _, m := range resp.Mappings {
		if m.Owned {
			owned++
		}
	}
	if owned != 1 {
		t.Errorf("owned count = %d, want 1", owned)
	}
}

func TestReconcileNeverTouchesReplacedOwnedSlot(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45090, InternalPort: 80, InternalIP: "192.168.1.59", Name: "mine"}); err != nil {
		t.Fatal(err)
	}
	// Someone else's mapping now occupies the key.
	e.igd.RemoveDirect("TCP", 45090)
	e.igd.Seed([]RouterMapping{{Protocol: "TCP", ExternalPort: 45090, InternalPort: 9999, InternalIP: "192.168.1.128", Description: "other-app", Enabled: true}})
	adds := len(e.igd.Adds())
	_ = e.svc.acquire(ctx)
	n, err := e.svc.reconcileLocked(ctx, "periodic")
	e.svc.release()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || len(e.igd.Adds()) != adds {
		t.Errorf("reconcile must not overwrite non-owned occupant (n=%d adds=%d)", n, len(e.igd.Adds()))
	}
	got, _ := e.igd.GetSpecific(ctx, "TCP", 45090)
	if got.Description != "other-app" {
		t.Errorf("occupant modified: %+v", got)
	}
}

func TestReconcileTableFullDoesNotEvict(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45100, InternalPort: 45100, InternalIP: "192.168.1.59", Name: "mine"}); err != nil {
		t.Fatal(err)
	}
	// Router loses our mapping but fills up with other entries (4 baseline +
	// 59 filler + 1 other = 64).
	e.igd.RemoveDirect("TCP", 45100)
	fill := make([]RouterMapping, 0, 60)
	for i := 0; i < 59; i++ {
		fill = append(fill, RouterMapping{Protocol: "TCP", ExternalPort: 52000 + i, InternalPort: 52000 + i, InternalIP: "192.168.1.102", Description: "filler", Enabled: true})
	}
	fill = append(fill, RouterMapping{Protocol: "TCP", ExternalPort: 45101, InternalPort: 1, InternalIP: "192.168.1.102", Description: "other", Enabled: true})
	e.igd.Seed(fill)
	if got := len(e.igd.Entries()); got != 64 {
		t.Fatalf("entries = %d", got)
	}
	deletesBefore := len(e.igd.Deletes())
	_ = e.svc.acquire(ctx)
	n, err := e.svc.reconcileLocked(ctx, "startup")
	e.svc.release()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("cannot rebuild when table is full, got n=%d", n)
	}
	if len(e.igd.Deletes()) != deletesBefore {
		t.Error("reconcile must never delete/evict entries")
	}
	if got := len(e.igd.Entries()); got != 64 {
		t.Errorf("entries changed: %d", got)
	}
	st := e.svc.Status()
	if !st.Degraded || !strings.Contains(st.DegradedReason, "映射表已满") {
		t.Errorf("degraded status = %+v", st)
	}
	found := false
	for _, notif := range e.notifications() {
		if strings.Contains(notif.Title, "映射表已满") {
			found = true
		}
	}
	if !found {
		t.Error("expected table-full warning notification")
	}
	// Degraded list still shows the owned ledger row as present=false.
	resp, err := e.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foundLedger := false
	for _, m := range resp.Mappings {
		if m.Owned && m.ExternalPort == 45100 {
			foundLedger = true
			if m.Present {
				t.Error("missing owned mapping should have present=false")
			}
		}
	}
	if !foundLedger {
		t.Error("owned ledger row should still be listed")
	}
}

func TestReconcileVendor500RebuildRace(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45110, InternalPort: 45110, InternalIP: "192.168.1.59"}); err != nil {
		t.Fatal(err)
	}
	e.igd.RemoveDirect("TCP", 45110)
	// Race: enum says 4 entries but Add returns 500 (table full).
	e.igd.FailNext("Add", &UPnPError{Op: "AddPortMapping", Code: CodeTableFull, Desc: "Internal Server Error"})
	_ = e.svc.acquire(ctx)
	n, err := e.svc.reconcileLocked(ctx, "startup")
	e.svc.release()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("n = %d", n)
	}
	if st := e.svc.Status(); !st.Degraded {
		t.Errorf("expected degraded after vendor 500: %+v", st)
	}
}

func TestPublicIPBaselineAndChange(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	var clockMu sync.Mutex
	nowFn := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }

	e := newTestEnv(t, nil, func(o *Options) { o.Now = nowFn })
	ctx := context.Background()
	sub, cancel := e.center.Subscribe()
	defer cancel()

	// First read: baseline, no alert, no SSE.
	_ = e.svc.acquire(ctx)
	if err := e.svc.checkPublicIPLocked(ctx, "poll"); err != nil {
		t.Fatal(err)
	}
	e.svc.release()
	ip, since, ok := e.svc.PublicIP(ctx)
	if !ok || ip != "203.0.113.10" || since != clock.Unix() {
		t.Fatalf("PublicIP = %q, %d, %v", ip, since, ok)
	}
	if len(e.notifications()) != 0 {
		t.Errorf("baseline must not notify: %+v", e.notifications())
	}
	select {
	case ev := <-sub:
		t.Errorf("baseline must not broadcast: %+v", ev)
	default:
	}
	// Persisted in settings.
	if v, ok, _ := e.st.GetSetting(ctx, SettingPublicIP); !ok || v != "203.0.113.10" {
		t.Errorf("setting %s = %q, %v", SettingPublicIP, v, ok)
	}

	// Same IP later: nothing.
	clock = clock.Add(time.Minute)
	_ = e.svc.acquire(ctx)
	_ = e.svc.checkPublicIPLocked(ctx, "poll")
	e.svc.release()
	if len(e.notifications()) != 0 {
		t.Errorf("unchanged IP must not notify")
	}

	// Changed IP: notification + public_ip SSE + since updated.
	clock = clock.Add(time.Minute)
	changedAt := clock.Unix()
	e.igd.SetExternalIP("198.51.100.7")
	_ = e.svc.acquire(ctx)
	_ = e.svc.checkPublicIPLocked(ctx, "poll")
	e.svc.release()
	items := e.notifications()
	if len(items) != 1 || items[0].Kind != "public_ip" || items[0].Title != "公网 IP 已变化" {
		t.Fatalf("notifications = %+v", items)
	}
	if !strings.Contains(items[0].Body, "203.0.113.10 → 198.51.100.7") {
		t.Errorf("body = %q", items[0].Body)
	}
	ip, since, _ = e.svc.PublicIP(ctx)
	if ip != "198.51.100.7" || since != changedAt {
		t.Errorf("PublicIP after change = %q, since=%d want %d", ip, since, changedAt)
	}
	// SSE: one public_ip event (and one notification event).
	var gotPublicIP bool
	for i := 0; i < 4; i++ {
		select {
		case ev := <-sub:
			if ev.Type == notify.EventPublicIP {
				gotPublicIP = true
				pl, ok := ev.Payload.(map[string]any)
				if !ok || pl["ip"] != "198.51.100.7" || pl["prev_ip"] != "203.0.113.10" || pl["changed_at"] != changedAt {
					t.Errorf("public_ip payload = %+v", ev.Payload)
				}
			}
		default:
			i = 4
		}
	}
	if !gotPublicIP {
		t.Error("missing public_ip SSE broadcast")
	}
	// Persisted new baseline.
	if v, _, _ := e.st.GetSetting(ctx, SettingPublicIP); v != "198.51.100.7" {
		t.Errorf("setting = %q", v)
	}
	if v, _, _ := e.st.GetSetting(ctx, SettingPublicIPSince); v != formatInt64(changedAt) {
		t.Errorf("since setting = %q", v)
	}
}

func TestPublicIPPersistedBaselineAcrossRestart(t *testing.T) {
	ctx := context.Background()
	// First instance records baseline.
	e1 := newTestEnv(t, nil, nil)
	e1.igd.SetExternalIP("203.0.113.10")
	_ = e1.svc.acquire(ctx)
	_ = e1.svc.checkPublicIPLocked(ctx, "poll")
	e1.svc.release()

	// New instance on the same DB (restart): same IP -> no alert.
	center2 := notify.NewCenter(e1.st)
	svc2 := New(Options{Store: e1.st, Center: center2, IGD: e1.igd, Logger: quietLog(), LocalIPs: []string{"192.168.1.59"}})
	if ip, _, ok := svc2.PublicIP(ctx); ok {
		t.Errorf("before Start memory should be empty, got %q", ip)
	}
	if err := svc2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := svc2.WaitInitial(wctx); err != nil {
		t.Fatalf("initial pass: %v", err)
	}
	svc2.Stop()
	ip, since, ok := svc2.PublicIP(ctx)
	if !ok || ip != "203.0.113.10" || since == 0 {
		t.Errorf("after restart PublicIP = %q, %d, %v", ip, since, ok)
	}
	items, _, _ := e1.st.ListNotifications(ctx, 100)
	for _, n := range items {
		if n.Kind == "public_ip" {
			t.Errorf("restart with unchanged IP must not alert: %+v", n)
		}
	}
}

func TestPublicIPErrorKeepsBaseline(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	_ = e.svc.acquire(ctx)
	_ = e.svc.checkPublicIPLocked(ctx, "poll")
	e.svc.release()
	e.igd.SetExternalIPError(errors.New("soap down"))
	_ = e.svc.acquire(ctx)
	if err := e.svc.checkPublicIPLocked(ctx, "poll"); err == nil {
		t.Fatal("expected error")
	}
	e.svc.release()
	ip, _, ok := e.svc.PublicIP(ctx)
	if !ok || ip != "203.0.113.10" {
		t.Errorf("baseline lost after error: %q", ip)
	}
	st := e.svc.Status()
	if st.PublicIPOK || st.PublicIPError == "" {
		t.Errorf("status = %+v", st)
	}
	// Invalid IP string is rejected (no bogus alert).
	e.igd.SetExternalIPError(nil)
	e.igd.SetExternalIP("0.0.0.0")
	_ = e.svc.acquire(ctx)
	if err := e.svc.checkPublicIPLocked(ctx, "poll"); err == nil {
		t.Error("0.0.0.0 should be rejected")
	}
	e.svc.release()
}

func TestSyncRebuildsAndReturnsLatest(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45120, InternalPort: 45120, InternalIP: "192.168.1.59", Name: "sync"}); err != nil {
		t.Fatal(err)
	}
	e.igd.RemoveDirect("TCP", 45120)
	resp, err := e.svc.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range resp.Mappings {
		if m.ExternalPort == 45120 && m.Owned && m.Present {
			found = true
		}
	}
	if !found {
		t.Errorf("sync should rebuild and list the mapping: %+v", resp.Mappings)
	}
	if !resp.Router.Available || resp.Router.Used != 5 {
		t.Errorf("router status = %+v", resp.Router)
	}
}

func TestStartInitialReconcileAndStop(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) {
		o.ReconcileInterval = 80 * time.Millisecond
		o.PublicIPInterval = 80 * time.Millisecond
	})
	ctx := context.Background()
	// Ledger row exists from a previous run, router lost it (modem reboot).
	if _, err := e.st.UpsertOwnedMapping(ctx, store.OwnedMapping{
		Protocol: "TCP", ExternalPort: 45130, InternalPort: 45130, InternalIP: "192.168.1.59",
		Description: "lantern: before-reboot", LeaseDuration: 120, Enabled: true, LastAppliedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := e.svc.WaitInitial(wctx); err != nil {
		t.Fatalf("initial: %v", err)
	}
	got, err := e.igd.GetSpecific(ctx, "TCP", 45130)
	if err != nil || got.Description != "lantern: before-reboot" {
		t.Fatalf("startup rebuild missing: %+v err=%v", got, err)
	}
	// Public IP baseline was fetched on startup.
	if ip, _, ok := e.svc.PublicIP(ctx); !ok || ip != "203.0.113.10" {
		t.Errorf("public ip = %q, %v", ip, ok)
	}
	// Reconcile loop picks up a loss within a few periods.
	e.igd.RemoveDirect("TCP", 45130)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := e.igd.GetSpecific(ctx, "TCP", 45130); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := e.igd.GetSpecific(ctx, "TCP", 45130); err != nil {
		t.Errorf("periodic reconcile did not rebuild: %v", err)
	}
	e.svc.Stop()
}

func TestBackoffAndRecovery(t *testing.T) {
	base := 60 * time.Second
	var clockMu sync.Mutex
	clock := time.Unix(1_800_000_000, 0)
	e := newTestEnv(t, nil, nil)
	e.svc.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	_ = clock

	cases := []struct {
		fails int
		want  time.Duration
	}{
		{0, base},
		{1, base * 2},
		{2, base * 4},
		{3, MaxBackoff}, // 60s*8 = 8m, capped at 5m
		{4, MaxBackoff},
		{10, MaxBackoff},
	}
	for _, c := range cases {
		got := e.svc.nextDue(c.fails, base).Sub(time.Unix(1_800_000_000, 0))
		if got != c.want {
			t.Errorf("nextDue(%d) = %s, want %s", c.fails, got, c.want)
		}
	}
}

func TestBackoffLoopRecoversWhenRouterReturns(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) {
		o.ReconcileInterval = 60 * time.Millisecond
		o.PublicIPInterval = 60 * time.Millisecond
	})
	ctx := context.Background()
	if _, err := e.st.UpsertOwnedMapping(ctx, store.OwnedMapping{
		Protocol: "TCP", ExternalPort: 45140, InternalPort: 45140, InternalIP: "192.168.1.59",
		Description: "lantern: resilient", LeaseDuration: 0, Enabled: true, LastAppliedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	e.igd.SetAvailable(false)
	if err := e.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := e.svc.WaitInitial(wctx); err != nil {
		t.Fatalf("initial: %v", err)
	}
	if st := e.svc.Status(); st.Available {
		t.Errorf("should be unavailable while router down: %+v", st)
	}
	// Router comes back; the loop must recover (first retry is 2*60ms).
	e.igd.SetAvailable(true)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := e.igd.GetSpecific(ctx, "TCP", 45140); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := e.igd.GetSpecific(ctx, "TCP", 45140); err != nil {
		t.Errorf("did not recover after router returned: %v", err)
	}
	if st := e.svc.Status(); !st.Available {
		t.Errorf("status should be available after recovery: %+v", st)
	}
	e.svc.Stop()
	if st := e.svc.Status(); !st.Available || st.OwnedCount != 1 {
		t.Errorf("status after stop = %+v", st)
	}
}

func TestCapabilityReporting(t *testing.T) {
	cap := &fakeCapSetter{}
	e := newTestEnv(t, nil, nil)
	e.svc.SetCapabilitiesReporter(cap)
	cap.mu.Lock()
	initial := append([]monitor.Capability(nil), cap.calls...)
	cap.mu.Unlock()
	if len(initial) != 1 || initial[0].Available {
		t.Fatalf("initial capability = %+v", initial)
	}
	ctx := context.Background()
	if _, err := e.svc.List(ctx); err != nil {
		t.Fatal(err)
	}
	cap.mu.Lock()
	last := cap.calls[len(cap.calls)-1]
	cap.mu.Unlock()
	if !last.Available {
		t.Errorf("capability after list = %+v", last)
	}
	e.igd.SetAvailable(false)
	_, _ = e.svc.List(ctx)
	cap.mu.Lock()
	last = cap.calls[len(cap.calls)-1]
	cap.mu.Unlock()
	if last.Available || last.Reason == "" {
		t.Errorf("capability after outage = %+v", last)
	}
}

type fakeCapSetter struct {
	mu    sync.Mutex
	calls []monitor.Capability
}

func (c *fakeCapSetter) SetCapabilities(cap monitor.Capability) {
	c.mu.Lock()
	c.calls = append(c.calls, cap)
	c.mu.Unlock()
}

func TestRenew(t *testing.T) {
	e := newTestEnv(t, nil, nil)
	ctx := context.Background()
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45150, InternalPort: 45150, InternalIP: "192.168.1.59", LeaseDuration: 120})
	if err != nil {
		t.Fatal(err)
	}
	adds := len(e.igd.Adds())
	got, err := e.svc.Renew(ctx, pm.ID)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if len(e.igd.Adds()) != adds+1 || got.ID != pm.ID || !got.Owned {
		t.Errorf("renew result = %+v", got)
	}
	if _, err := e.svc.Renew(ctx, 9999); !errors.Is(err, ErrMappingNotFound) {
		t.Errorf("renew missing: %v", err)
	}
}

func TestDeletableFlagReflectsLocalIP(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) { o.LocalIPs = []string{"192.168.1.59", "100.64.0.101"} })
	ctx := context.Background()
	resp, err := e.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{54726: false, 41641: false, 14940: false, 30399: true}
	for _, m := range resp.Mappings {
		w, ok := want[m.ExternalPort]
		if !ok {
			t.Errorf("unexpected mapping %d", m.ExternalPort)
			continue
		}
		if m.Deletable != w {
			t.Errorf("%s %d -> %s: deletable = %v, want %v", m.Protocol, m.ExternalPort, m.InternalIP, m.Deletable, w)
		}
	}
	// A tailscale IP in the local set also counts as deletable.
	e2 := newTestEnv(t, nil, func(o *Options) { o.LocalIPs = nil; o.LocalIP = "192.168.1.59" })
	_ = e2
	// Created owned mapping: deletable follows internal_ip.
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45060, InternalPort: 80, InternalIP: "192.168.1.59"})
	if err != nil {
		t.Fatal(err)
	}
	if !pm.Deletable {
		t.Errorf("owned local mapping deletable = false: %+v", pm)
	}
	pm2, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45061, InternalPort: 80, InternalIP: "192.168.1.128"})
	if err != nil {
		t.Fatal(err)
	}
	if pm2.Deletable {
		t.Errorf("owned non-local mapping deletable = true: %+v", pm2)
	}
	// ConflictError.Existing carries deletable.
	_, err = e.svc.Create(ctx, CreateRequest{Protocol: "UDP", ExternalPort: 54726, InternalPort: 9000, InternalIP: "192.168.1.59"})
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("want ConflictError, got %v", err)
	}
	if ce.Existing.Deletable {
		t.Errorf("conflict existing (non-local .100) deletable = true: %+v", ce.Existing)
	}
	_, err = e.svc.Create(ctx, CreateRequest{Protocol: "UDP", ExternalPort: 30399, InternalPort: 9000, InternalIP: "192.168.1.59"})
	if !errors.As(err, &ce) {
		t.Fatalf("want ConflictError for 30399, got %v", err)
	}
	if !ce.Existing.Deletable {
		t.Errorf("conflict existing (local .59) deletable = false: %+v", ce.Existing)
	}
	// Sync response also carries deletable.
	sync, err := e.svc.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range sync.Mappings {
		if m.ExternalPort == 30399 && !m.Deletable {
			t.Error("sync: 30399 should be deletable")
		}
		if m.ExternalPort == 54726 && m.Deletable {
			t.Error("sync: 54726 should not be deletable")
		}
	}
}

func TestLocalIPHelpers(t *testing.T) {
	set := resolveLocalIPs(nil, "192.168.1.59")
	if !set["192.168.1.59"] {
		t.Errorf("LocalIP override missing: %v", set)
	}
	if set["127.0.0.1"] {
		t.Error("loopback must not be local")
	}
	if got := resolveLocalIPs([]string{"10.0.0.5", "bad", " 192.168.1.59 "}, "192.168.1.128"); len(got) != 2 || !got["10.0.0.5"] || !got["192.168.1.59"] {
		t.Errorf("override set = %v", got)
	}
	if got := normalizeIPv4("192.168.1.59"); got != "192.168.1.59" {
		t.Errorf("normalize = %q", got)
	}
	if got := normalizeIPv4("::1"); got != "" {
		t.Errorf("ipv6 normalize = %q", got)
	}
	if local := LocalIPv4s(); len(local) == 0 {
		t.Error("LocalIPv4s returned nothing on this host")
	}
	for _, ip := range LocalIPv4s() {
		if ip == "127.0.0.1" || strings.HasPrefix(ip, "169.254.") {
			t.Errorf("LocalIPv4s included %s", ip)
		}
	}
}

func TestDeleteRejectedWhenEntryRemainsAfter714(t *testing.T) {
	fake := NewFakeIGD()
	fake.Seed(baselineMappings())
	fake.SimulateHuaweiDeleteRule("192.168.1.59") // only .59 entries are deletable
	e := newTestEnv(t, fake, nil)
	ctx := context.Background()
	sub, cancel := e.center.Subscribe()
	defer cancel()

	list, _ := e.svc.List(ctx)
	var nonLocalID int64
	for _, m := range list.Mappings {
		if m.ExternalPort == 54726 {
			nonLocalID = m.ID
			if m.Deletable {
				t.Fatal("54726 (192.168.1.100) must not be deletable")
			}
		}
	}
	// Force delete of the ZeroTier-like entry: DeletePortMapping returns 714
	// and the entry stays in the enumeration -> DeleteRejectedError.
	err := e.svc.Delete(ctx, DeleteRequest{ID: nonLocalID, Force: true})
	var dre *DeleteRejectedError
	if !errors.As(err, &dre) {
		t.Fatalf("want DeleteRejectedError, got %v", err)
	}
	if dre.UPnPCode != CodeNoSuchEntry {
		t.Errorf("UPnPCode = %d, want 714", dre.UPnPCode)
	}
	if dre.Existing.ExternalPort != 54726 || dre.Existing.InternalIP != "192.168.1.100" || dre.Existing.Owned || dre.Existing.Deletable {
		t.Errorf("rejected existing = %+v", dre.Existing)
	}
	msg := dre.Error()
	for _, want := range []string{"714", "192.168.1.100", "不是本机", "原设备", "光猫管理页面"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error message missing %q: %s", want, msg)
		}
	}
	// Router untouched, no "deleted" notification/broadcast, 4 entries remain.
	if got := len(fake.Entries()); got != 4 {
		t.Errorf("entries = %d, want 4", got)
	}
	if items := e.notifications(); len(items) != 0 {
		t.Errorf("rejected delete must not notify: %+v", items)
	}
	select {
	case ev := <-sub:
		t.Errorf("rejected delete must not broadcast: %+v", ev)
	default:
	}
	// Owned mapping targeting a non-local IP is also rejected.
	if _, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45070, InternalPort: 80, InternalIP: "192.168.1.128"}); err != nil {
		t.Fatalf("create non-local owned: %v", err)
	}
	// (Create succeeded because Add is allowed by FakeIGD; the modem would
	// reject it with 402 in practice — that path is a separate error.)
	rows, _ := e.st.ListOwnedMappings(ctx)
	for _, r := range rows {
		if r.ExternalPort == 45070 {
			err := e.svc.Delete(ctx, DeleteRequest{ID: r.ID})
			if !errors.As(err, &dre) {
				t.Errorf("owned non-local delete: want DeleteRejectedError, got %v", err)
			}
			if rows2, _ := e.st.ListOwnedMappings(ctx); len(rows2) != len(rows) {
				t.Errorf("ledger row must remain after rejected delete: %+v", rows2)
			}
		}
	}
	// Owned mapping targeting a local IP deletes normally (204-equivalent).
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45071, InternalPort: 80, InternalIP: "192.168.1.59"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(ctx, DeleteRequest{ID: pm.ID}); err != nil {
		t.Fatalf("delete local owned: %v", err)
	}
	if _, err := fake.GetSpecific(ctx, "TCP", 45071); err == nil {
		t.Error("local owned entry should be gone")
	}
}

func TestDeleteOkWhen714AndEntryGone(t *testing.T) {
	// Some firmwares return 714 on DeletePortMapping yet actually removed the
	// entry (or the entry vanished concurrently): re-enumeration confirms it
	// is gone -> treated as success (ledger cleaned, notification, 204).
	fake := NewFakeIGD()
	fake.Seed(baselineMappings())
	e := newTestEnv(t, fake, nil)
	ctx := context.Background()
	pm, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45080, InternalPort: 80, InternalIP: "192.168.1.59", Name: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	// The router removes the entry yet DeletePortMapping reports 714 (as if
	// it considered the entry absent).
	fake.SetDeleteKeep(func(m RouterMapping) (error, bool) {
		return &UPnPError{Op: "DeletePortMapping", Code: CodeNoSuchEntry, Desc: "NoSuchEntryInArray"}, false
	})
	if err := e.svc.Delete(ctx, DeleteRequest{ID: pm.ID}); err != nil {
		t.Fatalf("delete with 714 + entry absent should succeed, got %v", err)
	}
	if rows, _ := e.st.ListOwnedMappings(ctx); len(rows) != 0 {
		t.Errorf("ledger not cleaned: %+v", rows)
	}
	found := false
	for _, n := range e.notifications() {
		if n.Kind == "upnp" && strings.Contains(n.Title, "端口映射已删除") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected deleted notification, got %+v", e.notifications())
	}
}

func TestDeleteRejectedWhenRouterReportsSuccessButKeepsEntry(t *testing.T) {
	// A router that acknowledges DeletePortMapping (nil error) without
	// removing the entry must not be reported as success either.
	fake := NewFakeIGD()
	fake.Seed([]RouterMapping{
		{Protocol: "UDP", ExternalPort: 54726, InternalPort: 54726, InternalIP: "192.168.1.100", Description: "ZeroTier/x@54726", Enabled: true},
	})
	fake.SetDeleteKeep(func(m RouterMapping) (error, bool) { return nil, true })
	e := newTestEnv(t, fake, nil)
	ctx := context.Background()
	err := e.svc.Delete(ctx, DeleteRequest{Protocol: "UDP", ExternalPort: 54726, Force: true})
	var dre *DeleteRejectedError
	if !errors.As(err, &dre) {
		t.Fatalf("want DeleteRejectedError, got %v", err)
	}
	if dre.UPnPCode != 0 {
		t.Errorf("UPnPCode = %d, want 0", dre.UPnPCode)
	}
	if !strings.Contains(dre.Error(), "仍在枚举中") {
		t.Errorf("message = %q", dre.Error())
	}
	if got := len(fake.Entries()); got != 1 {
		t.Errorf("entries = %d, want 1", got)
	}
}

func TestDeleteRejectedOnOtherRouterErrorWithEntryStillPresent(t *testing.T) {
	fake := NewFakeIGD()
	fake.Seed(baselineMappings())
	fake.SetDeleteKeep(func(m RouterMapping) (error, bool) {
		return &UPnPError{Op: "DeletePortMapping", Code: CodeInvalidArgs, Desc: "Invalid Args"}, true
	})
	e := newTestEnv(t, fake, nil)
	ctx := context.Background()
	err := e.svc.Delete(ctx, DeleteRequest{Protocol: "UDP", ExternalPort: 30399, Force: true})
	var dre *DeleteRejectedError
	if !errors.As(err, &dre) {
		t.Fatalf("want DeleteRejectedError, got %v", err)
	}
	if dre.UPnPCode != CodeInvalidArgs || !strings.Contains(dre.Error(), "402") {
		t.Errorf("rejected = %+v msg=%s", dre, dre.Error())
	}
	if got := len(fake.Entries()); got != 4 {
		t.Errorf("entries = %d, want 4", got)
	}
}

func TestRouterStatusLocalIPTargetFields(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) {
		o.LocalIP = "192.168.1.59"
		o.LocalIPs = []string{"192.168.1.59", "100.64.0.101"}
		o.OnlyLocalTargets = true
	})
	rs := e.svc.RouterStatus()
	if rs.LocalIP != "192.168.1.59" {
		t.Errorf("local_ip = %q, want 192.168.1.59", rs.LocalIP)
	}
	if len(rs.LocalIPs) != 2 || rs.LocalIPs[0] != "100.64.0.101" || rs.LocalIPs[1] != "192.168.1.59" {
		t.Errorf("local_ips = %v", rs.LocalIPs)
	}
	if !rs.OnlyLocalTargets {
		t.Error("only_local_targets = false, want true")
	}
	if st := e.svc.Status(); st.LocalIP != "192.168.1.59" {
		t.Errorf("status.local_ip = %q", st.LocalIP)
	}
	// local_ip is reported even when the router is unreachable (degradedList).
	e.igd.SetAvailable(false)
	list, err := e.svc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if list.Router.LocalIP != "192.168.1.59" || !list.Router.OnlyLocalTargets || len(list.Router.LocalIPs) != 2 {
		t.Errorf("degraded router = %+v", list.Router)
	}
	// Prefer LocalIP over LocalIPs order; without LocalIP fall back to override.
	if got := pickLocalIP("", map[string]bool{"10.0.0.5": true}, []string{"10.0.0.5"}); got != "10.0.0.5" {
		t.Errorf("pickLocalIP fallback = %q", got)
	}
	if got := pickLocalIP("bad", map[string]bool{"10.0.0.5": true}, []string{"10.0.0.5"}); got != "10.0.0.5" {
		t.Errorf("pickLocalIP invalid = %q", got)
	}
}

func TestCreatePrecheckRefusesNonLocalTarget(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) {
		o.LocalIP = "192.168.1.59"
		o.LocalIPs = []string{"192.168.1.59"}
		o.OnlyLocalTargets = true
	})
	ctx := context.Background()
	_, err := e.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45900, InternalPort: 45900, InternalIP: "192.168.1.115", Name: "remote"})
	var tna *TargetNotAllowedError
	if !errors.As(err, &tna) {
		t.Fatalf("want TargetNotAllowedError, got %v", err)
	}
	if tna.UPnPCode != 0 {
		t.Errorf("pre-check UPnPCode = %d, want 0", tna.UPnPCode)
	}
	if len(tna.AllowedIPs) != 1 || tna.AllowedIPs[0] != "192.168.1.59" {
		t.Errorf("allowed = %v", tna.AllowedIPs)
	}
	msg := tna.Error()
	for _, want := range []string{"192.168.1.59", "402", "Tailscale"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error missing %q: %s", want, msg)
		}
	}
	// FakeIGD must not have been called for AddPortMapping; no ledger row.
	if adds := e.igd.Adds(); len(adds) != 0 {
		t.Errorf("AddPortMapping called: %+v", adds)
	}
	if rows, _ := e.st.ListOwnedMappings(ctx); len(rows) != 0 {
		t.Errorf("ledger rows = %+v", rows)
	}
	if items := e.notifications(); len(items) != 0 {
		t.Errorf("notifications = %+v", items)
	}
	// Switching the flag off allows the same request through (non-local .115).
	e2 := newTestEnv(t, nil, func(o *Options) {
		o.LocalIP = "192.168.1.59"
		o.LocalIPs = []string{"192.168.1.59"}
		o.OnlyLocalTargets = false
	})
	if _, err := e2.svc.Create(ctx, CreateRequest{Protocol: "TCP", ExternalPort: 45901, InternalPort: 45901, InternalIP: "192.168.1.115"}); err != nil {
		t.Fatalf("only_local_targets=false should allow: %v", err)
	}
}

func TestCreateRouter402MapsToTargetNotAllowed(t *testing.T) {
	e := newTestEnv(t, nil, func(o *Options) {
		o.LocalIP = "192.168.1.59"
		o.LocalIPs = []string{"192.168.1.59"}
		o.OnlyLocalTargets = false // router-side 402 must still be classified
	})
	e.igd.FailNext("Add", &UPnPError{Op: "AddPortMapping", Code: CodeInvalidArgs, Desc: "Invalid Args"})
	_, err := e.svc.Create(context.Background(), CreateRequest{Protocol: "TCP", ExternalPort: 45902, InternalPort: 45902, InternalIP: "192.168.1.115", Name: "remote"})
	var tna *TargetNotAllowedError
	if !errors.As(err, &tna) {
		t.Fatalf("want TargetNotAllowedError, got %v", err)
	}
	if tna.UPnPCode != CodeInvalidArgs || tna.Detail != "Invalid Args" {
		t.Errorf("tna = %+v", tna)
	}
	if len(tna.AllowedIPs) != 1 || tna.AllowedIPs[0] != "192.168.1.59" {
		t.Errorf("allowed = %v", tna.AllowedIPs)
	}
	// A 402 for a local target is not target_not_allowed: keep RouterError 502.
	e.igd.FailNext("Add", &UPnPError{Op: "AddPortMapping", Code: CodeInvalidArgs, Desc: "Invalid Args"})
	_, err = e.svc.Create(context.Background(), CreateRequest{Protocol: "TCP", ExternalPort: 45903, InternalPort: 45903, InternalIP: "192.168.1.59"})
	var re *RouterError
	if !errors.As(err, &re) || errors.As(err, &tna) {
		t.Errorf("local target 402 want RouterError, got %v", err)
	}
}
