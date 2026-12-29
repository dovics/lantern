package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// DeviceLink is one row of device_links. ManualBlocked=true rows are "do not
// auto-link this exact pair" markers created by a manual unlink; active links
// have ManualBlocked=false. Source/Confidence use the scanner.LinkSource* /
// scanner.LinkConfidence* constants.
type DeviceLink struct {
	ID              int64  `json:"id"`
	LanDeviceID     int64  `json:"lan_device_id"`
	TailnetDeviceID int64  `json:"tailnet_device_id"`
	Source          string `json:"source"`
	Confidence      string `json:"confidence"`
	Reason          string `json:"reason"`
	ManualBlocked   bool   `json:"manual_blocked"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

// DeviceLinkView is the API shape of a link between two devices (without the
// device summary, which the API layer fills from the device list).
type DeviceLinkView struct {
	ID             int64  `json:"id"`
	Source         string `json:"source"`
	Confidence     string `json:"confidence"`
	Reason         string `json:"reason"`
	LinkedDeviceID int64  `json:"linked_device_id"`
}

const deviceLinkColumns = `id, lan_device_id, tailnet_device_id, source, confidence, reason, manual_blocked, created_at, updated_at`

func scanDeviceLink(r rowScanner) (DeviceLink, error) {
	var (
		l       DeviceLink
		blocked int
	)
	if err := r.Scan(&l.ID, &l.LanDeviceID, &l.TailnetDeviceID, &l.Source, &l.Confidence,
		&l.Reason, &blocked, &l.CreatedAt, &l.UpdatedAt); err != nil {
		return DeviceLink{}, err
	}
	l.ManualBlocked = blocked != 0
	return l, nil
}

// ListDeviceLinks returns every device_links row (active links and manual
// blocks), ordered by id.
func (s *Store) ListDeviceLinks(ctx context.Context) ([]DeviceLink, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceLinkColumns+` FROM device_links ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list device links: %w", err)
	}
	defer rows.Close()
	out := []DeviceLink{}
	for rows.Next() {
		l, err := scanDeviceLink(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device link: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate device links: %w", err)
	}
	return out, nil
}

