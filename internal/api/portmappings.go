package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/dovics/lantern/internal/upnp"
)

// portMappingService returns the UPnP service, or nil when it is not wired
// (unit tests without UPnP, or LANTERN_UPNP_DISABLED=1). When nil, the
// endpoints fall back to the Phase 1 skeleton behaviour (local ledger only).
func (s *Server) portMappingService() *upnp.Service {
	return s.upnp
}

// handleListPortMappings serves GET /api/port-mappings: a live router
// enumeration merged with LANtern's ledger. Router failures degrade to the
// ledger cache with router.available=false and router.last_error set (HTTP 200).
func (s *Server) handleListPortMappings(w http.ResponseWriter, r *http.Request) {
	svc := s.portMappingService()
	if svc == nil {
		// Skeleton fallback: ledger rows only.
		mappings, err := s.store.ListPortMappings(r.Context())
		if err != nil {
			s.log.Error("list port mappings", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to list port mappings")
			return
		}
		writeJSON(w, http.StatusOK, upnp.ListResponse{
			Mappings: []upnp.PortMapping{}, Count: len(mappings),
			Router: upnp.RouterStatus{Available: false, Capacity: upnp.CapacityEstimate, LastError: "UPnP 服务未启用"},
		})
		return
	}
	resp, err := svc.List(r.Context())
	if err != nil {
		s.log.Error("list port mappings", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list port mappings")
		return
	}
	if resp.Mappings == nil {
		resp.Mappings = []upnp.PortMapping{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleSyncPortMappings serves POST /api/port-mappings/sync: force a fresh
// discovery + enumeration + reconciliation + public-IP check and return the
// latest list/status.
func (s *Server) handleSyncPortMappings(w http.ResponseWriter, r *http.Request) {
	svc := s.portMappingService()
	if svc == nil {
		writeError(w, http.StatusServiceUnavailable, "UPnP 服务未启用")
		return
	}
	resp, err := svc.Sync(r.Context())
	if err != nil {
		var re *upnp.RouterError
		if errors.As(err, &re) {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": re.Error(), "detail": re.Detail()})
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if resp.Mappings == nil {
		resp.Mappings = []upnp.PortMapping{}
	}
	writeJSON(w, http.StatusOK, resp)
}

type createPortMappingReq struct {
	DeviceID      *int64 `json:"device_id"`
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	LeaseDuration int    `json:"lease_duration"`
	Overwrite     bool   `json:"overwrite"`
}

// writeUPnPError maps service errors to HTTP status codes:
//   - validation       400
//   - conflict / not-owned / delete-rejected 409 with the existing mapping
//   - table full       409 (message: 映射表已满)
//   - not found        404
//   - router failure   502 with detail
func writeUPnPError(s *Server, w http.ResponseWriter, err error) {
	var ve *upnp.ValidationError
	if errors.As(err, &ve) {
		writeError(w, http.StatusBadRequest, ve.Msg)
		return
	}
	var ce *upnp.ConflictError
	if errors.As(err, &ce) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    ce.Error(),
			"code":     "conflict",
			"existing": ce.Existing,
		})
		return
	}
	var ne *upnp.NotOwnedError
	if errors.As(err, &ne) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    ne.Error(),
			"code":     "not_owned",
			"existing": ne.Existing,
		})
		return
	}
	var tna *upnp.TargetNotAllowedError
	if errors.As(err, &tna) {
		allowed := tna.AllowedIPs
		if allowed == nil {
			allowed = []string{}
		}
		body := map[string]any{
			"error":       tna.Error(),
			"code":        "target_not_allowed",
			"allowed_ips": allowed,
		}
		if tna.UPnPCode != 0 {
			body["upnp_code"] = tna.UPnPCode
		}
		writeJSON(w, http.StatusConflict, body)
		return
	}
	var dre *upnp.DeleteRejectedError
	if errors.As(err, &dre) {
		body := map[string]any{
			"error":    dre.Error(),
			"code":     "delete_rejected",
			"existing": dre.Existing,
		}
		if dre.UPnPCode != 0 {
			body["upnp_code"] = dre.UPnPCode
		}
		writeJSON(w, http.StatusConflict, body)
		return
	}
	if errors.Is(err, upnp.ErrTableFull) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": upnp.ErrTableFull.Error(),
			"code":  "table_full",
		})
		return
	}
	if errors.Is(err, upnp.ErrMappingNotFound) {
		writeError(w, http.StatusNotFound, "port mapping not found")
		return
	}
	var re *upnp.RouterError
	if errors.As(err, &re) {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":  re.Error(),
			"code":   "router_error",
			"detail": re.Detail(),
		})
		return
	}
	s.log.Error("upnp: unexpected error", "err", err)
	writeError(w, http.StatusInternalServerError, err.Error())
}

