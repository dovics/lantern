package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/store"
)

// rescanReq is the optional POST /api/services/rescan request body. Every
// field may be omitted.
type rescanReq struct {
	DeviceID *int64 `json:"device_id"`
	Scope    string `json:"scope"`
	Mode     string `json:"mode"`
	Ports    string `json:"ports"`
}

// handleServicesRescan triggers an on-demand, manual port rescan
// (POST /api/services/rescan). It returns 202 Accepted with the scan summary;
// progress and results stream over SSE as "service_scan" events plus "device"
// events with reason "ports".
func (s *Server) handleServicesRescan(w http.ResponseWriter, r *http.Request) {
	if s.monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "scanner not running")
		return
	}
	var req rescanReq
	if r.Body != nil {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		if len(body) > 0 && string(body) != "null" {
			if err := json.Unmarshal(body, &req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
				return
			}
		}
	}
	if req.DeviceID != nil && *req.DeviceID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid device_id")
		return
	}
	if req.Mode == "full" && req.Ports != "" {
		writeError(w, http.StatusBadRequest, monitor.ErrRescanFullNoPorts.Error())
		return
	}
	// Validate the explicit device_id before acquiring the rescan slot so the
	// API returns 404 for unknown devices (the monitor re-checks too).
	if req.DeviceID != nil {
		if _, err := s.store.GetDevice(r.Context(), *req.DeviceID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "device not found")
				return
			}
			s.log.Error("rescan: load device", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to load device")
			return
		}
	}
	resp, err := s.monitor.StartRescan(r.Context(), monitor.RescanRequest{
		DeviceID: req.DeviceID, Scope: req.Scope, Mode: req.Mode, Ports: req.Ports,
	})
	if err != nil {
		switch {
		case errors.Is(err, monitor.ErrRescanRunning):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "device not found")
		case errors.Is(err, monitor.ErrRescanInvalidScope),
			errors.Is(err, monitor.ErrRescanInvalidMode),
			errors.Is(err, monitor.ErrRescanFullSingleLAN),
			errors.Is(err, monitor.ErrRescanFullLANOnly),
			errors.Is(err, monitor.ErrRescanFullNoPorts),
			errors.Is(err, monitor.ErrRescanNoTargetDevice):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			s.log.Error("rescan start", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to start rescan")
		}
		return
	}
	writeJSON(w, http.StatusAccepted, resp)
}
