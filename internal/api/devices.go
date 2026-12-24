package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		s.log.Error("list devices", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices": devices,
		"count":   len(devices),
	})
}

// createDeviceReq is the body for POST /api/devices (used by tests/seeding
// and later by discovery integrations).
type createDeviceReq struct {
	MAC      string   `json:"mac"`
	IP       string   `json:"ip"`
	Hostname string   `json:"hostname"`
	Name     string   `json:"name"`
	Note     string   `json:"note"`
	Vendor   string   `json:"vendor"`
	Type     string   `json:"type"`
	Online   bool     `json:"online"`
	Gateway  bool     `json:"is_gateway"`
	Services []string `json:"services"`
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	var req createDeviceReq
	if !decodeJSON(w, r, &req) {
		return
	}
	req.MAC = strings.ToLower(strings.TrimSpace(req.MAC))
	if req.MAC == "" {
		writeError(w, http.StatusBadRequest, "mac is required")
		return
	}
	d, err := s.store.UpsertDevice(r.Context(), scanner.Device{
		MAC: req.MAC, IP: req.IP, Hostname: req.Hostname, Name: req.Name, Note: req.Note,
		Vendor: req.Vendor, Type: scanner.DeviceType(req.Type), Online: req.Online,
		IsGateway: req.Gateway, Services: req.Services,
	})
	if err != nil {
		s.log.Error("create device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to save device")
		return
	}
	s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: d})
	writeJSON(w, http.StatusCreated, d)
}

type updateDeviceReq struct {
	Name string `json:"name"`
	Note string `json:"note"`
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	var req updateDeviceReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.store.UpdateDeviceMeta(r.Context(), id, req.Name, req.Note); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("update device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to update device")
		return
	}
	devices, _ := s.store.ListDevices(r.Context())
	for _, d := range devices {
		if d.ID == id {
			s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: d})
			writeJSON(w, http.StatusOK, d)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	if err := s.store.DeleteDevice(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("delete device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to delete device")
		return
	}
	s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: map[string]any{"deleted_id": id}})
	w.WriteHeader(http.StatusNoContent)
}

// handleWakeOnLAN is a placeholder until Phase 1 wires the magic packet
// sender. It records the intent as an in-app notification.
func (s *Server) handleWakeOnLAN(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load devices")
		return
	}
	for _, d := range devices {
		if d.ID == id {
			_, _ = s.center.Notify(r.Context(), "system", "Wake-on-LAN（占位）",
				"已请求唤醒 "+d.DisplayName()+" ("+d.MAC+")；Magic Packet 将在 Phase 1 实现。", &d.ID)
			writeJSON(w, http.StatusAccepted, map[string]any{
				"ok": true, "placeholder": true, "mac": d.MAC,
			})
			return
		}
	}
	writeError(w, http.StatusNotFound, "device not found")
}

func (s *Server) handleDeviceEvents(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	limit := 100
	if q := r.URL.Query().Get("limit"); q != "" {
		if v, err := strconv.Atoi(q); err == nil {
			limit = v
		}
	}
	events, err := s.store.ListDeviceEvents(r.Context(), id, limit)
	if err != nil {
		s.log.Error("list device events", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list device events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "count": len(events)})
}

func pathID(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}