// handleCreatePortMapping serves POST /api/port-mappings.
func (s *Server) handleCreatePortMapping(w http.ResponseWriter, r *http.Request) {
	var req createPortMappingReq
	if !decodeJSON(w, r, &req) {
		return
	}
	svc := s.portMappingService()
	if svc == nil {
		writeError(w, http.StatusServiceUnavailable, "UPnP 服务未启用")
		return
	}
	pm, err := svc.Create(r.Context(), upnp.CreateRequest{
		DeviceID: req.DeviceID, Name: req.Name, Protocol: req.Protocol,
		ExternalPort: req.ExternalPort, InternalPort: req.InternalPort,
		InternalIP: req.InternalIP, LeaseDuration: req.LeaseDuration, Overwrite: req.Overwrite,
	})
	if err != nil {
		writeUPnPError(s, w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pm)
}

// handleDeletePortMapping serves DELETE /api/port-mappings/{id}.
//   - {id} is the mapping id from GET /api/port-mappings: positive = LANtern
//     ledger id; negative = synthesized non-owned id that decodes to
//     (protocol, external_port) on its own.
//   - Query parameters protocol & external_port select a router mapping
//     directly (id may be a placeholder like 0).
//   - force=true is required to delete a mapping LANtern does not own.
//
// Success (the entry is confirmed gone by re-enumeration): 204 No Content.
// When DeletePortMapping does not actually remove the entry (e.g. the home
// Huawei modem answers UPnP 714 for non-local internal clients), the response
// is 409 {"code":"delete_rejected","error":"...","existing":PortMapping}.
func (s *Server) handleDeletePortMapping(w http.ResponseWriter, r *http.Request) {
	rawID := r.PathValue("id")
	req := upnp.DeleteRequest{}
	if rawID != "" && rawID != "-" && rawID != "0" {
		id, perr := strconv.ParseInt(rawID, 10, 64)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid mapping id")
			return
		}
		req.ID = id
	}
	q := r.URL.Query()
	req.Protocol = strings.TrimSpace(q.Get("protocol"))
	if ep := strings.TrimSpace(q.Get("external_port")); ep != "" {
		n, perr := strconv.Atoi(ep)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid external_port")
			return
		}
		req.ExternalPort = n
	}
	req.Force = q.Get("force") == "true" || q.Get("force") == "1"

	svc := s.portMappingService()
	if svc == nil {
		// Skeleton fallback: local ledger delete by positive id only.
		if req.ID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid mapping id")
			return
		}
		if err := s.store.DeletePortMapping(r.Context(), req.ID); err != nil {
			writeError(w, http.StatusNotFound, "port mapping not found")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := svc.Delete(r.Context(), req); err != nil {
		writeUPnPError(s, w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRenewPortMapping serves POST /api/port-mappings/{id}/renew: re-apply
// an owned mapping immediately (resets its lease).
func (s *Server) handleRenewPortMapping(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid mapping id")
		return
	}
	svc := s.portMappingService()
	if svc == nil {
		writeError(w, http.StatusServiceUnavailable, "UPnP 服务未启用")
		return
	}
	pm, err := svc.Renew(r.Context(), id)
	if err != nil {
		writeUPnPError(s, w, err)
		return
	}
	writeJSON(w, http.StatusOK, pm)
}

// handleUPnPStatus serves GET /api/upnp/status.
func (s *Server) handleUPnPStatus(w http.ResponseWriter, r *http.Request) {
	svc := s.portMappingService()
	if svc == nil {
		writeJSON(w, http.StatusOK, upnp.SystemStatus{
			Available: false, Reason: "UPnP 服务未启用", CapacityEstimate: upnp.CapacityEstimate,
		})
		return
	}
	writeJSON(w, http.StatusOK, svc.Status())
}

// upnpStatusOrNil returns the UPnP summary for /api/system when wired.
func (s *Server) upnpStatusOrNil() *upnp.SystemStatus {
	svc := s.portMappingService()
	if svc == nil {
		return nil
	}
	st := svc.Status()
	return &st
}
