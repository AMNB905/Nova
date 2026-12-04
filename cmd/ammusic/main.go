package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"ammusic/internal/app"
	"ammusic/internal/config"
)

// version 由构建脚本通过 -ldflags "-X main.version=..." 注入，运行日志与 /system/health 可查。
var version = "dev"

func main() {
	var configPath, addr string
	flag.StringVar(&configPath, "config", "", "path to config JSON")
	flag.StringVar(&addr, "addr", "", "listen address override")
	flag.Parse()
	if configPath != "" {
		_ = os.Setenv("AMMUSIC_CONFIG", configPath)
	}
	level := slog.LevelInfo
	if strings.EqualFold(os.Getenv("AM_LOG_LEVEL"), "debug") {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
	slog.Info("ammusic starting", "version", version)

	cfg, err := config.Load()
	if err != nil {
		slog.Error("load config", "err", err)
		os.Exit(1)
	}
	if addr != "" {
		cfg.Addr = addr
	}
	if cfg.MemoryLimitMB > 0 {
		debug.SetMemoryLimit(int64(cfg.MemoryLimitMB) << 20)
		slog.Info("go memory limit enabled", "mb", cfg.MemoryLimitMB)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := app.New(ctx, cfg)
	if err != nil {
		slog.Error("init app", "err", err)
		os.Exit(1)
	}
	defer a.Close()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           a.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       120 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	go func() {
		slog.Info("listening", "addr", cfg.Addr)
		var err error
		if cert, key := os.Getenv("AM_TLS_CERT"), os.Getenv("AM_TLS_KEY"); cert != "" && key != "" {
			err = srv.ListenAndServeTLS(cert, key)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server", "err", err)
			cancel()
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sig:
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, done := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer done()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "err", err)
	}
}
