// Package api serves LANtern's HTTP API, SSE event stream and the embedded
// single-page frontend.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

// Server holds the dependencies of the HTTP layer.
type Server struct {
	store  *store.Store
	center *notify.Center
	log    *slog.Logger
	mux    *http.ServeMux
	start  time.Time
}

// Options configures a Server.
type Options struct {
	Store  *store.Store
	Center *notify.Center
	Logger *slog.Logger
	// StaticFS, when non-nil, serves embedded frontend assets (already rooted
	// at the dist directory) with SPA fallback to index.html.
	StaticFS staticFS
	// DemoSeedNotification, when true, pushes a demo notification over SSE
	// periodically so the UI event stream can be exercised without a scanner.
	DemoEvents bool
}

// New builds the HTTP handler tree.
func New(opts Options) (*Server, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("api: store is required")
	}
	if opts.Center == nil {
		opts.Center = notify.NewCenter(opts.Store)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &Server{
		store:  opts.Store,
		center: opts.Center,
		log:    opts.Logger,
		mux:    http.NewServeMux(),
		start:  time.Now(),
	}
	s.routes(opts.StaticFS)
	return s, nil
}

// Handler returns the root HTTP handler (wrapped with request logging).
func (s *Server) Handler() http.Handler {
	return s.logRequests(s.mux)
}

func (s *Server) routes(staticFS staticFS) {
	// --- API ---
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/devices", s.handleListDevices)
	s.mux.HandleFunc("POST /api/devices", s.handleCreateDevice)
	s.mux.HandleFunc("PATCH /api/devices/{id}", s.handleUpdateDevice)
	s.mux.HandleFunc("DELETE /api/devices/{id}", s.handleDeleteDevice)
	s.mux.HandleFunc("POST /api/devices/{id}/wol", s.handleWakeOnLAN)
	s.mux.HandleFunc("GET /api/devices/{id}/events", s.handleDeviceEvents)

	s.mux.HandleFunc("GET /api/port-mappings", s.handleListPortMappings)
	s.mux.HandleFunc("POST /api/port-mappings", s.handleCreatePortMapping)
	s.mux.HandleFunc("DELETE /api/port-mappings/{id}", s.handleDeletePortMapping)

	s.mux.HandleFunc("GET /api/notifications", s.handleListNotifications)
	s.mux.HandleFunc("POST /api/notifications/{id}/read", s.handleMarkNotificationRead)
	s.mux.HandleFunc("POST /api/notifications/read-all", s.handleMarkAllNotificationsRead)

	s.mux.HandleFunc("GET /api/settings", s.handleListSettings)
	s.mux.HandleFunc("PUT /api/settings/{key}", s.handleSetSetting)

	s.mux.HandleFunc("GET /api/events", s.handleSSE)

	// --- Frontend (SPA) ---
	if staticFS != nil {
		s.mux.Handle("/", spaHandler(staticFS))
	} else {
		s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
	}
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// SSE connections are long-lived; log at debug-ish level once closed.
		s.log.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

// Flush lets SSE work through the logging wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the underlying ResponseWriter to http.ResponseController.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// handleHealth reports process liveness and a few cheap stats.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	dbOK := true
	if err := s.store.DB().PingContext(ctx); err != nil {
		dbOK = false
	}
	status := http.StatusOK
	if !dbOK {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{
		"status":      map[bool]string{true: "ok", false: "degraded"}[dbOK],
		"service":     "lantern",
		"db":          map[bool]string{true: "ok", false: "error"}[dbOK],
		"uptime_sec":  int64(time.Since(s.start).Seconds()),
		"subscribers": s.center.SubscriberCount(),
		"time":        time.Now().Unix(),
	})
}

// handleSSE streams notification-center events to the browser.
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	events, cancel := s.center.Subscribe()
	defer cancel()

	// Tell the browser to wait 3s before reconnecting after a drop.
	fmt.Fprint(w, "retry: 3000\n\n")
	hello, _ := json.Marshal(map[string]any{"type": notify.EventHeartbeat, "at": time.Now().Unix()})
	fmt.Fprintf(w, "event: hello\ndata: %s\n\n", hello)
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			hb, _ := json.Marshal(map[string]any{"type": notify.EventHeartbeat, "at": time.Now().Unix()})
			fmt.Fprintf(w, "event: heartbeat\ndata: %s\n\n", hb)
			flusher.Flush()
		case ev, ok := <-events:
			if !ok {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				s.log.Warn("sse marshal event", "err", err)
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}
