package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// deviceMergeDBTimeout bounds the DB work of the merge endpoints.
const deviceMergeDBTimeout = 5 * time.Second

// handleListDeviceMerges serves GET /api/device-merges: every device_merges
// row, active merges and manual blocks alike.
func (s *Server) handleListDeviceMerges(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), deviceMergeDBTimeout)
	defer cancel()
	merges, err := s.store.ListDeviceMerges(ctx)
	if err != nil {
		s.log.Error("list device merges", "err", err)
		writeError(w, http.StatusInternalServerError, "读取设备合并失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"merges": merges, "count": len(merges)})
}

// deviceMergeReq is the POST /api/device-merges body. Fields are pointers so a
// missing field is distinguishable from 0.
type deviceMergeReq struct {
	PrimaryDeviceID *int64 `json:"primary_device_id"`
	MergedDeviceID  *int64 `json:"merged_device_id"`
	Action          string `json:"action"`
}

// handleCreateDeviceMerge serves POST /api/device-merges: manual merge /
// split / auto override. The exact contract is documented in
// docs/device-merge-notes.md.
func (s *Server) handleCreateDeviceMerge(w http.ResponseWriter, r *http.Request) {
	var req deviceMergeReq
	if !decodeJSON(w, r, &req) {
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "link":
		ctx, cancel := context.WithTimeout(r.Context(), deviceMergeDBTimeout)
		defer cancel()
		s.handleDeviceMergeManual(ctx, w, req)
	case "unlink":
		ctx, cancel := context.WithTimeout(r.Context(), deviceMergeDBTimeout)
		defer cancel()
		s.handleDeviceMergeUnlinkManual(ctx, w, req)
	case "auto":
		ctx, cancel := context.WithTimeout(r.Context(), deviceMergeDBTimeout)
		defer cancel()
		s.handleDeviceMergeAuto(ctx, w, req)
	default:
		writeError(w, http.StatusBadRequest, "action 必须是 link、unlink 或 auto")
	}
}

// loadMergeEndpoints validates the two ids: positive, distinct, both existing,
// both network=lan, neither a gateway. It writes the error response and
// returns ok=false on failure.
func (s *Server) loadMergeEndpoints(ctx context.Context, w http.ResponseWriter, req deviceMergeReq) (primary, merged scanner.Device, ok bool) {
	if req.PrimaryDeviceID == nil || req.MergedDeviceID == nil {
		writeError(w, http.StatusBadRequest, "primary_device_id 和 merged_device_id 均为必填正整数")
		return primary, merged, false
	}
	primaryID, mergedID := *req.PrimaryDeviceID, *req.MergedDeviceID
	if primaryID <= 0 || mergedID <= 0 {
		writeError(w, http.StatusBadRequest, "primary_device_id 和 merged_device_id 均为必填正整数")
		return primary, merged, false
	}
	if primaryID == mergedID {
		writeError(w, http.StatusBadRequest, "primary_device_id 与 merged_device_id 不能相同")
		return primary, merged, false
	}
	primary, err := s.store.GetDevice(ctx, primaryID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "主设备不存在")
			return primary, merged, false
		}
		s.log.Error("merge: load primary device", "err", err)
		writeError(w, http.StatusInternalServerError, "读取设备失败")
		return primary, merged, false
	}
	merged, err = s.store.GetDevice(ctx, mergedID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "被合并设备不存在")
			return primary, merged, false
		}
		s.log.Error("merge: load merged device", "err", err)
		writeError(w, http.StatusInternalServerError, "读取设备失败")
		return primary, merged, false
	}
	if primary.Network != scanner.NetworkLAN {
		writeError(w, http.StatusBadRequest, "primary_device_id 必须是局域网设备")
		return primary, merged, false
	}
	if merged.Network != scanner.NetworkLAN {
		writeError(w, http.StatusBadRequest, "merged_device_id 必须是局域网设备")
		return primary, merged, false
	}
	if primary.IsSelf || merged.IsSelf {
		writeError(w, http.StatusBadRequest, "本机设备不支持合并操作")
		return primary, merged, false
	}
	if primary.IsGateway || merged.IsGateway {
		writeError(w, http.StatusBadRequest, "网关设备不允许参与设备合并")
		return primary, merged, false
	}
	return primary, merged, true
}

