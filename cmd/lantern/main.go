// Command lantern is the LANtern backend: a single static binary that serves
// the HTTP API, the SSE event stream and the embedded web frontend.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dovics/lantern/internal/api"
	"github.com/dovics/lantern/internal/config"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("lantern exited with error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	logger.Info("starting lantern", "addr", cfg.Addr, "db", cfg.DBPath)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	// Demo seed: only when explicitly requested (local dev / screenshots).
	if os.Getenv("LANTERN_SEED_DEMO") == "1" {
		if err := st.SeedDemoDevices(context.Background()); err != nil {
			logger.Warn("seed demo devices failed", "err", err)
		} else {
			logger.Info("demo devices seeded (if table was empty)")
		}
	}

	center := notify.NewCenter(st)

	// Embedded frontend. It may be only a placeholder when built without
	// running the web build first; the SPA handler reports that clearly.
	staticFS, err := web.DistFS()
	if err != nil {
		logger.Warn("embedded frontend unavailable", "err", err)
	}

	srv, err := api.New(api.Options{
		Store:    st,
		Center:   center,
		Logger:   logger,
		StaticFS: staticFS,
	})
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Demo event ticker: pushes an in-app notification periodically so the
	// SSE stream / notification bell can be exercised before real scanners
	// exist. Disabled by default; enable with LANTERN_DEMO_EVENTS=1.
	stopDemo := startDemoEvents(logger, center, os.Getenv("LANTERN_DEMO_EVENTS") == "1")
	defer stopDemo()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http listen: %w", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	logger.Info("lantern stopped")
	return nil
}

// startDemoEvents periodically emits a demo notification. Returns a stop func.
func startDemoEvents(logger *slog.Logger, center *notify.Center, enabled bool) func() {
	if !enabled {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := center.Notify(ctx, "info", "演示事件",
					"这是一条示例通知，用于验证 SSE 推送与通知中心。", nil); err != nil && ctx.Err() == nil {
					logger.Warn("demo notification failed", "err", err)
				}
			}
		}
	}()
	return cancel
}
