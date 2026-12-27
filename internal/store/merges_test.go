package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func seedMergeDevices(t *testing.T, st *Store) (realIPad, randIPad scanner.Device, tn scanner.Device) {
	t.Helper()
	ctx := context.Background()
	var err error
	realIPad, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:03:93:00:00:01", IP: "192.168.1.108", Hostname: "myipad",
		Name: "ipad pro", Vendor: "Apple", Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 100, LastSeen: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	randIPad, err = st.UpsertDevice(ctx, scanner.Device{
		MAC: "02:aa:bb:cc:dd:41", IP: "192.168.1.106", Hostname: "myipad",
		Vendor: scanner.RandomMACVendor, Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, FirstSeen: 150, LastSeen: 160,
	})
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err = st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nIPad", IP: "100.64.1.2",
		Hostname: "ipad-pro", OS: "iOS", Type: scanner.TypePhone, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return realIPad, randIPad, tn
}

func TestReplaceDeviceMergesAndViews(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	realIPad, randIPad, _ := seedMergeDevices(t, st)

	changes, err := st.ReplaceDeviceMerges(ctx, []DeviceMerge{{
		PrimaryDeviceID: realIPad.ID, MergedDeviceID: randIPad.ID,
		Source: scanner.MergeSourceAutoModelHostname, Confidence: scanner.MergeConfidenceStrong,
		Reason: "相同型号 J617AP 与主机名 myipad",
	}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Added) != 1 || changes.Added[0].ID == 0 || changes.Added[0].CreatedAt != 1000 {
		t.Fatalf("added = %+v", changes.Added)
	}
	// Idempotent replace: unchanged row keeps id/created_at, no changes.
	changes, err = st.ReplaceDeviceMerges(ctx, []DeviceMerge{{
		PrimaryDeviceID: realIPad.ID, MergedDeviceID: randIPad.ID,
		Source: scanner.MergeSourceAutoModelHostname, Confidence: scanner.MergeConfidenceStrong,
		Reason: "相同型号 J617AP 与主机名 myipad",
	}}, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if !changes.Empty() {
		t.Errorf("idempotent replace reported changes: %+v", changes)
	}
	rows, _ := st.ListDeviceMerges(ctx)
	if len(rows) != 1 || rows[0].CreatedAt != 1000 || rows[0].UpdatedAt != 1000 {
		t.Fatalf("rows after idempotent = %+v", rows)
	}
	// Reason change keeps id/created_at and moves updated_at.
	changes, err = st.ReplaceDeviceMerges(ctx, []DeviceMerge{{
		PrimaryDeviceID: realIPad.ID, MergedDeviceID: randIPad.ID,
		Source: scanner.MergeSourceAutoModelHostname, Confidence: scanner.MergeConfidenceStrong,
		Reason: "new reason",
	}}, 3000)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Updated) != 1 || changes.Updated[0].ID != rows[0].ID || changes.Updated[0].UpdatedAt != 3000 {
		t.Fatalf("updated = %+v", changes.Updated)
	}

	// Device views: primary carries merged_devices summary, secondary has
	// merged_into, group_online is true on both when any member is online.
	if err := st.UpdateDeviceIdentity(ctx, randIPad.ID, DeviceIdentity{IP: "192.168.1.106", SeenAt: 2000}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SetOnline(ctx, randIPad.ID, true, 2000); err != nil {
		t.Fatal(err)
	}
	primary, err := st.GetDevice(ctx, realIPad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if primary.MergedInto != 0 || len(primary.MergedDevices) != 1 {
		t.Fatalf("primary view = %+v", primary)
	}
	sum := primary.MergedDevices[0]
	if sum.ID != randIPad.ID || sum.MAC != "02:aa:bb:cc:dd:41" || sum.Hostname != "myipad" ||
		sum.MergeSource != scanner.MergeSourceAutoModelHostname || sum.MergeConfidence != scanner.MergeConfidenceStrong ||
		sum.MergeReason != "new reason" || !sum.Online || sum.HasTailnetLink {
		t.Errorf("merged summary = %+v", sum)
	}
	if !primary.GroupOnline {
		t.Error("primary group_online = false, want true (member online)")
	}
	secondary, _ := st.GetDevice(ctx, randIPad.ID)
	if secondary.MergedInto != realIPad.ID || len(secondary.MergedDevices) != 0 || !secondary.GroupOnline {
		t.Errorf("secondary view = %+v", secondary)
	}
	list, _ := st.ListDevices(ctx)
	byID := map[int64]scanner.Device{}
	for _, d := range list {
		byID[d.ID] = d
	}
	if len(byID[realIPad.ID].MergedDevices) != 1 || byID[randIPad.ID].MergedInto != realIPad.ID {
		t.Errorf("list views = %+v", list)
	}

	// Manual block removes the active merge; a later replace that still
	// desires the blocked pair must skip it.
	if _, _, err := st.SetManualMergeBlock(ctx, randIPad.ID, realIPad.ID, "", 4000); err != nil {
		t.Fatal(err)
	}
	changes, err = st.ReplaceDeviceMerges(ctx, []DeviceMerge{{
		PrimaryDeviceID: realIPad.ID, MergedDeviceID: randIPad.ID,
		Source: scanner.MergeSourceAutoModelHostname, Confidence: scanner.MergeConfidenceStrong,
	}}, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if !changes.Empty() {
		t.Errorf("blocked pair replace reported changes: %+v", changes)
	}
	rows, _ = st.ListDeviceMerges(ctx)
	if len(rows) != 1 || !rows[0].ManualBlocked {
		t.Errorf("rows after blocked replace = %+v", rows)
	}
}

func TestSetManualMergeReplacementRules(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	realIPad, randIPad, tn := seedMergeDevices(t, st)
	// A third LAN device (random) that was a secondary of randIPad, and a real
	// MacBook with its own secondary.
	ctxB := context.Background()
	third, _ := st.UpsertDevice(ctxB, scanner.Device{MAC: "02:aa:bb:cc:dd:52", IP: "192.168.1.110", Hostname: "other", Vendor: scanner.RandomMACVendor})
	macReal, _ := st.UpsertDevice(ctxB, scanner.Device{MAC: "00:03:93:00:00:04", IP: "192.168.1.49", Hostname: "mac", Vendor: "Apple", Model: "Mac14,2"})
	macRand, _ := st.UpsertDevice(ctxB, scanner.Device{MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.114", Hostname: "mac", Vendor: scanner.RandomMACVendor, Model: "0,1,2"})

	// randIPad is a primary of third; macReal is a primary of macRand.
	if _, err := st.ReplaceDeviceMerges(ctx, []DeviceMerge{
		{PrimaryDeviceID: randIPad.ID, MergedDeviceID: third.ID, Source: scanner.MergeSourceAutoHostname, Confidence: scanner.MergeConfidenceWeak},
		{PrimaryDeviceID: macReal.ID, MergedDeviceID: macRand.ID, Source: scanner.MergeSourceAutoHostnameServices, Confidence: scanner.MergeConfidenceStrong},
	}, 100); err != nil {
		t.Fatal(err)
	}
	// Manual link: primary=realIPad, merged=randIPad. randIPad's former child
	// third moves under realIPad; macReal's group is untouched.
	m, changes, err := st.SetManualMerge(ctx, realIPad.ID, randIPad.ID, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != scanner.MergeSourceManual || m.Confidence != scanner.MergeConfidenceStrong || m.ManualBlocked {
		t.Fatalf("manual merge = %+v", m)
	}
	if len(changes.Added) != 1 || len(changes.Updated) != 1 {
		t.Errorf("changes = added %+v updated %+v", changes.Added, changes.Updated)
	}
	active, _ := st.ListActiveDeviceMerges(ctx)
	got := map[[2]int64]DeviceMerge{}
	for _, r := range active {
		got[[2]int64{r.PrimaryDeviceID, r.MergedDeviceID}] = r
	}
	if len(active) != 3 {
		t.Fatalf("active = %+v", active)
	}
	if r, ok := got[[2]int64{realIPad.ID, randIPad.ID}]; !ok || r.Source != scanner.MergeSourceManual {
		t.Errorf("manual row missing: %+v", got)
	}
	if _, ok := got[[2]int64{realIPad.ID, third.ID}]; !ok {
		t.Errorf("former child not reattached under new primary: %+v", got)
	}
	if _, ok := got[[2]int64{macReal.ID, macRand.ID}]; !ok {
		t.Errorf("unrelated group touched: %+v", got)
	}
	// Repeat same manual link is idempotent (keeps id/created_at).
	again, changes, err := st.SetManualMerge(ctx, realIPad.ID, randIPad.ID, "", 300)
	if err != nil || again.ID != m.ID || again.CreatedAt != 200 || len(changes.Added)+len(changes.Updated)+len(changes.Removed) != 0 {
		t.Errorf("repeat manual merge = %+v changes=%+v err=%v", again, changes, err)
	}

	// Now manual link where the new primary was itself a secondary: macRand
	// becomes primary of randIPad. macRand leaves macReal's group; randIPad
	// leaves realIPad's group (third already moved under realIPad above and
	// stays there); the pair (macRand, randIPad) becomes manual.
	m2, changes, err := st.SetManualMerge(ctx, macRand.ID, randIPad.ID, "用户手动合并", 400)
	if err != nil {
		t.Fatal(err)
	}
	if m2.PrimaryDeviceID != macRand.ID || m2.MergedDeviceID != randIPad.ID {
		t.Fatalf("second manual merge = %+v", m2)
	}
	if len(changes.Removed) != 2 || len(changes.Added) != 1 || len(changes.Updated) != 0 {
		t.Errorf("changes = %+v", changes)
	}
	active, _ = st.ListActiveDeviceMerges(ctx)
	got = map[[2]int64]DeviceMerge{}
	for _, r := range active {
		got[[2]int64{r.PrimaryDeviceID, r.MergedDeviceID}] = r
	}
	if len(active) != 2 {
		t.Fatalf("active after remount = %+v", active)
	}
	if _, ok := got[[2]int64{macRand.ID, randIPad.ID}]; !ok {
		t.Errorf("new manual row missing: %+v", got)
	}
	if _, ok := got[[2]int64{realIPad.ID, third.ID}]; !ok {
		t.Errorf("former child of randIPad should stay under realIPad: %+v", got)
	}
	if _, ok := got[[2]int64{macReal.ID, macRand.ID}]; ok {
		t.Errorf("old parent row still present: %+v", got)
	}
	// Manual link where the new merged device is itself a primary with a
	// child: the child follows it under the new primary.
	alpha, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "00:03:93:00:00:01", IP: "192.168.1.108", Hostname: "alpha", Vendor: "Apple", Model: "J617AP"})
	beta, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "02:aa:bb:cc:dd:42", IP: "192.168.1.109", Hostname: "beta", Vendor: scanner.RandomMACVendor})
	gamma, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "02:aa:bb:cc:dd:43", IP: "192.168.1.111", Hostname: "gamma", Vendor: scanner.RandomMACVendor})
	if _, err := st.ReplaceDeviceMerges(ctx, []DeviceMerge{
		{PrimaryDeviceID: beta.ID, MergedDeviceID: gamma.ID, Source: scanner.MergeSourceAutoHostname, Confidence: scanner.MergeConfidenceWeak},
	}, 600); err != nil {
		t.Fatal(err)
	}
	// Recompute-like state: only the beta<-gamma row exists. Manual link
	// alpha <- beta reattaches gamma under alpha.
	if _, _, err := st.SetManualMerge(ctx, alpha.ID, beta.ID, "", 700); err != nil {
		t.Fatal(err)
	}
	active, _ = st.ListActiveDeviceMerges(ctx)
	got = map[[2]int64]DeviceMerge{}
	for _, r := range active {
		got[[2]int64{r.PrimaryDeviceID, r.MergedDeviceID}] = r
	}
	if _, ok := got[[2]int64{alpha.ID, beta.ID}]; !ok {
		t.Errorf("manual alpha<-beta missing: %+v", got)
	}
	if _, ok := got[[2]int64{alpha.ID, gamma.ID}]; !ok {
		t.Errorf("gamma did not follow beta under alpha: %+v", got)
	}
	if _, ok := got[[2]int64{beta.ID, gamma.ID}]; ok {
		t.Errorf("stale beta<-gamma row: %+v", got)
	}
	_ = tn
	_ = m2
}

func TestSetManualMergeBlockAndClear(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	realIPad, randIPad, _ := seedMergeDevices(t, st)
	if _, err := st.ReplaceDeviceMerges(ctx, []DeviceMerge{{
		PrimaryDeviceID: realIPad.ID, MergedDeviceID: randIPad.ID,
		Source: scanner.MergeSourceAutoModelHostname, Confidence: scanner.MergeConfidenceStrong,
	}}, 100); err != nil {
		t.Fatal(err)
	}
	// Unlink the pair: active row removed, blocked row added.
	block, changes, err := st.SetManualMergeBlock(ctx, realIPad.ID, randIPad.ID, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if !block.ManualBlocked || block.Source != scanner.MergeSourceManual || block.Reason != "用户手动拆分" {
		t.Errorf("block = %+v", block)
	}
	if len(changes.Removed) != 1 {
		t.Errorf("changes = %+v", changes)
	}
	all, _ := st.ListDeviceMerges(ctx)
	if len(all) != 1 || !all[0].ManualBlocked {
		t.Fatalf("rows = %+v", all)
	}
	// Both devices report merge_blocked, no merges.
	p, _ := st.GetDevice(ctx, realIPad.ID)
	s, _ := st.GetDevice(ctx, randIPad.ID)
	if !p.MergeBlocked || !s.MergeBlocked || len(p.MergedDevices) != 0 || s.MergedInto != 0 {
		t.Errorf("views after block: primary=%+v secondary=%+v", p, s)
	}
	// Repeat block (reverse orientation) is idempotent: same block row.
	block2, changes, err := st.SetManualMergeBlock(ctx, randIPad.ID, realIPad.ID, "用户手动拆分", 300)
	if err != nil {
		t.Fatal(err)
	}
	if block2.ID != block.ID || len(changes.Removed)+len(changes.Added)+len(changes.Updated) != 0 {
		t.Errorf("repeat block = %+v changes=%+v", block2, changes)
	}
	// Manual link overrides the block for the pair.
	m, _, err := st.SetManualMerge(ctx, realIPad.ID, randIPad.ID, "用户手动合并", 400)
	if err != nil || m.Source != scanner.MergeSourceManual {
		t.Fatalf("manual link over block = %+v err=%v", m, err)
	}
	all, _ = st.ListDeviceMerges(ctx)
	if len(all) != 1 || all[0].ManualBlocked || all[0].Source != scanner.MergeSourceManual {
		t.Errorf("rows after manual link over block = %+v", all)
	}

	// Clear pair overrides: removes the manual row (active automatic rows are
	// left to the caller's recompute).
	changes, err = st.ClearManualMergeOverridesForPair(ctx, randIPad.ID, realIPad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Removed) != 1 {
		t.Errorf("pair clear changes = %+v", changes)
	}
	// Clear single device removes manual and blocked rows involving it.
	if _, _, err := st.SetManualMergeBlock(ctx, realIPad.ID, randIPad.ID, "", 500); err != nil {
		t.Fatal(err)
	}
	if changes, err := st.ClearManualMergeOverrides(ctx, randIPad.ID, 0); err != nil || len(changes.Removed) != 0 {
		t.Errorf("single clear of blocked row = %+v err=%v", changes, err)
	}
	all, _ = st.ListDeviceMerges(ctx)
	if len(all) != 0 {
		t.Errorf("rows after single clear = %+v", all)
	}
}

func TestMergeSummaryCarriesTailnetLink(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	realIPad, randIPad, tn := seedMergeDevices(t, st)
	if _, _, err := st.SetManualLink(ctx, randIPad.ID, tn.ID, "用户手动关联", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceDeviceMerges(ctx, []DeviceMerge{{
		PrimaryDeviceID: realIPad.ID, MergedDeviceID: randIPad.ID,
		Source: scanner.MergeSourceAutoModelHostname, Confidence: scanner.MergeConfidenceStrong,
	}}, 100); err != nil {
		t.Fatal(err)
	}
	p, err := st.GetDevice(ctx, realIPad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.MergedDevices) != 1 {
		t.Fatalf("primary = %+v", p)
	}
	sum := p.MergedDevices[0]
	if !sum.HasTailnetLink || sum.LinkedTailnetDevice == nil || sum.LinkedTailnetDevice.ID != tn.ID {
		t.Errorf("summary tailnet = %+v", sum)
	}
	if sum.LinkedTailnetDevice.OS != "iOS" || sum.LinkedTailnetDevice.Network != "tailnet" {
		t.Errorf("linked tailnet summary = %+v", sum.LinkedTailnetDevice)
	}
}

func TestDeviceMergeCascadeOnDelete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	realIPad, randIPad, _ := seedMergeDevices(t, st)
	if _, _, err := st.SetManualMerge(ctx, realIPad.ID, randIPad.ID, "", 100); err != nil {
		t.Fatal(err)
	}
	// Deleting the secondary removes the merge row; the primary survives.
	if err := st.DeleteDevice(ctx, randIPad.ID); err != nil {
		t.Fatal(err)
	}
	all, _ := st.ListDeviceMerges(ctx)
	if len(all) != 0 {
		t.Errorf("merges after secondary delete = %+v", all)
	}
	p, _ := st.GetDevice(ctx, realIPad.ID)
	if len(p.MergedDevices) != 0 || p.GroupOnline {
		t.Errorf("primary view after delete = %+v", p)
	}
	// Blocked rows also cascade.
	other, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "02:aa:bb:cc:dd:52", IP: "192.168.1.110"})
	if _, _, err := st.SetManualMergeBlock(ctx, realIPad.ID, other.ID, "", 200); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteDevice(ctx, realIPad.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := st.ListDeviceMerges(ctx); len(all) != 0 {
		t.Errorf("merges after primary delete = %+v", all)
	}
	o, _ := st.GetDevice(ctx, other.ID)
	if o.MergeBlocked {
		t.Errorf("deleted device block should be gone: %+v", o)
	}
}

func TestMigration0011UpgradesV10DBWithData(t *testing.T) {
	// Build a DB at v11 with devices + links, roll back the 0011 artifacts
	// (drop device_merges + its migration row), reopen and verify the upgrade
	// keeps all data, creates an empty device_merges enforcing its constraints,
	// and is idempotent on reopen.
	path := filepath.Join(t.TempDir(), "v10.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	realIPad, randIPad, tn := seedMergeDevices(t, st)
	if _, _, err := st.SetManualLink(ctx, realIPad.ID, tn.ID, "升级前关联", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDeviceEventAt(ctx, realIPad.ID, "seen", "首次发现", "", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE device_merges`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 11`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v10 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 11 {
		t.Fatalf("schema version = %d, want 11", version)
	}
	gotReal, err := st2.GetDevice(ctx, realIPad.ID)
	if err != nil || gotReal.MAC != "00:03:93:00:00:01" || gotReal.Model != "J617AP" || len(gotReal.MergedDevices) != 0 {
		t.Errorf("real ipad lost: %+v err=%v", gotReal, err)
	}
	gotRand, err := st2.GetDevice(ctx, randIPad.ID)
	if err != nil || gotRand.Hostname != "myipad" || gotRand.MergedInto != 0 {
		t.Errorf("random ipad lost: %+v err=%v", gotRand, err)
	}
	// Existing device_links data survived the upgrade.
	link, err := st2.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || link.LanDeviceID != realIPad.ID || link.Source != scanner.LinkSourceManual {
		t.Errorf("link lost: %+v err=%v", link, err)
	}
	var events int
	_ = st2.DB().QueryRow(`SELECT COUNT(*) FROM device_events WHERE device_id = ?`, realIPad.ID).Scan(&events)
	if events != 1 {
		t.Errorf("device_events = %d, want 1", events)
	}
	// New table is usable and enforces pair uniqueness, active-merged
	// uniqueness, distinct endpoints and foreign keys.
	if _, _, err := st2.SetManualMerge(ctx, realIPad.ID, randIPad.ID, "升级后手动合并", 200); err != nil {
		t.Fatalf("manual merge after upgrade: %v", err)
	}
	if _, err := st2.DB().Exec(`INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at) VALUES (?, ?, 'auto_hostname', 'weak', '', 0, 1, 1)`, realIPad.ID, randIPad.ID); err == nil {
		t.Errorf("duplicate pair accepted")
	}
	third, _ := st2.UpsertDevice(ctx, scanner.Device{MAC: "02:aa:bb:cc:dd:52", IP: "192.168.1.110"})
	if _, err := st2.DB().Exec(`INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at) VALUES (?, ?, 'auto_hostname', 'weak', '', 0, 1, 1)`, third.ID, randIPad.ID); err == nil {
		t.Errorf("second active row for the same merged device accepted")
	}
	if _, err := st2.DB().Exec(`INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at) VALUES (?, ?, 'auto_hostname', 'weak', '', 0, 1, 1)`, third.ID, third.ID); err == nil {
		t.Errorf("self merge accepted")
	}
	if _, err := st2.DB().Exec(`INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at) VALUES (?, ?, 'auto_hostname', 'weak', '', 0, 1, 1)`, third.ID, 2147483647); err == nil {
		t.Errorf("merge with non-existent device accepted")
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen: migration 11 is idempotent and the merge persisted.
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 11`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 11 rows = %d err=%v", n, err)
	}
	m, err := st3.GetActiveMergeForDevice(ctx, randIPad.ID)
	if err != nil || m.PrimaryDeviceID != realIPad.ID || m.Source != scanner.MergeSourceManual {
		t.Errorf("persisted merge = %+v err=%v", m, err)
	}
}
