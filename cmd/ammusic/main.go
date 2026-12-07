package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"ammusic/internal/app"
	"ammusic/internal/config"
)

// version is set by the build script using -ldflags "-X main.version=...".
var version = "dev"

const workerArg = "--ammusic-worker"

type options struct{ configPath, addr string }

func main() {
	args := os.Args[1:]
	worker := runtime.GOOS == "windows" && len(args) > 0 && args[0] == workerArg
	var reply *os.File
	if worker {
		args = args[1:]
		reply, os.Stdout = os.Stdout, os.Stderr
	}
	var o options
	flag.StringVar(&o.configPath, "config", "", "path to config JSON")
	flag.StringVar(&o.addr, "addr", "", "listen address override")
	flag.CommandLine.Parse(args)
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected positional argument")
		os.Exit(2)
	}
	level := slog.LevelInfo
	if strings.EqualFold(os.Getenv("AM_LOG_LEVEL"), "debug") {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, o, reply); err != nil {
		slog.Error("ammusic stopped", "err", err)
		os.Exit(1)
	}
}

func (o options) load(defaultPath string) (*config.Config, error) {
	path := o.configPath
	if path == "" {
		path = os.Getenv("AMMUSIC_CONFIG")
	}
	cfg, err := config.LoadFile(path, defaultPath)
	if err == nil && o.addr != "" {
		cfg.Addr = o.addr
	}
	return cfg, err
}

// Serve and ServeTLS first call Accept after completing HTTP and TLS setup.
// Signal readiness there so a certificate or bind failure reaches the launcher.
type readyListener struct {
	net.Listener
	once  sync.Once
	ready func() error
	err   error
}

func (l *readyListener) Accept() (net.Conn, error) {
	l.once.Do(func() { l.err = l.ready() })
	if l.err != nil {
		return nil, l.err
	}
	return l.Listener.Accept()
}

func serve(ctx context.Context, cfg *config.Config, report func() error) error {
	slog.Info("ammusic starting", "version", version)
	if cfg.MemoryLimitMB > 0 {
		debug.SetMemoryLimit(int64(cfg.MemoryLimitMB) << 20)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a, err := app.New(ctx, cfg)
	if err != nil {
		return fmt.Errorf("initialize backend: %w", err)
	}
	defer a.Close()
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("bind backend: %w", err)
	}
	defer ln.Close()
	listener := &readyListener{Listener: ln, ready: func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		slog.Info("listening", "addr", ln.Addr().String())
		if report != nil {
			return report()
		}
		return nil
	}}
	srv := &http.Server{
		Handler: a.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 120 * time.Second,
		WriteTimeout: 180 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
	}
	stopped := make(chan error, 1)
	go func() {
		cert, key := os.Getenv("AM_TLS_CERT"), os.Getenv("AM_TLS_KEY")
		if cert != "" && key != "" {
			stopped <- srv.ServeTLS(listener, cert, key)
		} else {
			stopped <- srv.Serve(listener)
		}
	}()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, done := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer done()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
		return err
	}
	if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// The parent writes one byte after attaching the Windows job. EOF then means
// the parent has stopped or exited. There are no worker commands on this pipe.
func serveChild(parent context.Context, o options, input io.Reader, output io.Writer) error {
	var gate [1]byte
	if _, err := io.ReadFull(input, gate[:]); err != nil || gate[0] != 1 {
		return errors.New("worker requires launcher activation")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		_, _ = io.ReadFull(input, gate[:])
		cancel()
	}()
	cfg, err := o.load("config.json")
	if err != nil {
		return err
	}
	return serve(ctx, cfg, func() error {
		_, err := fmt.Fprintf(output, "AMMUSIC/1 %s\n", version)
		return err
	})
}