// ListActiveDeviceLinks returns only active links (manual_blocked = 0).
func (s *Store) ListActiveDeviceLinks(ctx context.Context) ([]DeviceLink, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceLinkColumns+` FROM device_links WHERE manual_blocked = 0 ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list active device links: %w", err)
	}
	defer rows.Close()
	out := []DeviceLink{}
	for rows.Next() {
		l, err := scanDeviceLink(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device link: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate active device links: %w", err)
	}
	return out, nil
}

// GetActiveLinkForDevice returns the active link (if any) involving device id
// (either side). ErrNotFound when the device is not linked.
func (s *Store) GetActiveLinkForDevice(ctx context.Context, deviceID int64) (DeviceLink, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceLinkColumns+` FROM device_links
		 WHERE manual_blocked = 0 AND (lan_device_id = ? OR tailnet_device_id = ?) LIMIT 1`,
		deviceID, deviceID)
	l, err := scanDeviceLink(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceLink{}, ErrNotFound
	}
	if err != nil {
		return DeviceLink{}, fmt.Errorf("store: get active device link: %w", err)
	}
	return l, nil
}

// ReplaceDeviceLinks atomically replaces all active links (manual_blocked=0)
// with the given set. Manual-blocked rows are left untouched. Active rows whose
// (pair, source, confidence, reason) is unchanged keep their id and created_at
// (updated_at only moves when something changed); removed pairs are deleted;
// new pairs are inserted. It returns the rows that were added, changed or
// removed so the caller can broadcast SSE events.
//
// Links referencing missing devices are skipped (device rows may be deleted
// concurrently) so the partial unique indexes can never be violated.
func (s *Store) ReplaceDeviceLinks(ctx context.Context, desired []DeviceLink, now int64) (LinkChangeSet, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	var changes LinkChangeSet
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return changes, fmt.Errorf("store: replace device links: begin: %w", err)
	}
	defer tx.Rollback()

	existing, err := txQueryLinks(ctx, tx, `SELECT `+deviceLinkColumns+` FROM device_links WHERE manual_blocked = 0`)
	if err != nil {
		return changes, err
	}
	// Existing manual blocks (pair key) are preserved; an active link on a
	// blocked pair is never written.
	blockedRows, err := txQueryLinks(ctx, tx, `SELECT `+deviceLinkColumns+` FROM device_links WHERE manual_blocked = 1`)
	if err != nil {
		return changes, err
	}
	blockedPairs := map[[2]int64]bool{}
	for _, b := range blockedRows {
		blockedPairs[[2]int64{b.LanDeviceID, b.TailnetDeviceID}] = true
	}
	// Keep only desired entries whose both device rows exist and whose pair is
	// not manually blocked. Duplicate pairs keep the first entry.
	type pair = [2]int64 // {lan_device_id, tailnet_device_id}
	existingByPair := map[pair]DeviceLink{}
	for _, l := range existing {
		existingByPair[pair{l.LanDeviceID, l.TailnetDeviceID}] = l
	}
	kept := map[pair]DeviceLink{}
	ordered := make([]pair, 0, len(desired))
	for _, d := range desired {
		p := pair{d.LanDeviceID, d.TailnetDeviceID}
		if _, dup := kept[p]; dup {
			continue
		}
		if blockedPairs[p] {
			continue
		}
		ok, verr := bothDevicesExist(ctx, tx, d.LanDeviceID, d.TailnetDeviceID)
		if verr != nil {
			return changes, verr
		}
		if !ok {
			continue
		}
		d.LanDeviceID, d.TailnetDeviceID = p[0], p[1]
		kept[p] = d
		ordered = append(ordered, p)
	}
	// Delete removed active links.
	for p, old := range existingByPair {
		if _, ok := kept[p]; ok {
			continue
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_links WHERE id = ?`, old.ID); derr != nil {
			return changes, fmt.Errorf("store: delete device link: %w", derr)
		}
		old.ManualBlocked = false
		changes.Removed = append(changes.Removed, old)
	}
	// Insert or update desired links. Delete any conflicting active row first:
	// because the two partial unique indexes allow only one active link per
	// LAN device and per tailnet device, a reassignment must remove the old row
	// before inserting the new one.
	for _, p := range ordered {
		d := kept[p]
		if old, ok := existingByPair[p]; ok {
			if old.Source == d.Source && old.Confidence == d.Confidence && old.Reason == d.Reason {
				continue
			}
			if _, uerr := tx.ExecContext(ctx,
				`UPDATE device_links SET source = ?, confidence = ?, reason = ?, updated_at = ? WHERE id = ?`,
				d.Source, d.Confidence, d.Reason, now, old.ID); uerr != nil {
				return changes, fmt.Errorf("store: update device link: %w", uerr)
			}
			old.Source, old.Confidence, old.Reason, old.UpdatedAt = d.Source, d.Confidence, d.Reason, now
			changes.Updated = append(changes.Updated, old)
			continue
		}
		if _, derr := tx.ExecContext(ctx,
			`DELETE FROM device_links WHERE manual_blocked = 0 AND (lan_device_id = ? OR tailnet_device_id = ?)`,
			p[0], p[1]); derr != nil {
			return changes, fmt.Errorf("store: clear conflicting device link: %w", derr)
		}
		res, ierr := tx.ExecContext(ctx, `
			INSERT INTO device_links (lan_device_id, tailnet_device_id, source, confidence, reason, manual_blocked, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
			p[0], p[1], d.Source, d.Confidence, d.Reason, now, now)
		if ierr != nil {
			return changes, fmt.Errorf("store: insert device link: %w", ierr)
		}
		id, _ := res.LastInsertId()
		d.ID, d.CreatedAt, d.UpdatedAt, d.ManualBlocked = id, now, now, false
		changes.Added = append(changes.Added, d)
	}
	if err := tx.Commit(); err != nil {
		return changes, fmt.Errorf("store: replace device links: commit: %w", err)
	}
	return changes, nil
}

// LinkChangeSet describes what ReplaceDeviceLinks changed. DeviceIDs lists all
// devices whose link view changed (both endpoints of added/updated/removed
// links), deduplicated, for SSE broadcast.
type LinkChangeSet struct {
	Added   []DeviceLink
	Updated []DeviceLink
	Removed []DeviceLink
}

// Empty reports whether nothing changed.
func (c LinkChangeSet) Empty() bool {
	return len(c.Added) == 0 && len(c.Updated) == 0 && len(c.Removed) == 0
}

// DeviceIDs returns the unique device ids involved in any change.
func (c LinkChangeSet) DeviceIDs() []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	add := func(l DeviceLink) {
		for _, id := range []int64{l.LanDeviceID, l.TailnetDeviceID} {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	for _, l := range c.Added {
		add(l)
	}
	for _, l := range c.Updated {
		add(l)
	}
	for _, l := range c.Removed {
		add(l)
	}
	return out
}

// SetManualLink creates (or replaces any conflicting active link with) a
// manual link between lanID and tailnetID. A previous manual block on the same
// pair is cleared. It returns the stored active link plus the change set
// (conflicting links removed, link added/updated) for SSE.
func (s *Store) SetManualLink(ctx context.Context, lanID, tailnetID int64, reason string, now int64) (DeviceLink, LinkChangeSet, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	var changes LinkChangeSet
	var out DeviceLink
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, changes, fmt.Errorf("store: set manual link: begin: %w", err)
	}
	defer tx.Rollback()
	ok, verr := bothDevicesExist(ctx, tx, lanID, tailnetID)
	if verr != nil {
		return out, changes, verr
	}
	if !ok {
		return out, changes, ErrNotFound
	}
	// Remove any active link using either endpoint (replace semantics).
	existing, err := txQueryLinks(ctx, tx, `SELECT `+deviceLinkColumns+` FROM device_links
		WHERE manual_blocked = 0 AND (lan_device_id = ? OR tailnet_device_id = ?)`, lanID, tailnetID)
	if err != nil {
		return out, changes, err
	}
	alreadySameManual := false
	for _, l := range existing {
		if l.LanDeviceID == lanID && l.TailnetDeviceID == tailnetID {
			if l.Source == scanner.LinkSourceManual && l.Reason == reason {
				out = l
				alreadySameManual = true
				continue
			}
			if _, uerr := tx.ExecContext(ctx,
				`UPDATE device_links SET source = ?, confidence = ?, reason = ?, updated_at = ? WHERE id = ?`,
				scanner.LinkSourceManual, scanner.LinkConfidenceStrong, reason, now, l.ID); uerr != nil {
				return out, changes, fmt.Errorf("store: update manual link: %w", uerr)
			}
			l.Source, l.Confidence, l.Reason, l.UpdatedAt = scanner.LinkSourceManual, scanner.LinkConfidenceStrong, reason, now
			out = l
			changes.Updated = append(changes.Updated, l)
			continue
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_links WHERE id = ?`, l.ID); derr != nil {
			return out, changes, fmt.Errorf("store: delete conflicting link: %w", derr)
		}
		changes.Removed = append(changes.Removed, l)
	}
	if alreadySameManual {
		// Clear any stale manual block row for the pair (there should not be
		// one, but keep the state consistent).
		if _, derr := tx.ExecContext(ctx,
			`DELETE FROM device_links WHERE manual_blocked = 1 AND lan_device_id = ? AND tailnet_device_id = ?`,
			lanID, tailnetID); derr != nil {
			return out, changes, fmt.Errorf("store: clear manual block: %w", derr)
		}
		if err := tx.Commit(); err != nil {
			return out, changes, fmt.Errorf("store: set manual link: commit: %w", err)
		}
		return out, changes, nil
	}
	// Clear any manual block for the same pair before inserting.
	if _, derr := tx.ExecContext(ctx,
		`DELETE FROM device_links WHERE manual_blocked = 1 AND lan_device_id = ? AND tailnet_device_id = ?`,
		lanID, tailnetID); derr != nil {
		return out, changes, fmt.Errorf("store: clear manual block: %w", derr)
	}
	res, ierr := tx.ExecContext(ctx, `
		INSERT INTO device_links (lan_device_id, tailnet_device_id, source, confidence, reason, manual_blocked, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
		lanID, tailnetID, scanner.LinkSourceManual, scanner.LinkConfidenceStrong, reason, now, now)
	if ierr != nil {
		return out, changes, fmt.Errorf("store: insert manual link: %w", ierr)
	}
	id, _ := res.LastInsertId()
	out = DeviceLink{
		ID: id, LanDeviceID: lanID, TailnetDeviceID: tailnetID,
		Source: scanner.LinkSourceManual, Confidence: scanner.LinkConfidenceStrong,
		Reason: reason, CreatedAt: now, UpdatedAt: now,
	}
	changes.Added = append(changes.Added, out)
	if err := tx.Commit(); err != nil {
		return out, changes, fmt.Errorf("store: set manual link: commit: %w", err)
	}
	return out, changes, nil
}

// SetManualBlock removes any active link involving the pair (lanID, tailnetID)
// and records a manual_blocked row for that exact pair so the automatic
// matcher never links it again. An existing block row is kept (updated_at
// refreshed only when it changed). Returns the resulting block row and the
// change set (removed active links).
func (s *Store) SetManualBlock(ctx context.Context, lanID, tailnetID int64, reason string, now int64) (DeviceLink, LinkChangeSet, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	if reason == "" {
		reason = "用户手动解除关联"
	}
	var changes LinkChangeSet
	var out DeviceLink
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, changes, fmt.Errorf("store: set manual block: begin: %w", err)
	}
	defer tx.Rollback()
	ok, verr := bothDevicesExist(ctx, tx, lanID, tailnetID)
	if verr != nil {
		return out, changes, verr
	}
	if !ok {
		return out, changes, ErrNotFound
	}
	// Remove a matching active link (if linked) and record its removal.
	existing, err := txQueryLinks(ctx, tx, `SELECT `+deviceLinkColumns+` FROM device_links WHERE manual_blocked = 0`)
	if err != nil {
		return out, changes, err
	}
	// Active links are unique per device, so at most one active link on the
	// LAN side and one on the tailnet side can conflict. A manual block for
	// the pair blocks this exact pairing; removing the active links of the
	// LAN device and the tailnet device that match the pair only.
	for _, l := range existing {
		if l.LanDeviceID == lanID && l.TailnetDeviceID == tailnetID {
			if _, derr := tx.ExecContext(ctx, `DELETE FROM device_links WHERE id = ?`, l.ID); derr != nil {
				return out, changes, fmt.Errorf("store: delete linked row: %w", derr)
			}
			changes.Removed = append(changes.Removed, l)
		}
	}
	// Existing block row for the pair?
	blocks, err := txQueryLinks(ctx, tx, `SELECT `+deviceLinkColumns+` FROM device_links
		WHERE manual_blocked = 1 AND lan_device_id = ? AND tailnet_device_id = ?`, lanID, tailnetID)
	if err != nil {
		return out, changes, err
	}
	if len(blocks) > 0 {
		out = blocks[0]
		if out.Reason != reason {
			if _, uerr := tx.ExecContext(ctx, `UPDATE device_links SET reason = ?, updated_at = ? WHERE id = ?`, reason, now, out.ID); uerr != nil {
				return out, changes, fmt.Errorf("store: update manual block: %w", uerr)
			}
			out.Reason, out.UpdatedAt = reason, now
			changes.Updated = append(changes.Updated, out)
		}
	} else {
		res, ierr := tx.ExecContext(ctx, `
			INSERT INTO device_links (lan_device_id, tailnet_device_id, source, confidence, reason, manual_blocked, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?)`,
			lanID, tailnetID, scanner.LinkSourceManual, scanner.LinkConfidenceStrong, reason, now, now)
		if ierr != nil {
			return out, changes, fmt.Errorf("store: insert manual block: %w", ierr)
		}
		id, _ := res.LastInsertId()
		out = DeviceLink{
			ID: id, LanDeviceID: lanID, TailnetDeviceID: tailnetID,
			Source: scanner.LinkSourceManual, Confidence: scanner.LinkConfidenceStrong,
			Reason: reason, ManualBlocked: true, CreatedAt: now, UpdatedAt: now,
		}
		changes.Updated = append(changes.Updated, out)
	}
	if err := tx.Commit(); err != nil {
		return out, changes, fmt.Errorf("store: set manual block: commit: %w", err)
	}
	return out, changes, nil
}

// ClearManualOverrides removes every manual link and manual block for a
// tailnet device and/or a LAN device (non-zero ids). Zero ids are ignored.
// Active automatic links are removed too so the caller can immediately
// recompute; the returned change set lets the caller broadcast removals.
// If both ids are zero nothing is done.
func (s *Store) ClearManualOverrides(ctx context.Context, lanID, tailnetID int64) (LinkChangeSet, error) {
	var changes LinkChangeSet
	if lanID == 0 && tailnetID == 0 {
		return changes, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return changes, fmt.Errorf("store: clear manual overrides: begin: %w", err)
	}
	defer tx.Rollback()
	var rows []DeviceLink
	conds := []string{}
	args := []any{}
	if lanID != 0 {
		conds = append(conds, "lan_device_id = ?")
		args = append(args, lanID)
	}
	if tailnetID != 0 {
		conds = append(conds, "tailnet_device_id = ?")
		args = append(args, tailnetID)
	}
	where := strings.Join(conds, " OR ")
	query := `SELECT ` + deviceLinkColumns + ` FROM device_links WHERE ` + where
	rows, err = txQueryLinks(ctx, tx, query, args...)
	if err != nil {
		return changes, err
	}
	for _, l := range rows {
		if !l.ManualBlocked {
			changes.Removed = append(changes.Removed, l)
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_links WHERE id = ?`, l.ID); derr != nil {
			return changes, fmt.Errorf("store: clear manual overrides: delete: %w", derr)
		}
	}
	if err := tx.Commit(); err != nil {
		return changes, fmt.Errorf("store: clear manual overrides: commit: %w", err)
	}
	return changes, nil
}

