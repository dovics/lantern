package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// DeviceMerge is one row of device_merges. Active rows (ManualBlocked=false)
// merge MergedDeviceID into PrimaryDeviceID; ManualBlocked=true rows record a
// user "unlink" that forbids the automatic matcher from merging that pair
// again (the pair is treated as unordered by the matcher).
type DeviceMerge struct {
	ID              int64  `json:"id"`
	PrimaryDeviceID int64  `json:"primary_device_id"`
	MergedDeviceID  int64  `json:"merged_device_id"`
	Source          string `json:"source"`
	Confidence      string `json:"confidence"`
	Reason          string `json:"reason"`
	ManualBlocked   bool   `json:"manual_blocked"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

const deviceMergeColumns = `id, primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at`

func scanDeviceMerge(r rowScanner) (DeviceMerge, error) {
	var (
		m       DeviceMerge
		blocked int
	)
	if err := r.Scan(&m.ID, &m.PrimaryDeviceID, &m.MergedDeviceID, &m.Source, &m.Confidence,
		&m.Reason, &blocked, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return DeviceMerge{}, err
	}
	m.ManualBlocked = blocked != 0
	return m, nil
}

func txQueryMerges(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]DeviceMerge, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query device merges: %w", err)
	}
	defer rows.Close()
	out := []DeviceMerge{}
	for rows.Next() {
		m, err := scanDeviceMerge(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device merge: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate device merges: %w", err)
	}
	return out, nil
}

// ListDeviceMerges returns every device_merges row (active merges and manual
// blocks), ordered by id.
func (s *Store) ListDeviceMerges(ctx context.Context) ([]DeviceMerge, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceMergeColumns+` FROM device_merges ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list device merges: %w", err)
	}
	defer rows.Close()
	out := []DeviceMerge{}
	for rows.Next() {
		m, err := scanDeviceMerge(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device merge: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate device merges: %w", err)
	}
	return out, nil
}

