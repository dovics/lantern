package api

import (
	"net/http"
	"time"

	"github.com/dovics/lantern/internal/monitor"
)

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// handleScan triggers an asynchronous discovery scan (POST /api/scan). It
// returns 202 Accepted with the scan id and current status.
func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if s.monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "scanner not running")
		return
	}
	id, accepted := s.monitor.TriggerScan()
	st := s.monitor.ScanStatus()
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": accepted,
		"scan_id":  id,
		"status":   st,
	})
}

// handleScanStatus reports the current/last scan state.
func (s *Server) handleScanStatus(w http.ResponseWriter, r *http.Request) {
	if s.monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "scanner not running")
		return
	}
	st := s.monitor.ScanStatus()
	// Keep the shape flat (ScanStatus fields at top level) and also expose
	// nested "status" so both client styles work.
	writeJSON(w, http.StatusOK, map[string]any{
		"running":                   st.Running,
		"scan_id":                   st.ScanID,
		"phase":                     st.Phase,
		"trigger":                   st.Trigger,
		"started_at":                st.StartedAt,
		"finished_at":               st.FinishedAt,
		"last_scan_at":              st.LastScanAt,
		"last_duration_ms":          st.LastDurationMS,
		"last_found":                st.LastFound,
		"last_new":                  st.LastNew,
		"last_error":                st.LastError,
		"next_probe_at":             st.NextProbeAt,
		"probe_interval_sec":        st.ProbeIntervalSec,
		"scan_interval_sec":         st.ScanIntervalSec,
		"next_scan_at":              st.NextScanAt,
		"fast_probe_interval_sec":   st.FastProbeIntervalSec,
		"recent_offline_window_sec": st.RecentOfflineWindowSec,
		"fast_probe_enabled":        st.FastProbeEnabled,
		"status":                    st,
	})
}

var _ = monitor.ScanStatus{}
