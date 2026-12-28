package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// deviceLinkDBTimeout bounds the DB work of the link endpoints.
const deviceLinkDBTimeout = 5 * time.Second

// handleListDeviceLinks serves GET /api/device-links: every device_links row,
// active links and manual blocks alike.
func (s *Server) handleListDeviceLinks(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), deviceLinkDBTimeout)
	defer cancel()
	links, err := s.store.ListDeviceLinks(ctx)
	if err != nil {
		s.log.Error("list device links", "err", err)
		writeError(w, http.StatusInternalServerError, "读取设备关联失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": links, "count": len(links)})
}

// deviceLinkReq is the POST /api/device-links body. Fields are pointers so a
// missing field is distinguishable from 0.
type deviceLinkReq struct {
	LanDeviceID     *int64 `json:"lan_device_id"`
	TailnetDeviceID *int64 `json:"tailnet_device_id"`
	Action          string `json:"action"`
}

// handleCreateDeviceLink serves POST /api/device-links: manual link / unlink /
// auto override. The exact contract is documented in docs/device-links-notes.md.
func (s *Server) handleCreateDeviceLink(w http.ResponseWriter, r *http.Request) {
	var req deviceLinkReq
	if !decodeJSON(w, r, &req) {
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		writeError(w, http.StatusBadRequest, "action 必须是 link、unlink 或 auto")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), deviceLinkDBTimeout)
	defer cancel()
	switch action {
	case "link":
		s.handleDeviceLinkManual(ctx, w, req)
	case "unlink":
		s.handleDeviceUnlinkManual(ctx, w, req)
	case "auto":
		s.handleDeviceLinkAuto(ctx, w, req)
	default:
		writeError(w, http.StatusBadRequest, "action 必须是 link、unlink 或 auto")
	}
}

// loadLinkEndpoints validates the two ids: they must be positive, both
// devices must exist, the LAN side must be network=lan and non-gateway, the
// tailnet side network=tailnet. It writes the appropriate error response and
// returns ok=false on failure.
func (s *Server) loadLinkEndpoints(ctx context.Context, w http.ResponseWriter, req deviceLinkReq) (lan, tn scanner.Device, ok bool) {
	if req.LanDeviceID == nil || req.TailnetDeviceID == nil {
		writeError(w, http.StatusBadRequest, "lan_device_id 和 tailnet_device_id 均为必填正整数")
		return lan, tn, false
	}
	lanID, tnID := *req.LanDeviceID, *req.TailnetDeviceID
	if lanID <= 0 || tnID <= 0 {
		writeError(w, http.StatusBadRequest, "lan_device_id 和 tailnet_device_id 均为必填正整数")
		return lan, tn, false
	}
	if lanID == tnID {
		writeError(w, http.StatusBadRequest, "lan_device_id 与 tailnet_device_id 不能相同")
		return lan, tn, false
	}
	lan, err := s.store.GetDevice(ctx, lanID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "LAN 设备不存在")
			return lan, tn, false
		}
		s.log.Error("link: load lan device", "err", err)
		writeError(w, http.StatusInternalServerError, "读取设备失败")
		return lan, tn, false
	}
	tn, err = s.store.GetDevice(ctx, tnID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Tailscale 设备不存在")
			return lan, tn, false
		}
		s.log.Error("link: load tailnet device", "err", err)
		writeError(w, http.StatusInternalServerError, "读取设备失败")
		return lan, tn, false
	}
	if lan.IsSelf || tn.IsSelf {
		writeError(w, http.StatusBadRequest, "本机设备不支持手动修改关联")
		return lan, tn, false
	}
	if lan.Network != scanner.NetworkLAN {
		writeError(w, http.StatusBadRequest, "lan_device_id 必须是局域网设备")
		return lan, tn, false
	}
	if tn.Network != scanner.NetworkTailnet {
		writeError(w, http.StatusBadRequest, "tailnet_device_id 必须是 Tailscale 设备")
		return lan, tn, false
	}
	if lan.IsGateway {
		writeError(w, http.StatusBadRequest, "网关设备不允许关联 Tailscale 设备")
		return lan, tn, false
	}
	return lan, tn, true
}

func (s *Server) handleDeviceLinkManual(ctx context.Context, w http.ResponseWriter, req deviceLinkReq) {
	lan, tn, ok := s.loadLinkEndpoints(ctx, w, req)
	if !ok {
		return
	}
	link, changes, err := s.store.SetManualLink(ctx, lan.ID, tn.ID, "用户手动关联", time.Now().Unix())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "设备不存在")
			return
		}
		s.log.Error("set manual link", "err", err)
		writeError(w, http.StatusInternalServerError, "保存关联失败")
		return
	}
	s.broadcastLinkChanges(ctx, changes)
	writeJSON(w, http.StatusOK, map[string]any{"link": link})
}