// ListActiveDeviceMerges returns only active merges (manual_blocked = 0).
func (s *Store) ListActiveDeviceMerges(ctx context.Context) ([]DeviceMerge, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceMergeColumns+` FROM device_merges WHERE manual_blocked = 0 ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list active device merges: %w", err)
	}
	defer rows.Close()
	out := []DeviceMerge{}
	for rows.Next() {
		m, err := scanDeviceMerge(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device merge: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate active device merges: %w", err)
	}
	return out, nil
}

// GetActiveMergeForDevice returns an active merge row involving device id:
// the row in which it is the merged (secondary) device if any, otherwise the
// first row in which it is the primary. ErrNotFound when it is in no group.
func (s *Store) GetActiveMergeForDevice(ctx context.Context, deviceID int64) (DeviceMerge, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceMergeColumns+` FROM device_merges
		 WHERE manual_blocked = 0 AND merged_device_id = ? ORDER BY id ASC LIMIT 1`, deviceID)
	m, err := scanDeviceMerge(row)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return DeviceMerge{}, fmt.Errorf("store: get active device merge: %w", err)
	}
	row = s.db.QueryRowContext(ctx,
		`SELECT `+deviceMergeColumns+` FROM device_merges
		 WHERE manual_blocked = 0 AND primary_device_id = ? ORDER BY id ASC LIMIT 1`, deviceID)
	m, err = scanDeviceMerge(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceMerge{}, ErrNotFound
	}
	if err != nil {
		return DeviceMerge{}, fmt.Errorf("store: get active device merge: %w", err)
	}
	return m, nil
}

// GetActiveMergeForPair returns the active merge row for the exact ordered
// pair (primary, merged). ErrNotFound when there is none.
func (s *Store) GetActiveMergeForPair(ctx context.Context, primaryID, mergedID int64) (DeviceMerge, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceMergeColumns+` FROM device_merges
		 WHERE manual_blocked = 0 AND primary_device_id = ? AND merged_device_id = ?`, primaryID, mergedID)
	m, err := scanDeviceMerge(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceMerge{}, ErrNotFound
	}
	if err != nil {
		return DeviceMerge{}, fmt.Errorf("store: get active device merge pair: %w", err)
	}
	return m, nil
}

// MergeChangeSet describes what a device_merges mutation changed.
type MergeChangeSet struct {
	Added   []DeviceMerge
	Updated []DeviceMerge
	Removed []DeviceMerge
}

// Empty reports whether nothing changed.
func (c MergeChangeSet) Empty() bool {
	return len(c.Added) == 0 && len(c.Updated) == 0 && len(c.Removed) == 0
}

// DeviceIDs returns the unique device ids involved in any change (both
// endpoints of added/updated/removed rows), deduplicated, for SSE broadcast.
func (c MergeChangeSet) DeviceIDs() []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	add := func(m DeviceMerge) {
		for _, id := range []int64{m.PrimaryDeviceID, m.MergedDeviceID} {
			if id != 0 && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	for _, m := range c.Added {
		add(m)
	}
	for _, m := range c.Updated {
		add(m)
	}
	for _, m := range c.Removed {
		add(m)
	}
	return out
}

// ReplaceDeviceMerges atomically replaces all active merge rows
// (manual_blocked=0) with the given set. Manual-blocked rows are untouched.
// A desired pair that is manually blocked (in either orientation) is skipped.
// Active rows whose (pair, source, confidence, reason) is unchanged keep their
// id and created_at; removed pairs are deleted; new pairs are inserted. A
// merged device can appear only once (first desired entry wins, manual rows
// are expected to be listed first by the caller). It returns the rows added,
// updated or removed so the caller can broadcast SSE events.
func (s *Store) ReplaceDeviceMerges(ctx context.Context, desired []DeviceMerge, now int64) (MergeChangeSet, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	var changes MergeChangeSet
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return changes, fmt.Errorf("store: replace device merges: begin: %w", err)
	}
	defer tx.Rollback()

	existing, err := txQueryMerges(ctx, tx, `SELECT `+deviceMergeColumns+` FROM device_merges WHERE manual_blocked = 0`)
	if err != nil {
		return changes, err
	}
	blockedRows, err := txQueryMerges(ctx, tx, `SELECT `+deviceMergeColumns+` FROM device_merges WHERE manual_blocked = 1`)
	if err != nil {
		return changes, err
	}
	blockedPairs := map[[2]int64]bool{}
	for _, b := range blockedRows {
		blockedPairs[[2]int64{b.PrimaryDeviceID, b.MergedDeviceID}] = true
		blockedPairs[[2]int64{b.MergedDeviceID, b.PrimaryDeviceID}] = true
	}
	type pair = [2]int64 // ordered {primary, merged}
	existingByPair := map[pair]DeviceMerge{}
	for _, m := range existing {
		existingByPair[pair{m.PrimaryDeviceID, m.MergedDeviceID}] = m
	}
	kept := map[pair]DeviceMerge{}
	usedMerged := map[int64]bool{}
	ordered := make([]pair, 0, len(desired))
	for _, d := range desired {
		if d.PrimaryDeviceID == d.MergedDeviceID || d.PrimaryDeviceID <= 0 || d.MergedDeviceID <= 0 {
			continue
		}
		p := pair{d.PrimaryDeviceID, d.MergedDeviceID}
		if _, dup := kept[p]; dup {
			continue
		}
		if blockedPairs[p] {
			continue
		}
		if usedMerged[d.MergedDeviceID] {
			continue
		}
		ok, verr := bothDevicesExist(ctx, tx, d.PrimaryDeviceID, d.MergedDeviceID)
		if verr != nil {
			return changes, verr
		}
		if !ok {
			continue
		}
		usedMerged[d.MergedDeviceID] = true
		d.ManualBlocked = false
		kept[p] = d
		ordered = append(ordered, p)
	}
	// Delete removed active rows.
	for p, old := range existingByPair {
		if _, ok := kept[p]; ok {
			continue
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, old.ID); derr != nil {
			return changes, fmt.Errorf("store: delete device merge: %w", derr)
		}
		old.ManualBlocked = false
		changes.Removed = append(changes.Removed, old)
	}
	// Insert or update desired rows.
	for _, p := range ordered {
		d := kept[p]
		if old, ok := existingByPair[p]; ok {
			if old.Source == d.Source && old.Confidence == d.Confidence && old.Reason == d.Reason {
				continue
			}
			if _, uerr := tx.ExecContext(ctx,
				`UPDATE device_merges SET source = ?, confidence = ?, reason = ?, updated_at = ? WHERE id = ?`,
				d.Source, d.Confidence, d.Reason, now, old.ID); uerr != nil {
				return changes, fmt.Errorf("store: update device merge: %w", uerr)
			}
			old.Source, old.Confidence, old.Reason, old.UpdatedAt = d.Source, d.Confidence, d.Reason, now
			changes.Updated = append(changes.Updated, old)
			continue
		}
		// Remove any conflicting active row using the same merged device (it
		// may still exist if its pair changed; it was deleted above, this is a
		// safety net).
		if _, derr := tx.ExecContext(ctx,
			`DELETE FROM device_merges WHERE manual_blocked = 0 AND merged_device_id = ?`, p[1]); derr != nil {
			return changes, fmt.Errorf("store: clear conflicting device merge: %w", derr)
		}
		res, ierr := tx.ExecContext(ctx, `
			INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
			p[0], p[1], d.Source, d.Confidence, d.Reason, now, now)
		if ierr != nil {
			return changes, fmt.Errorf("store: insert device merge: %w", ierr)
		}
		id, _ := res.LastInsertId()
		d.ID, d.CreatedAt, d.UpdatedAt, d.ManualBlocked = id, now, now, false
		changes.Added = append(changes.Added, d)
	}
	if err := tx.Commit(); err != nil {
		return changes, fmt.Errorf("store: replace device merges: commit: %w", err)
	}
	return changes, nil
}

