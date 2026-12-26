package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

// Custom topology board limits and validation rules. The contract is
// documented in docs/boards-notes.md.
const (
	MaxBoardPositions  = 500
	MaxBoardHidden     = 500
	MaxBoardNameRunes  = 40
	MaxBoardCoord      = 20000
	boardDBTimeout     = 5 * time.Second
	boardLayoutCreated = "created"
	boardLayoutUpdated = "updated"
	boardLayoutDeleted = "deleted"
)

// boardValidationError is a 400-worthy validation failure with a Chinese
// message safe to return to the client.
type boardValidationError struct{ Msg string }

func (e *boardValidationError) Error() string { return e.Msg }

func boardInvalid(format string, args ...any) error {
	return &boardValidationError{Msg: fmt.Sprintf(format, args...)}
}

// boardFields is the raw JSON object accepted by POST/PUT. Fields are kept as
// RawMessage so presence (absent vs null vs wrong type) can be distinguished
// and every validation error is reported in Chinese.
type boardFields struct {
	Name      json.RawMessage `json:"name"`
	Positions json.RawMessage `json:"positions"`
	Hidden    json.RawMessage `json:"hidden"`
}

// decodeBoardFields decodes a request body JSON object. It returns nil when
// the body is not a valid object (after writing a 400 response).
func decodeBoardFields(w http.ResponseWriter, r *http.Request) (*boardFields, bool) {
	var raw map[string]json.RawMessage
	if !decodeJSON(w, r, &raw) {
		return nil, false
	}
	if raw == nil {
		writeError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return nil, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求体解析失败")
		return nil, false
	}
	var f boardFields
	if err := json.Unmarshal(b, &f); err != nil {
		writeError(w, http.StatusBadRequest, "请求体解析失败")
		return nil, false
	}
	return &f, true
}

// parseBoardName trims and validates a board name (1–40 characters).
func parseBoardName(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "", boardInvalid("name 不能为空（需 1–%d 个字符）", MaxBoardNameRunes)
	}
	var name string
	if err := json.Unmarshal(trimmed, &name); err != nil {
		return "", &boardValidationError{Msg: "name 必须是字符串"}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", boardInvalid("name 不能为空（需 1–%d 个字符）", MaxBoardNameRunes)
	}
	if n := utf8.RuneCountInString(name); n > MaxBoardNameRunes {
		return "", boardInvalid("name 过长（最多 %d 个字符，当前 %d 个）", MaxBoardNameRunes, n)
	}
	return name, nil
}

// validBoardDeviceKey reports whether key is a canonical positive decimal
// device id string (no sign, no leading zeros, fits int64).
func validBoardDeviceKey(key string) bool {
	return store.ValidBoardDeviceKey(key)
}

