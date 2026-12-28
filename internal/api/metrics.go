package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/dovics/lantern/internal/metrics"
	"github.com/dovics/lantern/internal/store"
)

// handleListServices serves GET /api/services: the service catalog derived
// from stored device information (open ports, mDNS/SSDP labels, model,
// hostname, type, vendor, network). Optional filters: ?network=lan|tailnet,
// ?kind=web.
func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		s.log.Error("services: list devices", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	gatewayIP := ""
	if s.monitor != nil {
		gatewayIP = s.monitor.Interface().Gateway
	}
	all := metrics.DeriveServices(devices, gatewayIP)
	networkFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("network")))
	if networkFilter != "" && networkFilter != "lan" && networkFilter != "tailnet" {
		writeError(w, http.StatusBadRequest, "invalid network filter (use lan or tailnet)")
		return
	}
	kindFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))

	items := make([]metrics.ServiceItem, 0, len(all))
	byKind := map[string]int{}
	for _, it := range all {
		if networkFilter != "" && it.Network != networkFilter {
			continue
		}
		if kindFilter != "" && it.Kind != kindFilter {
			continue
		}
		items = append(items, it)
		byKind[it.Kind]++
	}
	var lastSeen int64
	for _, d := range devices {
		if d.LastSeen > lastSeen {
			lastSeen = d.LastSeen
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"services":        items,
		"count":           len(items),
		"by_kind":         byKind,
		"devices_scanned": len(devices),
		"updated_at":      lastSeen,
	})
}

// metricsService returns the metrics service or writes 503 when it is not
// wired (unit tests without metrics, or disabled builds).
func (s *Server) metricsService(w http.ResponseWriter) *metrics.Service {
	if s.metrics == nil {
		writeError(w, http.StatusServiceUnavailable, "metrics 服务未启用")
		return nil
	}
	return s.metrics
}

func (s *Server) handleHealthTargets(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	resp, err := svc.Health().Targets(r.Context())
	if err != nil {
		s.log.Error("health targets", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list health targets")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type setHealthTargetsReq struct {
	DeviceIDs []int64 `json:"device_ids"`
}

func (s *Server) handleSetHealthTargets(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	var req setHealthTargetsReq
	if !decodeJSON(w, r, &req) {
		return
	}
	ids, maxTargets, err := svc.Health().ValidateTargetSelection(r.Context(), req.DeviceIDs)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":       err.Error(),
			"max_targets": maxTargets,
		})
		return
	}
	resp, err := svc.Health().SetTargets(r.Context(), ids)
	if err != nil {
		s.log.Error("set health targets", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to update health targets")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleHealthCheck(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	if !svc.Health().TriggerCheck(r.Context()) {
		writeError(w, http.StatusServiceUnavailable, "metrics 服务正在停止")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

func (s *Server) handleHealthSeries(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	q := r.URL.Query()
	rangeName, _, ok := metrics.ParseRange(q.Get("range"), "6h", "1h", "6h", "24h", "7d")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid range (use 1h, 6h, 24h or 7d)")
		return
	}
	targetIP := strings.TrimSpace(q.Get("target_ip"))
	var deviceID *int64
	if raw := strings.TrimSpace(q.Get("device_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid device_id")
			return
		}
		if _, gerr := s.store.GetDevice(r.Context(), id); gerr != nil {
			if errors.Is(gerr, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "device not found")
				return
			}
			s.log.Error("health series device lookup", "err", gerr)
			writeError(w, http.StatusInternalServerError, "failed to load device")
			return
		}
		deviceID = &id
	}
	if targetIP == "" && deviceID == nil {
		writeError(w, http.StatusBadRequest, "target_ip or device_id is required")
		return
	}
	resp, err := svc.Health().Series(r.Context(), targetIP, deviceID, rangeName)
	if err != nil {
		s.log.Error("health series", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load health series")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleHealthSummary(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	rangeName, _, ok := metrics.ParseRange(r.URL.Query().Get("range"), "1h", "1h", "6h", "24h", "7d")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid range (use 1h, 6h, 24h or 7d)")
		return
	}
	resp, err := svc.Health().Summary(r.Context(), rangeName)
	if err != nil {
		s.log.Error("health summary", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load health summary")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDNSTest(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	resp := svc.DNS().Run(r.Context(), true)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDNS(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	rangeName, _, ok := metrics.ParseRange(r.URL.Query().Get("range"), "24h", "1h", "6h", "24h", "7d")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid range (use 1h, 6h, 24h or 7d)")
		return
	}
	resp, err := svc.DNS().Series(r.Context(), rangeName)
	if err != nil {
		s.log.Error("dns series", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load dns series")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSpeedTest(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	// Body is optional: empty body or {} = mode "both" (download + upload).
	// {"mode":"down"} = download only (legacy behavior). Unknown modes -> 400.
	mode := "both"
	var req struct {
		Mode string `json:"mode"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	if req.Mode != "" {
		m, ok := metrics.ParseSpeedMode(req.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "无效的 mode（可选 both 或 down）")
			return
		}
		mode = m
	}
	if err := svc.Speed().TriggerModeAsync(r.Context(), mode); err != nil {
		if errors.Is(err, metrics.ErrBusy) {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "busy", "error": "测速进行中"})
			return
		}
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "running": true})
}

func (s *Server) handleSpeed(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	rangeName, ok := metrics.SpeedRangeAllowed(r.URL.Query().Get("range"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid range (use 1d, 7d or 30d)")
		return
	}
	resp, err := svc.Speed().Series(r.Context(), rangeName)
	if err != nil {
		s.log.Error("speed series", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load speed series")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleIPv6(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	snap, err := svc.IPv6().Latest(r.Context())
	if err != nil {
		s.log.Error("ipv6 latest", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load ipv6 snapshot")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleIPv6Check(w http.ResponseWriter, r *http.Request) {
	svc := s.metricsService(w)
	if svc == nil {
		return
	}
	snap, err := svc.IPv6().Snapshot(r.Context(), true)
	if err != nil {
		s.log.Error("ipv6 check", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to collect ipv6 snapshot")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}