// SetManualMerge makes mergedID a manual secondary of primaryID (source =
// manual, confidence = strong). Replacement rules:
//   - mergedID is detached from any group it currently belongs to (as a
//     secondary of another primary).
//   - primaryID is detached from any group it currently belongs to as a
//     secondary (it becomes a primary).
//   - secondaries previously attached to mergedID (if it was a primary) are
//     re-attached to primaryID, unless the pair (primaryID, secondary) is
//     manually blocked.
//   - any manual block for the unordered pair (primaryID, mergedID) is
//     cleared; existing secondaries of primaryID stay with it.
//
// It returns the stored manual row plus the change set (rows added, updated
// or removed) for SSE.
func (s *Store) SetManualMerge(ctx context.Context, primaryID, mergedID int64, reason string, now int64) (DeviceMerge, MergeChangeSet, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	if reason == "" {
		reason = "用户手动合并"
	}
	var changes MergeChangeSet
	var out DeviceMerge
	if primaryID == mergedID || primaryID <= 0 || mergedID <= 0 {
		return out, changes, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, changes, fmt.Errorf("store: set manual merge: begin: %w", err)
	}
	defer tx.Rollback()
	ok, verr := bothDevicesExist(ctx, tx, primaryID, mergedID)
	if verr != nil {
		return out, changes, verr
	}
	if !ok {
		return out, changes, ErrNotFound
	}
	active, err := txQueryMerges(ctx, tx, `SELECT `+deviceMergeColumns+` FROM device_merges WHERE manual_blocked = 0`)
	if err != nil {
		return out, changes, err
	}
	// Clear manual blocks for the unordered pair.
	if _, derr := tx.ExecContext(ctx,
		`DELETE FROM device_merges WHERE manual_blocked = 1 AND ((primary_device_id = ? AND merged_device_id = ?) OR (primary_device_id = ? AND merged_device_id = ?))`,
		primaryID, mergedID, mergedID, primaryID); derr != nil {
		return out, changes, fmt.Errorf("store: clear manual merge block: %w", derr)
	}
	// Drop rows that conflict with the new orientation:
	//   - mergedID as secondary of anyone (including primaryID itself);
	//   - primaryID as secondary of anyone;
	//   - mergedID as primary of someone: remember those secondaries to move
	//     them under primaryID.
	var moveChildren []DeviceMerge
	alreadyManual := (*DeviceMerge)(nil)
	for _, m := range active {
		switch {
		case m.MergedDeviceID == mergedID && m.PrimaryDeviceID == primaryID:
			c := m
			alreadyManual = &c
		case m.MergedDeviceID == mergedID:
			if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, m.ID); derr != nil {
				return out, changes, fmt.Errorf("store: delete conflicting merge: %w", derr)
			}
			changes.Removed = append(changes.Removed, m)
		case m.MergedDeviceID == primaryID:
			if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, m.ID); derr != nil {
				return out, changes, fmt.Errorf("store: delete conflicting merge: %w", derr)
			}
			changes.Removed = append(changes.Removed, m)
		case m.PrimaryDeviceID == mergedID:
			moveChildren = append(moveChildren, m)
		}
	}
	// Re-attach mergedID's former secondaries under primaryID (skip ones
	// manually unlinked from primaryID).
	blockedRows, err := txQueryMerges(ctx, tx, `SELECT `+deviceMergeColumns+` FROM device_merges WHERE manual_blocked = 1`)
	if err != nil {
		return out, changes, err
	}
	blocked := map[[2]int64]bool{}
	for _, b := range blockedRows {
		blocked[[2]int64{b.PrimaryDeviceID, b.MergedDeviceID}] = true
		blocked[[2]int64{b.MergedDeviceID, b.PrimaryDeviceID}] = true
	}
	var reattached []DeviceMerge
	for _, m := range moveChildren {
		if m.MergedDeviceID == primaryID || blocked[[2]int64{primaryID, m.MergedDeviceID}] {
			// primaryID was a child of mergedID: just delete that row.
			if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, m.ID); derr != nil {
				return out, changes, fmt.Errorf("store: delete moved merge: %w", derr)
			}
			changes.Removed = append(changes.Removed, m)
			continue
		}
		if _, uerr := tx.ExecContext(ctx,
			`UPDATE device_merges SET primary_device_id = ?, updated_at = ? WHERE id = ?`,
			primaryID, now, m.ID); uerr != nil {
			return out, changes, fmt.Errorf("store: reattach merge: %w", uerr)
		}
		m.PrimaryDeviceID = primaryID
		reattached = append(reattached, m)
	}
	if alreadyManual != nil {
		if alreadyManual.Source == scanner.MergeSourceManual && alreadyManual.Reason == reason {
			out = *alreadyManual
			if err := tx.Commit(); err != nil {
				return out, changes, fmt.Errorf("store: set manual merge: commit: %w", err)
			}
			return out, changes, nil
		}
		if _, uerr := tx.ExecContext(ctx,
			`UPDATE device_merges SET source = ?, confidence = ?, reason = ?, updated_at = ? WHERE id = ?`,
			scanner.MergeSourceManual, scanner.MergeConfidenceStrong, reason, now, alreadyManual.ID); uerr != nil {
			return out, changes, fmt.Errorf("store: update manual merge: %w", uerr)
		}
		old := *alreadyManual
		alreadyManual.Source, alreadyManual.Confidence, alreadyManual.Reason, alreadyManual.UpdatedAt =
			scanner.MergeSourceManual, scanner.MergeConfidenceStrong, reason, now
		out = *alreadyManual
		changes.Updated = append(changes.Updated, old)
	} else {
		res, ierr := tx.ExecContext(ctx, `
			INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
			primaryID, mergedID, scanner.MergeSourceManual, scanner.MergeConfidenceStrong, reason, now, now)
		if ierr != nil {
			return out, changes, fmt.Errorf("store: insert manual merge: %w", ierr)
		}
		id, _ := res.LastInsertId()
		out = DeviceMerge{
			ID: id, PrimaryDeviceID: primaryID, MergedDeviceID: mergedID,
			Source: scanner.MergeSourceManual, Confidence: scanner.MergeConfidenceStrong,
			Reason: reason, CreatedAt: now, UpdatedAt: now,
		}
		changes.Added = append(changes.Added, out)
	}
	// Capture the pre-update snapshots of re-attached children as Updated
	// events only after the manual row itself was inserted/deleted so the
	// resulting set is conflict-free.
	for _, m := range reattached {
		old := m
		old.PrimaryDeviceID = mergedID
		old.UpdatedAt = now
		changes.Updated = append(changes.Updated, old)
	}
	if err := tx.Commit(); err != nil {
		return out, changes, fmt.Errorf("store: set manual merge: commit: %w", err)
	}
	return out, changes, nil
}

// SetManualMergeBlock removes any active merge involving the exact pair
// (primaryID, mergedID) — in either orientation — and records a
// manual_blocked row for the pair so the automatic matcher never merges it
// again. An existing block row is kept (reason/updated_at refreshed only when
// changed). Returns the resulting block row and the change set.
func (s *Store) SetManualMergeBlock(ctx context.Context, primaryID, mergedID int64, reason string, now int64) (DeviceMerge, MergeChangeSet, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	if reason == "" {
		reason = "用户手动拆分"
	}
	var changes MergeChangeSet
	var out DeviceMerge
	if primaryID == mergedID || primaryID <= 0 || mergedID <= 0 {
		return out, changes, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, changes, fmt.Errorf("store: set manual merge block: begin: %w", err)
	}
	defer tx.Rollback()
	ok, verr := bothDevicesExist(ctx, tx, primaryID, mergedID)
	if verr != nil {
		return out, changes, verr
	}
	if !ok {
		return out, changes, ErrNotFound
	}
	active, err := txQueryMerges(ctx, tx, `SELECT `+deviceMergeColumns+` FROM device_merges WHERE manual_blocked = 0`)
	if err != nil {
		return out, changes, err
	}
	for _, m := range active {
		samePair := (m.PrimaryDeviceID == primaryID && m.MergedDeviceID == mergedID) ||
			(m.PrimaryDeviceID == mergedID && m.MergedDeviceID == primaryID)
		if !samePair {
			continue
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, m.ID); derr != nil {
			return out, changes, fmt.Errorf("store: delete merged row: %w", derr)
		}
		changes.Removed = append(changes.Removed, m)
	}
	blocks, err := txQueryMerges(ctx, tx,
		`SELECT `+deviceMergeColumns+` FROM device_merges
		 WHERE manual_blocked = 1 AND ((primary_device_id = ? AND merged_device_id = ?) OR (primary_device_id = ? AND merged_device_id = ?))`,
		primaryID, mergedID, mergedID, primaryID)
	if err != nil {
		return out, changes, err
	}
	if len(blocks) > 0 {
		out = blocks[0]
		if out.Reason != reason {
			if _, uerr := tx.ExecContext(ctx, `UPDATE device_merges SET reason = ?, updated_at = ? WHERE id = ?`, reason, now, out.ID); uerr != nil {
				return out, changes, fmt.Errorf("store: update manual merge block: %w", uerr)
			}
			out.Reason, out.UpdatedAt = reason, now
			changes.Updated = append(changes.Updated, out)
		}
	} else {
		res, ierr := tx.ExecContext(ctx, `
			INSERT INTO device_merges (primary_device_id, merged_device_id, source, confidence, reason, manual_blocked, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?)`,
			primaryID, mergedID, scanner.MergeSourceManual, scanner.MergeConfidenceStrong, reason, now, now)
		if ierr != nil {
			return out, changes, fmt.Errorf("store: insert manual merge block: %w", ierr)
		}
		id, _ := res.LastInsertId()
		out = DeviceMerge{
			ID: id, PrimaryDeviceID: primaryID, MergedDeviceID: mergedID,
			Source: scanner.MergeSourceManual, Confidence: scanner.MergeConfidenceStrong,
			Reason: reason, ManualBlocked: true, CreatedAt: now, UpdatedAt: now,
		}
		changes.Updated = append(changes.Updated, out)
	}
	if err := tx.Commit(); err != nil {
		return out, changes, fmt.Errorf("store: set manual merge block: commit: %w", err)
	}
	return out, changes, nil
}

// ClearManualMergeOverrides removes manual overrides (manual merge rows and
// manual_blocked rows) for a device:
//   - pair form (both ids non-zero): only the exact unordered pair;
//   - single-device form: every manual/blocked row involving the device.
//
// Active automatic rows are left for the caller's recompute to replace; the
// returned change set lists the removed override rows for SSE.
func (s *Store) ClearManualMergeOverrides(ctx context.Context, primaryID, mergedID int64) (MergeChangeSet, error) {
	var changes MergeChangeSet
	if primaryID == 0 && mergedID == 0 {
		return changes, nil
	}
	if primaryID != 0 && mergedID != 0 && primaryID != mergedID {
		return s.ClearManualMergeOverridesForPair(ctx, primaryID, mergedID)
	}
	id := primaryID
	if id == 0 {
		id = mergedID
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return changes, fmt.Errorf("store: clear manual merge overrides: begin: %w", err)
	}
	defer tx.Rollback()
	rows, err := txQueryMerges(ctx, tx,
		`SELECT `+deviceMergeColumns+` FROM device_merges
		 WHERE (manual_blocked = 1 OR source = 'manual') AND (primary_device_id = ? OR merged_device_id = ?)`, id, id)
	if err != nil {
		return changes, err
	}
	for _, m := range rows {
		if !m.ManualBlocked {
			changes.Removed = append(changes.Removed, m)
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, m.ID); derr != nil {
			return changes, fmt.Errorf("store: clear manual merge overrides: delete: %w", derr)
		}
	}
	if err := tx.Commit(); err != nil {
		return changes, fmt.Errorf("store: clear manual merge overrides: commit: %w", err)
	}
	return changes, nil
}

// ClearManualMergeOverridesForPair removes manual overrides (manual merge or
// block) for the exact unordered pair.
func (s *Store) ClearManualMergeOverridesForPair(ctx context.Context, a, b int64) (MergeChangeSet, error) {
	var changes MergeChangeSet
	if a == 0 || b == 0 {
		return s.ClearManualMergeOverrides(ctx, a, b)
	}
	if a == b {
		return changes, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return changes, fmt.Errorf("store: clear merge pair overrides: begin: %w", err)
	}
	defer tx.Rollback()
	rows, err := txQueryMerges(ctx, tx,
		`SELECT `+deviceMergeColumns+` FROM device_merges
		 WHERE (manual_blocked = 1 OR source = 'manual') AND
		   ((primary_device_id = ? AND merged_device_id = ?) OR (primary_device_id = ? AND merged_device_id = ?))`,
		a, b, b, a)
	if err != nil {
		return changes, err
	}
	for _, m := range rows {
		if !m.ManualBlocked {
			changes.Removed = append(changes.Removed, m)
		}
		if _, derr := tx.ExecContext(ctx, `DELETE FROM device_merges WHERE id = ?`, m.ID); derr != nil {
			return changes, fmt.Errorf("store: clear merge pair overrides: delete: %w", derr)
		}
	}
	if err := tx.Commit(); err != nil {
		return changes, fmt.Errorf("store: clear merge pair overrides: commit: %w", err)
	}
	return changes, nil
}

// AttachMerges fills Device.MergedInto / Device.MergedDevices / MergeBlocked /
// GroupOnline for the given devices from device_merges.
func (s *Store) AttachMerges(ctx context.Context, devices []scanner.Device) error {
	if len(devices) == 0 {
		return nil
	}
	tmp := append([]scanner.Device(nil), devices...)
	if err := s.attachMerges(ctx, tmp); err != nil {
		return err
	}
	copy(devices, tmp)
	return nil
}

// attachMerges fills the merge view fields for devices from device_merges.
// Secondary summaries include the member's tailnet link (when it has one).
func (s *Store) attachMerges(ctx context.Context, devices []scanner.Device) error {
	if len(devices) == 0 {
		return nil
	}
	all, err := s.ListDeviceMerges(ctx)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}
	activeByPrimary := map[int64][]DeviceMerge{}
	activeByMerged := map[int64]DeviceMerge{}
	blockedDevice := map[int64]bool{}
	affected := map[int64]bool{}
	for _, m := range all {
		if m.ManualBlocked {
			blockedDevice[m.PrimaryDeviceID] = true
			blockedDevice[m.MergedDeviceID] = true
			continue
		}
		activeByPrimary[m.PrimaryDeviceID] = append(activeByPrimary[m.PrimaryDeviceID], m)
		activeByMerged[m.MergedDeviceID] = m
		affected[m.PrimaryDeviceID] = true
		affected[m.MergedDeviceID] = true
	}
	if len(affected) == 0 && len(blockedDevice) == 0 {
		return nil
	}
	byID := make(map[int64]*scanner.Device, len(devices))
	for i := range devices {
		byID[devices[i].ID] = &devices[i]
	}
	// Raw device rows for group members not present in the slice.
	extra := map[int64]scanner.Device{}
	fetch := func(id int64) (scanner.Device, bool) {
		if d, ok := byID[id]; ok {
			return *d, true
		}
		if d, ok := extra[id]; ok {
			return d, true
		}
		row := s.db.QueryRowContext(ctx, `SELECT `+deviceColumns+` FROM devices WHERE id = ?`, id)
		d, gerr := scanDevice(row)
		if gerr != nil {
			return scanner.Device{}, false
		}
		extra[id] = d
		return d, true
	}
	// Links of members (for summary.has_tailnet_link / linked_tailnet_device).
	var linkByLan map[int64]DeviceLink
	var linkLoaded bool
	loadLinks := func() {
		if linkLoaded {
			return
		}
		linkLoaded = true
		linkByLan = map[int64]DeviceLink{}
		if links, lerr := s.ListDeviceLinks(ctx); lerr == nil {
			for _, l := range links {
				if !l.ManualBlocked {
					linkByLan[l.LanDeviceID] = l
				}
			}
		}
	}
	// groupOnline computes "any member of the group is online" per primary.
	groupOnline := map[int64]bool{}
	onlineFor := func(primaryID int64) bool {
		if v, ok := groupOnline[primaryID]; ok {
			return v
		}
		on := false
		if d, ok := fetch(primaryID); ok && d.Online {
			on = true
		}
		for _, m := range activeByPrimary[primaryID] {
			if d, ok := fetch(m.MergedDeviceID); ok && d.Online {
				on = true
			}
		}
		groupOnline[primaryID] = on
		return on
	}
	for i := range devices {
		d := &devices[i]
		if blockedDevice[d.ID] {
			d.MergeBlocked = true
		}
		if m, ok := activeByMerged[d.ID]; ok {
			d.MergedInto = m.PrimaryDeviceID
			if onlineFor(m.PrimaryDeviceID) {
				d.GroupOnline = true
			}
			continue
		}
		members := activeByPrimary[d.ID]
		if len(members) == 0 {
			continue
		}
		sort.Slice(members, func(a, b int) bool { return members[a].MergedDeviceID < members[b].MergedDeviceID })
		summaries := make([]scanner.MergeDeviceSummary, 0, len(members))
		for _, m := range members {
			md, ok := fetch(m.MergedDeviceID)
			if !ok {
				continue
			}
			sum := scanner.MergeDeviceSummary{
				ID: md.ID, Network: md.Network, IP: md.IP, MAC: md.MAC,
				Hostname: md.Hostname, Name: md.Name, Online: md.Online,
				OS: md.OS, Type: md.Type, Vendor: md.Vendor, Services: md.Services,
				IsSelf:      md.IsSelf,
				MergeSource: m.Source, MergeConfidence: m.Confidence, MergeReason: m.Reason,
			}
			if sum.Services == nil {
				sum.Services = []string{}
			}
			loadLinks()
			if l, linked := linkByLan[md.ID]; linked {
				if td, tok := fetch(l.TailnetDeviceID); tok && td.Network == scanner.NetworkTailnet {
					sum.HasTailnetLink = true
					sum.LinkedTailnetDevice = &scanner.LinkedDeviceSummary{
						ID: td.ID, Network: td.Network, IP: td.IP, MAC: td.MAC,
						Hostname: td.Hostname, Name: td.Name, Online: td.Online,
						OS: td.OS, Type: td.Type, IsSelf: td.IsSelf,
					}
				}
			}
			summaries = append(summaries, sum)
		}
		if len(summaries) > 0 {
			d.MergedDevices = summaries
			if onlineFor(d.ID) {
				d.GroupOnline = true
			}
		}
	}
	return nil
}