// parseBoardHidden validates a hidden device list: a JSON array of canonical
// positive decimal device id strings, deduplicated in first-seen order, at
// most MaxBoardHidden entries. Unknown device ids are kept as-is.
func parseBoardHidden(raw json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, &boardValidationError{Msg: "hidden 必须是设备 id 字符串数组"}
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, &boardValidationError{Msg: "hidden 必须是设备 id 字符串数组"}
	}
	if len(items) > MaxBoardHidden {
		return nil, boardInvalid("hidden 最多 %d 项（当前 %d 项）", MaxBoardHidden, len(items))
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		var id string
		if trimmedItem := bytes.TrimSpace(item); len(trimmedItem) == 0 || trimmedItem[0] != '"' ||
			json.Unmarshal(trimmedItem, &id) != nil {
			return nil, &boardValidationError{Msg: "hidden 的每一项必须是设备 id 字符串"}
		}
		if !validBoardDeviceKey(id) {
			return nil, boardInvalid("hidden 中的设备 id 必须是正整数设备 id 字符串（收到 %q）", id)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

// parseBoardCoord parses one finite numeric coordinate with |v| ≤ 20000.
func parseBoardCoord(id, axis string, raw json.RawMessage) (float64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0, boardInvalid(`positions[%s] 缺少 %s（需 {"x":number,"y":number}）`, id, axis)
	}
	var num float64
	if err := json.Unmarshal(trimmed, &num); err != nil {
		// Strings, booleans, objects, arrays, null and overflowing numbers
		// (e.g. 1e999) all fail here; NaN/Inf are not valid JSON in the first
		// place.
		return 0, boardInvalid("positions[%s].%s 必须是有限数字", id, axis)
	}
	if math.IsNaN(num) || math.IsInf(num, 0) {
		return 0, boardInvalid("positions[%s].%s 必须是有限数字", id, axis)
	}
	if math.Abs(num) > MaxBoardCoord {
		return 0, boardInvalid("positions[%s].%s 超出范围（|%s| ≤ %d）", id, axis, axis, MaxBoardCoord)
	}
	return num, nil
}

// parseBoardPositions validates a positions object: keys are positive decimal
// device id strings, values are {"x":number,"y":number} with finite
// coordinates bounded by MaxBoardCoord. At most MaxBoardPositions entries.
// Unknown device ids are kept as-is (the frontend filters them).
func parseBoardPositions(raw json.RawMessage) (map[string]store.BoardPosition, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, &boardValidationError{Msg: "positions 必须是 JSON 对象（键为设备 id，值为 {\"x\":number,\"y\":number}）"}
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, &boardValidationError{Msg: "positions 必须是 JSON 对象（键为设备 id，值为 {\"x\":number,\"y\":number}）"}
	}
	if len(entries) > MaxBoardPositions {
		return nil, boardInvalid("positions 最多 %d 项（当前 %d 项）", MaxBoardPositions, len(entries))
	}
	out := make(map[string]store.BoardPosition, len(entries))
	for id, val := range entries {
		if !validBoardDeviceKey(id) {
			return nil, boardInvalid(`positions 的键必须是正整数设备 id 字符串（收到 %q）`, id)
		}
		point, err := parseBoardPoint(id, val)
		if err != nil {
			return nil, err
		}
		out[id] = point
	}
	return out, nil
}