func (s *Server) handleDeviceUnlinkManual(ctx context.Context, w http.ResponseWriter, req deviceLinkReq) {
	lan, tn, ok := s.loadLinkEndpoints(ctx, w, req)
	if !ok {
		return
	}
	block, changes, err := s.store.SetManualBlock(ctx, lan.ID, tn.ID, "用户手动解除关联", time.Now().Unix())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "设备不存在")
			return
		}
		s.log.Error("set manual block", "err", err)
		writeError(w, http.StatusInternalServerError, "解除关联失败")
		return
	}
	// Both endpoints always broadcast: the pair is now marked link_blocked
	// even when no active link was removed.
	_ = changes
	s.broadcastDeviceByID(ctx, lan.ID, "link_change")
	s.broadcastDeviceByID(ctx, tn.ID, "link_change")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "link": nil, "manual_blocked": true, "block": block,
	})
}

func (s *Server) handleDeviceLinkAuto(ctx context.Context, w http.ResponseWriter, req deviceLinkReq) {
	var lanID, tnID int64
	if req.LanDeviceID != nil {
		lanID = *req.LanDeviceID
	}
	if req.TailnetDeviceID != nil {
		tnID = *req.TailnetDeviceID
	}
	if lanID == 0 && tnID == 0 {
		writeError(w, http.StatusBadRequest, "auto 需要 lan_device_id 或 tailnet_device_id（至少一个）")
		return
	}
	if lanID < 0 || tnID < 0 {
		writeError(w, http.StatusBadRequest, "设备 id 必须是正整数")
		return
	}
	if lanID != 0 {
		d, err := s.store.GetDevice(ctx, lanID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "LAN 设备不存在")
				return
			}
			s.log.Error("link auto: load lan device", "err", err)
			writeError(w, http.StatusInternalServerError, "读取设备失败")
			return
		}
		if d.IsSelf {
			writeError(w, http.StatusBadRequest, "本机设备不支持手动修改关联")
			return
		}
	}
	if tnID != 0 {
		d, err := s.store.GetDevice(ctx, tnID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "Tailscale 设备不存在")
				return
			}
			s.log.Error("link auto: load tailnet device", "err", err)
			writeError(w, http.StatusInternalServerError, "读取设备失败")
			return
		}
		if d.IsSelf {
			writeError(w, http.StatusBadRequest, "本机设备不支持手动修改关联")
			return
		}
	}
	if s.monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "monitor 未运行，无法重算设备关联")
		return
	}
	var changes store.LinkChangeSet
	var err error
	if lanID != 0 && tnID != 0 {
		// Pair form: only clear overrides for the exact pair so other links of
		// the same devices keep their manual state.
		changes, err = s.store.ClearManualOverridesForPair(ctx, lanID, tnID)
	} else {
		changes, err = s.store.ClearManualOverrides(ctx, lanID, tnID)
	}
	if err != nil {
		s.log.Error("clear manual overrides", "err", err)
		writeError(w, http.StatusInternalServerError, "清除手动覆盖失败")
		return
	}
	s.broadcastLinkChanges(ctx, changes)
	if err := s.monitor.RecomputeLinks(ctx); err != nil {
		s.log.Error("recompute links", "err", err)
		writeError(w, http.StatusInternalServerError, "重算设备关联失败")
		return
	}
	// Return the (possibly new) active link for the requested device(s).
	var target int64
	if tnID != 0 {
		target = tnID
	} else {
		target = lanID
	}
	var out any
	if link, gerr := s.store.GetActiveLinkForDevice(ctx, target); gerr == nil {
		out = link
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "link": out})
}

// broadcastLinkChanges pushes device SSE events for every device touched by a
// store link change set, so the UI can refresh the affected rows.
func (s *Server) broadcastLinkChanges(ctx context.Context, changes store.LinkChangeSet) {
	for _, id := range changes.DeviceIDs() {
		s.broadcastDeviceByID(ctx, id, "link_change")
	}
}

// broadcastDeviceByID reloads a device (with its link view) and broadcasts a
// device SSE event with the given reason.
func (s *Server) broadcastDeviceByID(ctx context.Context, id int64, reason string) {
	if s.center == nil {
		return
	}
	d, err := s.store.GetDevice(ctx, id)
	if err != nil {
		return
	}
	payload := map[string]any{"id": d.ID, "online": d.Online, "device": d, "reason": reason}
	s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: payload, At: time.Now().Unix()})
}
