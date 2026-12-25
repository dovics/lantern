package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/security"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/webhook"
)

func (s *Server) securityService(w http.ResponseWriter) *security.Service {
	if s.security == nil {
		writeError(w, http.StatusServiceUnavailable, "security 服务未启用")
		return nil
	}
	return s.security
}

func (s *Server) webhookService(w http.ResponseWriter) *webhook.Service {
	if s.webhooks == nil {
		writeError(w, http.StatusServiceUnavailable, "webhook 服务未启用")
		return nil
	}
	return s.webhooks
}

// parseSecurityRange parses range ∈ 1h|6h|24h|7d|30d (empty uses def).
func parseSecurityRange(raw, def string) (time.Duration, bool) {
	r := strings.ToLower(strings.TrimSpace(raw))
	if r == "" {
		r = def
	}
	switch r {
	case "1h":
		return time.Hour, true
	case "6h":
		return 6 * time.Hour, true
	case "24h":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	case "30d":
		return 30 * 24 * time.Hour, true
	}
	return 0, false
}

// handleSecurityEvents serves GET /api/security/events.
func (s *Server) handleSecurityEvents(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	q := r.URL.Query()
	rangeDur, ok := parseSecurityRange(q.Get("range"), "24h")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid range (use 1h, 6h, 24h, 7d or 30d)")
		return
	}
	limit := 100
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = n
	}
	if limit > 500 {
		limit = 500
	}
	kind := strings.TrimSpace(q.Get("kind"))
	severity := strings.ToLower(strings.TrimSpace(q.Get("severity")))
	switch severity {
	case "", "info", "low", "medium", "high":
	default:
		writeError(w, http.StatusBadRequest, "invalid severity (use info, low, medium or high)")
		return
	}
	resp, err := svc.Events(r.Context(), rangeDur, kind, severity, limit)
	if err != nil {
		s.log.Error("security events", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list security events")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleSecurityStatus serves GET /api/security/status.
func (s *Server) handleSecurityStatus(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	st, err := svc.Status(r.Context())
	if err != nil {
		s.log.Error("security status", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to compute security status")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleSecurityGatewayAccept serves POST /api/security/gateway/accept.
func (s *Server) handleSecurityGatewayAccept(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	st, err := svc.AcceptGateway(r.Context())
	if err != nil {
		s.log.Error("security accept gateway", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to accept gateway MAC")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleSecurityEventAck serves POST /api/security/events/{id}/ack.
func (s *Server) handleSecurityEventAck(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid event id")
		return
	}
	if err := svc.AckEvent(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "security event not found")
			return
		}
		s.log.Error("security ack event", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to ack security event")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// handleSecurityAckAll serves POST /api/security/ack-all.
func (s *Server) handleSecurityAckAll(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	n, err := svc.AckAll(r.Context())
	if err != nil {
		s.log.Error("security ack all", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to ack security events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": n})
}

// handleSecurityExposure serves GET /api/security/exposure (latest snapshot,
// running a check when none exists yet).
func (s *Server) handleSecurityExposure(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	snap, err := svc.Exposure(r.Context())
	if err != nil {
		s.log.Error("security exposure", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load exposure snapshot")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

// handleSecurityExposureCheck serves POST /api/security/exposure/check: runs a
// fresh check synchronously (bounded to ~10s; UPnP enumeration + /proc parse,
// no internet access unless LANTERN_EXPOSURE_PROBE_URL is configured).
func (s *Server) handleSecurityExposureCheck(w http.ResponseWriter, r *http.Request) {
	svc := s.securityService(w)
	if svc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	snap, err := svc.CheckExposure(ctx)
	if err != nil {
		s.log.Error("security exposure check", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to run exposure check")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

// --- webhooks ---

// handleListWebhooks serves GET /api/webhooks.
func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	svc := s.webhookService(w)
	if svc == nil {
		return
	}
	hooks, err := svc.List(r.Context())
	if err != nil {
		s.log.Error("list webhooks", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list webhooks")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"webhooks": hooks, "count": len(hooks), "available": true,
	})
}

type createWebhookReq struct {
	Name    string   `json:"name"`
	URL     string   `json:"url"`
	Secret  string   `json:"secret"`
	Events  []string `json:"events"`
	Enabled *bool    `json:"enabled"`
}

// handleCreateWebhook serves POST /api/webhooks.
func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	svc := s.webhookService(w)
	if svc == nil {
		return
	}
	var req createWebhookReq
	if !decodeJSON(w, r, &req) {
		return
	}
	view, err := svc.Create(r.Context(), webhook.CreateInput{
		Name: req.Name, URL: req.URL, Secret: req.Secret, Events: req.Events, Enabled: req.Enabled,
	})
	if err != nil {
		var ve *webhook.ValidationError
		switch {
		case errors.As(err, &ve):
			writeError(w, http.StatusBadRequest, ve.Msg)
		case errors.Is(err, webhook.ErrLimitReached):
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "webhook 数量已达上限（最多 20 个）", "max": webhook.MaxWebhooks,
			})
		default:
			s.log.Error("create webhook", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to create webhook")
		}
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

type updateWebhookReq struct {
	Name    *string   `json:"name"`
	URL     *string   `json:"url"`
	Secret  *string   `json:"secret"`
	Events  *[]string `json:"events"`
	Enabled *bool     `json:"enabled"`
}

// handleUpdateWebhook serves PUT /api/webhooks/{id} (partial update; absent
// secret leaves it unchanged, empty string clears it).
func (s *Server) handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	svc := s.webhookService(w)
	if svc == nil {
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	var req updateWebhookReq
	if !decodeJSON(w, r, &req) {
		return
	}
	view, err := svc.Update(r.Context(), id, webhook.Patch{
		Name: req.Name, URL: req.URL, Secret: req.Secret, Events: req.Events, Enabled: req.Enabled,
	})
	if err != nil {
		var ve *webhook.ValidationError
		switch {
		case errors.As(err, &ve):
			writeError(w, http.StatusBadRequest, ve.Msg)
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "webhook not found")
		default:
			s.log.Error("update webhook", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to update webhook")
		}
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// handleDeleteWebhook serves DELETE /api/webhooks/{id}.
func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	svc := s.webhookService(w)
	if svc == nil {
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	if err := svc.Delete(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "webhook not found")
			return
		}
		s.log.Error("delete webhook", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to delete webhook")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTestWebhook serves POST /api/webhooks/{id}/test.
func (s *Server) handleTestWebhook(w http.ResponseWriter, r *http.Request) {
	svc := s.webhookService(w)
	if svc == nil {
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	res, err := svc.Test(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "webhook not found")
			return
		}
		s.log.Error("test webhook", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to test webhook")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleWebhookEvents serves GET /api/webhooks/events.
func (s *Server) handleWebhookEvents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"events": webhook.Catalog()})
}

// handleWebhookDeliveries serves GET /api/webhooks/{id}/deliveries.
func (s *Server) handleWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	svc := s.webhookService(w)
	if svc == nil {
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, perr := strconv.Atoi(raw); perr == nil && n > 0 {
			limit = n
		}
	}
	items, err := svc.Deliveries(r.Context(), id, limit)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "webhook not found")
			return
		}
		s.log.Error("webhook deliveries", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list webhook deliveries")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": items, "count": len(items)})
}