func (s *Server) handleDeviceMergeManual(ctx context.Context, w http.ResponseWriter, req deviceMergeReq) {
	primary, merged, ok := s.loadMergeEndpoints(ctx, w, req)
	if !ok {
		return
	}
	m, changes, err := s.store.SetManualMerge(ctx, primary.ID, merged.ID, "用户手动合并", time.Now().Unix())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "设备不存在")
			return
		}
		s.log.Error("set manual merge", "err", err)
		writeError(w, http.StatusInternalServerError, "保存合并失败")
		return
	}
	s.broadcastMergeChanges(ctx, changes)
	writeJSON(w, http.StatusOK, map[string]any{"merge": m})
}

func (s *Server) handleDeviceMergeUnlinkManual(ctx context.Context, w http.ResponseWriter, req deviceMergeReq) {
	primary, merged, ok := s.loadMergeEndpoints(ctx, w, req)
	if !ok {
		return
	}
	block, changes, err := s.store.SetManualMergeBlock(ctx, primary.ID, merged.ID, "用户手动拆分", time.Now().Unix())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "设备不存在")
			return
		}
		s.log.Error("set manual merge block", "err", err)
		writeError(w, http.StatusInternalServerError, "拆分设备失败")
		return
	}
	_ = changes
	// Both endpoints always broadcast: the pair is now marked merge_blocked
	// even when no active merge was removed.
	s.broadcastDeviceByID(ctx, primary.ID, "merge_change")
	s.broadcastDeviceByID(ctx, merged.ID, "merge_change")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "merge": nil, "manual_blocked": true, "block": block,
	})
}

func (s *Server) handleDeviceMergeAuto(ctx context.Context, w http.ResponseWriter, req deviceMergeReq) {
	var primaryID, mergedID int64
	if req.PrimaryDeviceID != nil {
		primaryID = *req.PrimaryDeviceID
	}
	if req.MergedDeviceID != nil {
		mergedID = *req.MergedDeviceID
	}
	if primaryID == 0 && mergedID == 0 {
		writeError(w, http.StatusBadRequest, "auto 需要 primary_device_id 或 merged_device_id（至少一个）")
		return
	}
	if primaryID < 0 || mergedID < 0 {
		writeError(w, http.StatusBadRequest, "设备 id 必须是正整数")
		return
	}
	if primaryID == mergedID && primaryID != 0 {
		writeError(w, http.StatusBadRequest, "primary_device_id 与 merged_device_id 不能相同")
		return
	}
	if primaryID != 0 {
		d, err := s.store.GetDevice(ctx, primaryID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "主设备不存在")
				return
			}
			s.log.Error("merge auto: load primary device", "err", err)
			writeError(w, http.StatusInternalServerError, "读取设备失败")
			return
		}
		if d.IsSelf {
			writeError(w, http.StatusBadRequest, "本机设备不支持合并操作")
			return
		}
	}
	if mergedID != 0 {
		d, err := s.store.GetDevice(ctx, mergedID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "被合并设备不存在")
				return
			}
			s.log.Error("merge auto: load merged device", "err", err)
			writeError(w, http.StatusInternalServerError, "读取设备失败")
			return
		}
		if d.IsSelf {
			writeError(w, http.StatusBadRequest, "本机设备不支持合并操作")
			return
		}
	}
	if s.monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "monitor 未运行，无法重算设备合并")
		return
	}
	var changes store.MergeChangeSet
	var err error
	if primaryID != 0 && mergedID != 0 {
		// Pair form: only clear overrides for the exact pair so other manual
		// state of the same devices survives.
		changes, err = s.store.ClearManualMergeOverridesForPair(ctx, primaryID, mergedID)
	} else {
		id := primaryID
		if id == 0 {
			id = mergedID
		}
		changes, err = s.store.ClearManualMergeOverrides(ctx, id, 0)
	}
	if err != nil {
		s.log.Error("clear manual merge overrides", "err", err)
		writeError(w, http.StatusInternalServerError, "清除手动覆盖失败")
		return
	}
	s.broadcastMergeChanges(ctx, changes)
	if err := s.monitor.RecomputeMerges(ctx); err != nil {
		s.log.Error("recompute merges", "err", err)
		writeError(w, http.StatusInternalServerError, "重算设备合并失败")
		return
	}
	// Return the (possibly new) active merge for the requested device(s).
	target := mergedID
	if target == 0 {
		target = primaryID
	}
	var out any
	if m, gerr := s.store.GetActiveMergeForDevice(ctx, target); gerr == nil {
		out = m
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "merge": out})
}

// broadcastMergeChanges pushes device SSE events (reason "merge_change") for
// every device touched by a store merge change set.
func (s *Server) broadcastMergeChanges(ctx context.Context, changes store.MergeChangeSet) {
	for _, id := range changes.DeviceIDs() {
		s.broadcastDeviceByID(ctx, id, "merge_change")
	}
}
