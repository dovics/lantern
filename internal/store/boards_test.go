package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestBoardsCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	empty, err := st.ListBoards(ctx)
	if err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty list = %#v, want non-nil empty slice", empty)
	}

	// Create with positions: floats must round-trip, unknown ids are kept.
	pos := map[string]BoardPosition{
		"7":  {X: -120.25, Y: 40},
		"1":  {X: 0, Y: 0},
		"99": {X: 12345.5, Y: -20000},
	}
	b1, err := st.CreateBoard(ctx, Board{Name: "常用设备", Positions: pos})
	if err != nil {
		t.Fatalf("create board: %v", err)
	}
	if b1.ID == 0 || b1.Name != "常用设备" || b1.DeviceCount != 3 {
		t.Fatalf("created board = %+v", b1)
	}
	if b1.CreatedAt == 0 || b1.CreatedAt != b1.UpdatedAt {
		t.Errorf("timestamps = %d/%d", b1.CreatedAt, b1.UpdatedAt)
	}
	if got := b1.Positions["7"]; got.X != -120.25 || got.Y != 40 {
		t.Errorf("position 7 = %+v, want {-120.25 40}", got)
	}
	if got := b1.Positions["99"]; got.X != 12345.5 || got.Y != -20000 {
		t.Errorf("position 99 = %+v", got)
	}

	// Create without positions defaults to {}.
	b2, err := st.CreateBoard(ctx, Board{Name: "空面板"})
	if err != nil {
		t.Fatalf("create empty board: %v", err)
	}
	if b2.Positions == nil || len(b2.Positions) != 0 || b2.DeviceCount != 0 {
		t.Errorf("empty board positions = %#v count=%d", b2.Positions, b2.DeviceCount)
	}

	// GetBoard returns the stored board.
	got, err := st.GetBoard(ctx, b1.ID)
	if err != nil {
		t.Fatalf("get board: %v", err)
	}
	if got.Name != "常用设备" || len(got.Positions) != 3 || got.Positions["7"].X != -120.25 || got.DeviceCount != 3 {
		t.Errorf("get board = %+v", got)
	}
	if _, err := st.GetBoard(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("get missing err = %v, want ErrNotFound", err)
	}

	// UpdateBoard: name only keeps positions.
	newName := "核心节点"
	upd, err := st.UpdateBoard(ctx, b1.ID, BoardPatch{Name: &newName})
	if err != nil {
		t.Fatalf("rename board: %v", err)
	}
	if upd.Name != "核心节点" || len(upd.Positions) != 3 || upd.DeviceCount != 3 || upd.CreatedAt != b1.CreatedAt {
		t.Errorf("renamed board = %+v", upd)
	}
	if upd.UpdatedAt < b1.UpdatedAt {
		t.Errorf("updated_at went backwards: %d < %d", upd.UpdatedAt, b1.UpdatedAt)
	}

	// UpdateBoard: positions only keeps name and replaces the whole map.
	replaced := map[string]BoardPosition{"5": {X: 1.5, Y: -2.5}}
	upd, err = st.UpdateBoard(ctx, b1.ID, BoardPatch{Positions: &replaced})
	if err != nil {
		t.Fatalf("replace positions: %v", err)
	}
	if upd.Name != "核心节点" || upd.DeviceCount != 1 || upd.Positions["5"].X != 1.5 || upd.Positions["5"].Y != -2.5 {
		t.Errorf("replaced board = %+v", upd)
	}
	if _, stale := upd.Positions["7"]; stale {
		t.Errorf("old position survived replacement: %+v", upd.Positions)
	}

	// UpdateBoard: both fields at once.
	both := "同时更新"
	cleared := map[string]BoardPosition{}
	upd, err = st.UpdateBoard(ctx, b1.ID, BoardPatch{Name: &both, Positions: &cleared})
	if err != nil {
		t.Fatalf("clear positions: %v", err)
	}
	if upd.Name != "同时更新" || len(upd.Positions) != 0 || upd.DeviceCount != 0 {
		t.Errorf("cleared board = %+v", upd)
	}

	// UpdateBoard: empty patch leaves everything unchanged.
	upd, err = st.UpdateBoard(ctx, b1.ID, BoardPatch{})
	if err != nil || upd.Name != "同时更新" || upd.DeviceCount != 0 {
		t.Errorf("noop update = %+v err=%v", upd, err)
	}

	// UpdateBoard missing -> ErrNotFound.
	if _, err := st.UpdateBoard(ctx, 9999, BoardPatch{Name: &newName}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing err = %v, want ErrNotFound", err)
	}

	// ListBoards orders by created_at, then id.
	early, err := st.CreateBoard(ctx, Board{Name: "最早", CreatedAt: 100})
	if err != nil {
		t.Fatal(err)
	}
	tieA, err := st.CreateBoard(ctx, Board{Name: "同刻A", CreatedAt: 200})
	if err != nil {
		t.Fatal(err)
	}
	tieB, err := st.CreateBoard(ctx, Board{Name: "同刻B", CreatedAt: 200})
	if err != nil {
		t.Fatal(err)
	}
	all, err := st.ListBoards(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("list len = %d, want 5", len(all))
	}
	if all[0].ID != early.ID || all[1].ID != tieA.ID || all[2].ID != tieB.ID {
		t.Errorf("list order = %v %v %v", all[0].Name, all[1].Name, all[2].Name)
	}
	if all[0].CreatedAt != 100 || all[1].CreatedAt != 200 {
		t.Errorf("created_at = %d %d", all[0].CreatedAt, all[1].CreatedAt)
	}

	// DeleteBoard: missing -> ErrNotFound; existing -> gone; deleting again -> ErrNotFound.
	if err := st.DeleteBoard(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing err = %v, want ErrNotFound", err)
	}
	if err := st.DeleteBoard(ctx, b2.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.GetBoard(ctx, b2.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete err = %v, want ErrNotFound", err)
	}
	if err := st.DeleteBoard(ctx, b2.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete err = %v, want ErrNotFound", err)
	}
}

