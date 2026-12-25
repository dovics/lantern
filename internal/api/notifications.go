package api

import (
	"errors"
	"net/http"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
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
