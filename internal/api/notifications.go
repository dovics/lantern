package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/upnp"
)

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	items, unread, err := s.store.ListNotifications(r.Context(), 100)
	if err != nil {
		s.log.Error("list notifications", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list notifications")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"notifications": items,
		"unread":        unread,
	})
}

func (s *Server) handleMarkNotificationRead(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid notification id")
		return
	}
	if err := s.store.MarkNotificationRead(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "notification not found")
			return
		}
		s.log.Error("mark notification read", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to mark notification read")
		return
	}
	s.center.Broadcast(notify.Event{Type: notify.EventNotification, Payload: map[string]any{"read_id": id}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMarkAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.MarkAllNotificationsRead(r.Context())
	if err != nil {
		s.log.Error("mark all notifications read", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to mark notifications read")
		return
	}
	s.center.Broadcast(notify.Event{Type: notify.EventNotification, Payload: map[string]any{"read_all": n}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": n})
}

func (s *Server) handleListPortMappings(w http.ResponseWriter, r *http.Request) {
	mappings, err := s.store.ListPortMappings(r.Context())
	if err != nil {
		s.log.Error("list port mappings", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list port mappings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mappings": mappings,
		"count":    len(mappings),
	})
}

type createPortMappingReq struct {
	DeviceID      *int64 `json:"device_id"`
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	LeaseDuration int    `json:"lease_duration"`
}

func (s *Server) handleCreatePortMapping(w http.ResponseWriter, r *http.Request) {
	var req createPortMappingReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Protocol == "" {
		req.Protocol = "TCP"
	}
	if req.Protocol != "TCP" && req.Protocol != "UDP" {
		writeError(w, http.StatusBadRequest, "protocol must be TCP or UDP")
		return
	}
	if req.ExternalPort <= 0 || req.ExternalPort > 65535 || req.InternalPort <= 0 || req.InternalPort > 65535 {
		writeError(w, http.StatusBadRequest, "ports must be in 1..65535")
		return
	}
	if req.InternalIP == "" {
		writeError(w, http.StatusBadRequest, "internal_ip is required")
		return
	}
	m, err := s.store.UpsertPortMapping(r.Context(), upnp.PortMapping{
		DeviceID: req.DeviceID, Name: req.Name, Protocol: req.Protocol,
		ExternalPort: req.ExternalPort, InternalPort: req.InternalPort,
		InternalIP: req.InternalIP, Enabled: true, LeaseDuration: req.LeaseDuration,
		Source: "manual",
	})
	if err != nil {
		s.log.Error("create port mapping", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to save port mapping")
		return
	}
	_, _ = s.center.Notify(r.Context(), "upnp", "端口映射已保存（占位）",
		"映射 "+m.Protocol+" "+m.InternalIP+":"+strconv.Itoa(m.InternalPort)+" → 公网 "+strconv.Itoa(m.ExternalPort)+" 已记录；下发到 UPnP IGD 将在 Phase 1 实现。", req.DeviceID)
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handleDeletePortMapping(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid mapping id")
		return
	}
	if err := s.store.DeletePortMapping(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "port mapping not found")
			return
		}
		s.log.Error("delete port mapping", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to delete port mapping")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.ListSettings(r.Context())
	if err != nil {
		s.log.Error("list settings", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list settings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": settings})
}

type setSettingReq struct {
	Value string `json:"value"`
}

func (s *Server) handleSetSetting(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "empty setting key")
		return
	}
	var req setSettingReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.store.SetSetting(r.Context(), key, req.Value); err != nil {
		s.log.Error("set setting", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to save setting")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "value": req.Value})
}