func TestBoardsLimit(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	for i := 0; i < MaxBoards; i++ {
		if _, err := st.CreateBoard(ctx, Board{Name: fmt.Sprintf("面板 %d", i)}); err != nil {
			t.Fatalf("create #%d: %v", i, err)
		}
	}
	if _, err := st.CreateBoard(ctx, Board{Name: "第 21 个"}); !errors.Is(err, ErrBoardLimit) {
		t.Fatalf("21st create err = %v, want ErrBoardLimit", err)
	}
	// Deleting one frees a slot.
	boards, err := st.ListBoards(ctx)
	if err != nil || len(boards) != MaxBoards {
		t.Fatalf("list = %d err=%v", len(boards), err)
	}
	if err := st.DeleteBoard(ctx, boards[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateBoard(ctx, Board{Name: "补位"}); err != nil {
		t.Fatalf("create after delete: %v", err)
	}
}

func TestBoardsHiddenRoundTripAndNormalize(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// Create without hidden defaults to an empty non-nil slice.
	b, err := st.CreateBoard(ctx, Board{Name: "默认"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Hidden == nil || len(b.Hidden) != 0 || b.HiddenCount != 0 {
		t.Fatalf("default hidden = %#v count=%d, want []", b.Hidden, b.HiddenCount)
	}

	// Create with hidden: valid ids kept in input order; duplicates removed;
	// unknown-but-valid ids preserved; invalid ids dropped.
	created, err := st.CreateBoard(ctx, Board{
		Name:       "隐藏测试",
		Positions:  map[string]BoardPosition{"7": {X: 1, Y: 2}, "3": {X: 0, Y: 0}},
		Hidden:     []string{"7", "99", "7", "abc", "07", "0", "-1", "3"},
	})
	if err != nil {
		t.Fatalf("create with hidden: %v", err)
	}
	wantHidden := []string{"7", "99", "3"}
	if len(created.Hidden) != len(wantHidden) || created.HiddenCount != len(wantHidden) {
		t.Fatalf("created hidden = %#v count=%d, want %v", created.Hidden, created.HiddenCount, wantHidden)
	}
	for i, id := range wantHidden {
		if created.Hidden[i] != id {
			t.Errorf("created hidden[%d] = %q, want %q (%v)", i, created.Hidden[i], id, created.Hidden)
		}
	}
	// Positions are untouched by hidden (no cross-effect in the store).
	if created.DeviceCount != 2 || len(created.Positions) != 2 {
		t.Errorf("positions affected by hidden: %+v", created.Positions)
	}

	// GetBoard and ListBoards round-trip the same list.
	got, err := st.GetBoard(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hidden) != 3 || got.Hidden[0] != "7" || got.Hidden[1] != "99" || got.Hidden[2] != "3" || got.HiddenCount != 3 {
		t.Errorf("get hidden = %#v count=%d", got.Hidden, got.HiddenCount)
	}
	all, err := st.ListBoards(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("list = %d err=%v", len(all), err)
	}
	found := false
	for _, lb := range all {
		if lb.ID == created.ID {
			found = true
			if len(lb.Hidden) != 3 || lb.HiddenCount != 3 {
				t.Errorf("list hidden = %#v count=%d", lb.Hidden, lb.HiddenCount)
			}
		}
	}
	if !found {
		t.Errorf("created board missing from list")
	}

	// Hidden is per-board: the other board still has none.
	other, err := st.GetBoard(ctx, b.ID)
	if err != nil || len(other.Hidden) != 0 || other.HiddenCount != 0 {
		t.Errorf("other board hidden = %#v err=%v", other.Hidden, err)
	}

	// UpdateBoard with hidden only keeps name and positions, replaces hidden.
	next := []string{"1", "2", "1", "bad"}
	upd, err := st.UpdateBoard(ctx, created.ID, BoardPatch{Hidden: &next})
	if err != nil {
		t.Fatalf("update hidden: %v", err)
	}
	if upd.Name != "隐藏测试" || upd.DeviceCount != 2 || upd.Positions["7"].X != 1 {
		t.Errorf("name/positions changed on hidden-only update: %+v", upd)
	}
	if len(upd.Hidden) != 2 || upd.Hidden[0] != "1" || upd.Hidden[1] != "2" || upd.HiddenCount != 2 {
		t.Errorf("updated hidden = %#v count=%d, want [1 2]", upd.Hidden, upd.HiddenCount)
	}

	// UpdateBoard name only keeps hidden.
	newName := "改名保留隐藏"
	upd, err = st.UpdateBoard(ctx, created.ID, BoardPatch{Name: &newName})
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != newName || len(upd.Hidden) != 2 || upd.Hidden[1] != "2" {
		t.Errorf("rename lost hidden: %+v", upd)
	}

	// Empty slice clears hidden.
	cleared := []string{}
	upd, err = st.UpdateBoard(ctx, created.ID, BoardPatch{Hidden: &cleared})
	if err != nil {
		t.Fatal(err)
	}
	if upd.Hidden == nil || len(upd.Hidden) != 0 || upd.HiddenCount != 0 {
		t.Errorf("cleared hidden = %#v count=%d", upd.Hidden, upd.HiddenCount)
	}
	if upd.Name != newName || upd.DeviceCount != 2 {
		t.Errorf("clear hidden changed other fields: %+v", upd)
	}

	// Empty patch leaves hidden unchanged (set a value first).
	set := []string{"42"}
	if _, err := st.UpdateBoard(ctx, created.ID, BoardPatch{Hidden: &set}); err != nil {
		t.Fatal(err)
	}
	upd, err = st.UpdateBoard(ctx, created.ID, BoardPatch{})
	if err != nil || len(upd.Hidden) != 1 || upd.Hidden[0] != "42" {
		t.Errorf("noop update = %+v err=%v", upd, err)
	}
}

func TestBoardsCorruptHiddenDegradesToEmpty(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	b, err := st.CreateBoard(ctx, Board{Name: "损坏隐藏", Hidden: []string{"1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`not-json`, `null`, `{}`, `{"1":true}`, `[1,2]`, `["abc","07"]`, `["1","1","2"]`,
	} {
		if _, err := st.DB().Exec(`UPDATE topology_boards SET hidden = ? WHERE id = ?`, raw, b.ID); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetBoard(ctx, b.ID)
		if err != nil {
			t.Fatalf("get hidden=%q: %v", raw, err)
		}
		want := []string{}
		if raw == `["1","1","2"]` {
			want = []string{"1", "2"}
		}
		if got.Hidden == nil || len(got.Hidden) != len(want) || got.HiddenCount != len(want) {
			t.Errorf("hidden raw=%s -> %#v count=%d, want %v", raw, got.Hidden, got.HiddenCount, want)
			continue
		}
		for i := range want {
			if got.Hidden[i] != want[i] {
				t.Errorf("hidden raw=%s -> %#v, want %v", raw, got.Hidden, want)
				break
			}
		}
	}
}

func TestBoardsCorruptPositionsDegradeToEmpty(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	b, err := st.CreateBoard(ctx, Board{Name: "损坏", Positions: map[string]BoardPosition{"1": {X: 1, Y: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE topology_boards SET positions = 'not-json' WHERE id = ?`, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBoard(ctx, b.ID)
	if err != nil {
		t.Fatalf("get corrupt: %v", err)
	}
	if got.Positions == nil || len(got.Positions) != 0 || got.DeviceCount != 0 {
		t.Errorf("corrupt positions = %#v count=%d", got.Positions, got.DeviceCount)
	}
}

func TestMigration0008UpgradesV7DBWithData(t *testing.T) {
	// Build a database at schema version 7 (the Phase 3 production version),
	// add real rows, drop the 0007/0008 artifacts and reopen to verify the
	// in-place upgrade keeps all existing data and creates a usable 0008 table.
	path := filepath.Join(t.TempDir(), "v7.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dev, err := st.UpsertDevice(ctx, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "HGW", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateNotification(ctx, Notification{Kind: "new_device", Title: "发现新设备", Body: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWebhook(ctx, Webhook{Name: "h", URL: "http://192.168.1.18:8123/x", Events: []string{"*"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Roll back to v7 (drop 0008/0009 artifacts and their migration rows).
	if _, err := st.DB().Exec(`DROP TABLE topology_boards`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version IN (8, 9)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v7 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 10 {
		t.Fatalf("schema version = %d, want 10", version)
	}
	// Existing data survived.
	got, err := st2.GetDevice(ctx, dev.ID)
	if err != nil || got.MAC != "00:e0:fc:00:00:01" || !got.IsGateway {
		t.Errorf("device lost: %+v err=%v", got, err)
	}
	notifs, _, _ := st2.ListNotifications(ctx, 10)
	if len(notifs) != 1 || notifs[0].Kind != "new_device" {
		t.Errorf("notifications lost: %+v", notifs)
	}
	hooks, err := st2.ListWebhooks(ctx)
	if err != nil || len(hooks) != 1 || hooks[0].Name != "h" {
		t.Errorf("webhooks lost: %+v err=%v", hooks, err)
	}
	// The new table exists and is usable after upgrade.
	boards, err := st2.ListBoards(ctx)
	if err != nil || len(boards) != 0 {
		t.Fatalf("list boards after upgrade = %+v err=%v", boards, err)
	}
	b, err := st2.CreateBoard(ctx, Board{Name: "升级后", Positions: map[string]BoardPosition{
		fmt.Sprintf("%d", dev.ID): {X: -10.5, Y: 20},
	}})
	if err != nil || b.ID == 0 || b.DeviceCount != 1 {
		t.Fatalf("create board after upgrade: %+v err=%v", b, err)
	}
	if b.Hidden == nil || len(b.Hidden) != 0 || b.HiddenCount != 0 {
		t.Errorf("new board hidden = %#v count=%d, want empty non-nil", b.Hidden, b.HiddenCount)
	}
	// Reopen again: idempotent, board persisted, migration row single.
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 8`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 8 rows = %d err=%v", n, err)
	}
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 9`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 9 rows = %d err=%v", n, err)
	}
	persisted, err := st3.GetBoard(ctx, b.ID)
	if err != nil || persisted.Name != "升级后" || persisted.Positions[fmt.Sprintf("%d", dev.ID)].X != -10.5 {
		t.Errorf("persisted board = %+v err=%v", persisted, err)
	}
}

func TestMigration0009UpgradesV8DBWithData(t *testing.T) {
	// Build a database at schema version 8, seed boards with positions, then
	// rebuild topology_boards with the exact 0008 column list and drop the 0009
	// migration row to verify the in-place ALTER keeps existing board data and
	// defaults hidden to '[]'.
	path := filepath.Join(t.TempDir(), "v8.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pos := map[string]BoardPosition{"7": {X: -120.25, Y: 40}, "1": {X: 0, Y: 0}}
	b1, err := st.CreateBoard(ctx, Board{Name: "常用设备", Positions: pos})
	if err != nil {
		t.Fatal(err)
	}
	b2, err := st.CreateBoard(ctx, Board{Name: "空面板"})
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to v8: rebuild topology_boards without the 0009 hidden column.
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE topology_boards_v8 (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		positions TEXT NOT NULL DEFAULT '{}',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO topology_boards_v8 (id, name, positions, created_at, updated_at)
		SELECT id, name, positions, created_at, updated_at FROM topology_boards`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE topology_boards`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`ALTER TABLE topology_boards_v8 RENAME TO topology_boards`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 9`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v8 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 10 {
		t.Fatalf("schema version = %d, want 10", version)
	}
	// Existing boards survived with hidden defaulting to [].
	got, err := st2.GetBoard(ctx, b1.ID)
	if err != nil {
		t.Fatalf("get migrated board: %v", err)
	}
	if got.Name != "常用设备" || got.DeviceCount != 2 || got.Positions["7"].X != -120.25 || got.Positions["7"].Y != 40 {
		t.Errorf("migrated board = %+v", got)
	}
	if got.Hidden == nil || len(got.Hidden) != 0 || got.HiddenCount != 0 {
		t.Errorf("migrated hidden = %#v count=%d, want []", got.Hidden, got.HiddenCount)
	}
	got2, err := st2.GetBoard(ctx, b2.ID)
	if err != nil || got2.Hidden == nil || len(got2.Hidden) != 0 {
		t.Errorf("empty board after migrate = %+v err=%v", got2, err)
	}
	// Hidden can be written on the migrated board and cleared again.
	hide := []string{"7", "99"}
	upd, err := st2.UpdateBoard(ctx, b1.ID, BoardPatch{Hidden: &hide})
	if err != nil || len(upd.Hidden) != 2 || upd.Hidden[0] != "7" || upd.Hidden[1] != "99" || upd.HiddenCount != 2 {
		t.Fatalf("update hidden after migrate = %+v err=%v", upd, err)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen: migration 9 is idempotent and the hidden list persisted.
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 9`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 9 rows = %d err=%v", n, err)
	}
	persisted, err := st3.GetBoard(ctx, b1.ID)
	if err != nil || len(persisted.Hidden) != 2 || persisted.Hidden[1] != "99" || persisted.DeviceCount != 2 {
		t.Errorf("persisted board after reopen = %+v err=%v", persisted, err)
	}
}