// parseBoardPoint validates one {"x":number,"y":number} position object.
// Missing or non-numeric coordinates and unknown fields are rejected.
func parseBoardPoint(id string, raw json.RawMessage) (store.BoardPosition, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return store.BoardPosition{}, boardInvalid(`positions[%s] 必须是 {"x":number,"y":number} 对象`, id)
	}
	var pt struct {
		X json.RawMessage `json:"x"`
		Y json.RawMessage `json:"y"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&pt); err != nil {
		return store.BoardPosition{}, boardInvalid(`positions[%s] 格式非法（仅支持 x、y 两个数字字段）`, id)
	}
	x, err := parseBoardCoord(id, "x", pt.X)
	if err != nil {
		return store.BoardPosition{}, err
	}
	y, err := parseBoardCoord(id, "y", pt.Y)
	if err != nil {
		return store.BoardPosition{}, err
	}
	return store.BoardPosition{X: x, Y: y}, nil
}

// boardWriteError maps store errors from board mutations to HTTP errors.
func (s *Server) boardWriteError(w http.ResponseWriter, err error, action string) {
	var ve *boardValidationError
	switch {
	case errors.As(err, &ve):
		writeError(w, http.StatusBadRequest, ve.Msg)
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "面板不存在")
	case errors.Is(err, store.ErrBoardLimit):
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": fmt.Sprintf("面板数量已达上限（最多 %d 个）", store.MaxBoards), "max": store.MaxBoards,
		})
	default:
		s.log.Error(action, "err", err)
		writeError(w, http.StatusInternalServerError, "面板操作失败")
	}
}

// broadcastLayout notifies SSE subscribers (other tabs) that a board changed.
func (s *Server) broadcastLayout(boardID int64, action string) {
	if s.center == nil {
		return
	}
	s.center.Broadcast(notify.Event{
		Type:    notify.EventLayout,
		Payload: map[string]any{"board_id": boardID, "action": action},
	})
}

// handleListBoards serves GET /api/topology/boards.
func (s *Server) handleListBoards(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), boardDBTimeout)
	defer cancel()
	boards, err := s.store.ListBoards(ctx)
	if err != nil {
		s.log.Error("list boards", "err", err)
		writeError(w, http.StatusInternalServerError, "读取面板列表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"boards": boards, "count": len(boards)})
}

// handleGetBoard serves GET /api/topology/boards/{id}.
func (s *Server) handleGetBoard(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的面板 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), boardDBTimeout)
	defer cancel()
	board, err := s.store.GetBoard(ctx, id)
	if err != nil {
		s.boardWriteError(w, err, "get board")
		return
	}
	writeJSON(w, http.StatusOK, board)
}

// handleCreateBoard serves POST /api/topology/boards.
func (s *Server) handleCreateBoard(w http.ResponseWriter, r *http.Request) {
	fields, ok := decodeBoardFields(w, r)
	if !ok {
		return
	}
	name, err := parseBoardName(fields.Name)
	if err != nil {
		s.boardWriteError(w, err, "create board")
		return
	}
	positions := map[string]store.BoardPosition{}
	if raw := bytes.TrimSpace(fields.Positions); len(raw) > 0 && string(raw) != "null" {
		positions, err = parseBoardPositions(raw)
		if err != nil {
			s.boardWriteError(w, err, "create board")
			return
		}
	}
	hidden := []string{}
	if rawHidden := bytes.TrimSpace(fields.Hidden); len(rawHidden) > 0 && string(rawHidden) != "null" {
		hidden, err = parseBoardHidden(rawHidden)
		if err != nil {
			s.boardWriteError(w, err, "create board")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), boardDBTimeout)
	defer cancel()
	board, err := s.store.CreateBoard(ctx, store.Board{Name: name, Positions: positions, Hidden: hidden})
	if err != nil {
		s.boardWriteError(w, err, "create board")
		return
	}
	s.broadcastLayout(board.ID, boardLayoutCreated)
	writeJSON(w, http.StatusCreated, board)
}

// handleUpdateBoard serves PUT /api/topology/boards/{id} (partial update:
// absent fields stay unchanged; a present positions object replaces the whole
// map, {} clears it; a present hidden array replaces the whole list, []
// clears it).
func (s *Server) handleUpdateBoard(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的面板 id")
		return
	}
	fields, ok := decodeBoardFields(w, r)
	if !ok {
		return
	}
	patch := store.BoardPatch{}
	if rawName := bytes.TrimSpace(fields.Name); len(rawName) > 0 && string(rawName) != "null" {
		name, verr := parseBoardName(fields.Name)
		if verr != nil {
			s.boardWriteError(w, verr, "update board")
			return
		}
		patch.Name = &name
	}
	if rawPositions := bytes.TrimSpace(fields.Positions); len(rawPositions) > 0 && string(rawPositions) != "null" {
		positions, verr := parseBoardPositions(fields.Positions)
		if verr != nil {
			s.boardWriteError(w, verr, "update board")
			return
		}
		patch.Positions = &positions
	}
	if rawHidden := bytes.TrimSpace(fields.Hidden); len(rawHidden) > 0 && string(rawHidden) != "null" {
		hidden, verr := parseBoardHidden(rawHidden)
		if verr != nil {
			s.boardWriteError(w, verr, "update board")
			return
		}
		patch.Hidden = &hidden
	}
	ctx, cancel := context.WithTimeout(r.Context(), boardDBTimeout)
	defer cancel()
	board, err := s.store.UpdateBoard(ctx, id, patch)
	if err != nil {
		s.boardWriteError(w, err, "update board")
		return
	}
	s.broadcastLayout(board.ID, boardLayoutUpdated)
	writeJSON(w, http.StatusOK, board)
}

// handleDeleteBoard serves DELETE /api/topology/boards/{id}.
func (s *Server) handleDeleteBoard(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的面板 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), boardDBTimeout)
	defer cancel()
	if err := s.store.DeleteBoard(ctx, id); err != nil {
		s.boardWriteError(w, err, "delete board")
		return
	}
	s.broadcastLayout(id, boardLayoutDeleted)
	w.WriteHeader(http.StatusNoContent)
}