// ClearManualOverridesForPair removes manual overrides (link or block) for an
// exact pair: when both ids are non-zero the pair rows are removed; otherwise
// it behaves like ClearManualOverrides. Provided for API callers that want
// "auto" on a pair without touching other devices.
func (s *Store) ClearManualOverridesForPair(ctx context.Context, lanID, tailnetID int64) (LinkChangeSet, error) {
	if lanID == 0 || tailnetID == 0 {
		return s.ClearManualOverrides(ctx, lanID, tailnetID)
	}
	var changes LinkChangeSet
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return changes, fmt.Errorf("store: clear pair overrides: begin: %w", err)
	}
	defer tx.Rollback()
	rows, err := txQueryLinks(ctx, tx, `SELECT `+deviceLinkColumns+` FROM device_links WHERE lan_device_id = ? AND tailnet_device_id = ?`, lanID, tailnetID)
	if err != nil {
		return changes, err
	}
	for _, l := range rows {
		if !l.ManualBlocked {
			changes.Removed = append(changes.Removed, l)
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_links WHERE id = ?`, l.ID); derr != nil {
			return changes, fmt.Errorf("store: clear pair overrides: delete: %w", derr)
		}
	}
	if err := tx.Commit(); err != nil {
		return changes, fmt.Errorf("store: clear pair overrides: commit: %w", err)
	}
	return changes, nil
}

// bothDevicesExist reports whether two device ids exist and belong to the
// expected networks: lanID must be a LAN device, tailnetID a tailnet device.
// Callers have already validated the pair; this double-checks existence (the
// network check is skipped so the store helper stays usable for tests with
// synthetic rows — the API layer validates networks explicitly).
func bothDevicesExist(ctx context.Context, tx *sql.Tx, lanID, tailnetID int64) (bool, error) {
	if lanID <= 0 || tailnetID <= 0 || lanID == tailnetID {
		return false, nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM devices WHERE id IN (?, ?)`, lanID, tailnetID).Scan(&n); err != nil {
		return false, fmt.Errorf("store: check devices exist: %w", err)
	}
	return n == 2, nil
}

