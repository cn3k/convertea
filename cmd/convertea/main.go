// convertea: a tiny self-hosted file converter.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"convertea/internal/config"
	"convertea/internal/convert"
	"convertea/internal/jobs"
	"convertea/internal/server"
	"convertea/web"
)

func main() {
	cfg := config.Load()

	// ffmpeg does the heavy lifting. not fatal if it's missing (you can still
	// poke around the ui), but you'll want to know about it early
	required, optional := convert.MissingTools()
	if len(required) > 0 {
		slog.Warn("required tools not found in PATH, conversions will fail", "missing", required)
	}
	if len(optional) > 0 {
		slog.Warn("optional tools not found in PATH, those formats will fail", "missing", optional)
	}

	// ctrl+c / docker stop -> cancel ctx -> everything winds down
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mgr := jobs.NewManager(cfg)
	if err := mgr.Start(ctx); err != nil {
		slog.Error("could not start job manager", "err", err)
		os.Exit(1)
	}

	frontend, err := web.Dist()
	if err != nil {
		slog.Error("could not load embedded frontend", "err", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:    ":" + cfg.Port,
		Handler: server.New(cfg, mgr, frontend),
		// only a header timeout on purpose. read/write timeouts would cut off
		// big uploads and downloads on slow connections
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		slog.Info("converTea is up", "addr", srv.Addr, "data_dir", cfg.DataDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server died", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down...")

	// give in-flight requests a moment to finish
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("unclean shutdown", "err", err)
	}
}
