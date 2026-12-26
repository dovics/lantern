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
	// Roll back to v7 (drop 0008 artifacts and its migration row).
	if _, err := st.DB().Exec(`DROP TABLE topology_boards`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 8`); err != nil {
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
	if version != 8 {
		t.Fatalf("schema version = %d, want 8", version)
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
	persisted, err := st3.GetBoard(ctx, b.ID)
	if err != nil || persisted.Name != "升级后" || persisted.Positions[fmt.Sprintf("%d", dev.ID)].X != -10.5 {
		t.Errorf("persisted board = %+v err=%v", persisted, err)
	}
}