func txQueryLinks(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]DeviceLink, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query device links: %w", err)
	}
	defer rows.Close()
	out := []DeviceLink{}
	for rows.Next() {
		l, err := scanDeviceLink(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device link: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate device links: %w", err)
	}
	return out, nil
}

// AttachLinks fills Device.Link / Device.LinkBlocked for the given devices
// from device_links. Exposed for callers that hold a device slice obtained
// without link info (e.g. a scan loop).
func (s *Store) AttachLinks(ctx context.Context, devices []scanner.Device) error {
	if len(devices) == 0 {
		return nil
	}
	tmp := append([]scanner.Device(nil), devices...)
	if err := s.attachLinks(ctx, tmp); err != nil {
		return err
	}
	copy(devices, tmp)
	return nil
}

// attachLinks fills Device.Link / Device.LinkBlocked for the given devices
// from device_links. Active links are unique per device; the counterpart
// summary is taken from the same slice when present, otherwise loaded from
// the devices table.
func (s *Store) attachLinks(ctx context.Context, devices []scanner.Device) error {
	if len(devices) == 0 {
		return nil
	}
	all, err := s.ListDeviceLinks(ctx)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}
	byID := make(map[int64]*scanner.Device, len(devices))
	for i := range devices {
		byID[devices[i].ID] = &devices[i]
	}
	// Resolve counterpart devices missing from the slice.
	get := func(id int64) (scanner.Device, bool) {
		if d, ok := byID[id]; ok {
			return *d, true
		}
		var d scanner.Device
		row := s.db.QueryRowContext(ctx, `SELECT `+deviceColumns+` FROM devices WHERE id = ?`, id)
		got, gerr := scanDevice(row)
		if gerr != nil {
			return d, false
		}
		byID[id] = &got
		return got, true
	}
	for _, l := range all {
		var self, other int64
		for _, id := range []int64{l.LanDeviceID, l.TailnetDeviceID} {
			if _, ok := byID[id]; !ok {
				continue
			}
			self = id
			other = l.TailnetDeviceID
			if id == l.TailnetDeviceID {
				other = l.LanDeviceID
			}
			if l.ManualBlocked {
				byID[id].LinkBlocked = true
				continue
			}
			od, ok := get(other)
			if !ok {
				continue
			}
			byID[self].Link = &scanner.DeviceLinkView{
				ID: l.ID, Source: l.Source, Confidence: l.Confidence, Reason: l.Reason,
				LinkedDeviceID: other,
				LinkedDevice: scanner.LinkedDeviceSummary{
					ID: od.ID, Network: od.Network, IP: od.IP, MAC: od.MAC,
					Hostname: od.Hostname, Name: od.Name, Online: od.Online,
					OS: od.OS, Type: od.Type, IsSelf: od.IsSelf,
				},
			}
		}
	}
	return nil
}
