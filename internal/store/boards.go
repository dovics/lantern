package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// MaxBoards is the maximum number of custom topology boards allowed.
const MaxBoards = 20

// ErrBoardLimit is returned by CreateBoard when MaxBoards boards already exist.
var ErrBoardLimit = errors.New("store: board limit reached")

// BoardPosition is one node position on a board canvas. Coordinates are kept
// as float64 so JSON numbers round-trip without precision loss.
type BoardPosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Board is a user-defined topology board (custom canvas) with saved node
// positions keyed by device id string.
type Board struct {
	ID          int64                    `json:"id"`
	Name        string                   `json:"name"`
	Positions   map[string]BoardPosition `json:"positions"`
	DeviceCount int                      `json:"device_count"`
	CreatedAt   int64                    `json:"created_at"`
	UpdatedAt   int64                    `json:"updated_at"`
}

const boardColumns = `id, name, positions, created_at, updated_at`

// decodeBoardPositions parses the stored positions JSON. Invalid or empty
// values degrade to an empty map so a corrupted row never breaks the list.
func decodeBoardPositions(raw string) map[string]BoardPosition {
	out := map[string]BoardPosition{}
	if raw == "" || raw == "null" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]BoardPosition{}
	}
	// Drop NaN/Inf values defensively: they cannot be re-encoded as JSON.
	for k, p := range out {
		if math.IsNaN(p.X) || math.IsInf(p.X, 0) || math.IsNaN(p.Y) || math.IsInf(p.Y, 0) {
			delete(out, k)
		}
	}
	return out
}

// encodeBoardPositions serializes positions as a JSON object, never null.
func encodeBoardPositions(p map[string]BoardPosition) (string, error) {
	if p == nil {
		return "{}", nil
	}
	for k, pos := range p {
		if math.IsNaN(pos.X) || math.IsInf(pos.X, 0) || math.IsNaN(pos.Y) || math.IsInf(pos.Y, 0) {
			return "", fmt.Errorf("store: board position %q is not finite", k)
		}
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("store: encode board positions: %w", err)
	}
	return string(b), nil
}

func scanBoard(r rowScanner) (Board, error) {
	var (
		b      Board
		posRaw string
	)
	if err := r.Scan(&b.ID, &b.Name, &posRaw, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return Board{}, err
	}
	b.Positions = decodeBoardPositions(posRaw)
	b.DeviceCount = len(b.Positions)
	return b, nil
}

// ListBoards returns every board ordered by created_at, then id.
func (s *Store) ListBoards(ctx context.Context) ([]Board, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+boardColumns+` FROM topology_boards ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list boards: %w", err)
	}
	defer rows.Close()
	out := []Board{}
	for rows.Next() {
		b, err := scanBoard(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan board: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate boards: %w", err)
	}
	return out, nil
}

// GetBoard loads one board by id.
func (s *Store) GetBoard(ctx context.Context, id int64) (Board, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+boardColumns+` FROM topology_boards WHERE id = ?`, id)
	b, err := scanBoard(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Board{}, ErrNotFound
	}
	if err != nil {
		return Board{}, fmt.Errorf("store: get board: %w", err)
	}
	return b, nil
}

// CreateBoard inserts a board and returns it with its ID. A non-zero
// b.CreatedAt is kept as-is (used by tests); otherwise the current time is
// used. The MaxBoards limit is enforced atomically in the INSERT statement so
// concurrent creates cannot exceed it.
func (s *Store) CreateBoard(ctx context.Context, b Board) (Board, error) {
	now := b.CreatedAt
	if now == 0 {
		now = time.Now().Unix()
	}
	posRaw, err := encodeBoardPositions(b.Positions)
	if err != nil {
		return Board{}, err
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO topology_boards (name, positions, created_at, updated_at)
		 SELECT ?, ?, ?, ?
		 WHERE (SELECT COUNT(*) FROM topology_boards) < ?`,
		b.Name, posRaw, now, now, MaxBoards)
	if err != nil {
		return Board{}, fmt.Errorf("store: create board: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Board{}, fmt.Errorf("store: create board: %w", err)
	}
	if n == 0 {
		return Board{}, ErrBoardLimit
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Board{}, fmt.Errorf("store: create board: %w", err)
	}
	positions := decodeBoardPositions(posRaw)
	return Board{
		ID:          id,
		Name:        b.Name,
		Positions:   positions,
		DeviceCount: len(positions),
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

// BoardPatch carries optional updates for UpdateBoard. Nil fields are left
// unchanged; a non-nil Positions replaces the whole map (an empty map clears
// it).
type BoardPatch struct {
	Name      *string
	Positions *map[string]BoardPosition
}

// UpdateBoard applies a partial update to an existing board inside one
// transaction and returns the full updated board.
func (s *Store) UpdateBoard(ctx context.Context, id int64, p BoardPatch) (Board, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Board{}, fmt.Errorf("store: update board: begin: %w", err)
	}
	defer tx.Rollback()

	var (
		name      string
		posRaw    string
		createdAt int64
		updatedAt int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT name, positions, created_at, updated_at FROM topology_boards WHERE id = ?`, id).
		Scan(&name, &posRaw, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Board{}, ErrNotFound
	}
	if err != nil {
		return Board{}, fmt.Errorf("store: update board: load: %w", err)
	}
	if p.Name != nil {
		name = *p.Name
	}
	if p.Positions != nil {
		encoded, encErr := encodeBoardPositions(*p.Positions)
		if encErr != nil {
			return Board{}, encErr
		}
		posRaw = encoded
	}
	now := max(time.Now().Unix(), updatedAt)
	if _, err := tx.ExecContext(ctx,
		`UPDATE topology_boards SET name = ?, positions = ?, updated_at = ? WHERE id = ?`,
		name, posRaw, now, id); err != nil {
		return Board{}, fmt.Errorf("store: update board: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Board{}, fmt.Errorf("store: update board: commit: %w", err)
	}
	positions := decodeBoardPositions(posRaw)
	return Board{
		ID:          id,
		Name:        name,
		Positions:   positions,
		DeviceCount: len(positions),
		CreatedAt:   createdAt,
		UpdatedAt:   now,
	}, nil
}

// DeleteBoard removes a board; ErrNotFound is returned when it does not exist.
func (s *Store) DeleteBoard(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM topology_boards WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete board: %w", err)
	}
	return requireAffected(res, "board")
}
