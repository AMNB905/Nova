package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"ammusic/internal/boot"
	"ammusic/internal/ops"
	"ammusic/internal/release"
	"golang.org/x/sys/windows"
)

func run(ctx context.Context, o options, reply *os.File) error {
	if reply != nil {
		for _, f := range []*os.File{os.Stdin, reply} {
			if typ, err := windows.GetFileType(windows.Handle(f.Fd())); err != nil || typ != windows.FILE_TYPE_PIPE {
				return errors.New("worker requires inherited launcher pipes")
			}
		}
		return serveChild(ctx, o, os.Stdin, reply)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("resolve launcher executable: %w", err)
	}
	root := filepath.Dir(exe)
	releaseLock, err := boot.LockInstallation(root)
	if err != nil {
		return err
	}
	defer releaseLock()
	if o.configPath == "" {
		o.configPath = os.Getenv("AMMUSIC_CONFIG")
	}
	if o.configPath != "" {
		o.configPath, err = filepath.Abs(o.configPath)
		if err != nil {
			return fmt.Errorf("resolve config: %w", err)
		}
	}
	cfg, err := o.load(filepath.Join(root, "config.json"))
	if err != nil {
		return err
	}
	deps, err := boot.StartServices(ctx, cfg.WindowsServices)
	if err != nil {
		return err
	}
	env, err := workerEnvironment(os.Environ())
	if err != nil {
		return err
	}
	m := cfg.Management
	for _, p := range []*string{&m.CertFile, &m.KeyFile, &m.ClientCAFile, &m.PublicKeyFile, &m.SigningKeyFile, &m.ReleaseDir} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(root, *p)
		}
	}
	dataDir := cfg.DataDir
	if dataDir != "" && !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(root, dataDir)
	}
	w := &processWorker{root: root, bootstrap: exe, options: o, env: env, grace: cfg.ShutdownGrace}
	slog.Info("ammusic launcher starting", "version", version, "root", root)
	return ops.Run(ctx, ops.Config{
		Root: root, Bootstrap: exe, Version: version, Address: m.Address,
		CertFile: m.CertFile, KeyFile: m.KeyFile, ClientCAFile: m.ClientCAFile,
		ReleaseURL: m.ReleaseURL, PublicKeyFile: m.PublicKeyFile,
		Token: m.Token, SigningKeyFile: m.SigningKeyFile, ReleaseDir: m.ReleaseDir,
		DataDir:          dataDir,
		Dependencies:     deps,
		DependencyStatus: boot.ServiceStatus(cfg.WindowsServices),
	}, w)
}

// Explicit environment paths retain their launch-directory meaning when the
// worker switches to its fixed working directory. Bare ffmpeg names use PATH.
func workerEnvironment(env []string) ([]string, error) {
	out := append([]string(nil), env...)
	for i, item := range out {
		name, val, found := strings.Cut(item, "=")
		if !found || val == "" || filepath.IsAbs(val) {
			continue
		}
		switch strings.ToUpper(name) {
		case "AM_FFMPEG":
			if !strings.ContainsAny(val, `/\:`) {
				continue
			}
		case "AMMUSIC_CONFIG", "AM_DATA_DIR", "AM_UPLOAD_DIR", "AM_LEGACY_ACCOUNTS_DIR", "XK_DATA_DIR", "QISHUI_CACHE_DIR", "QISHUI_COOKIE_FILE", "BD_CREDENTIALS_FILE", "BD_ADMIN_TOKEN_FILE", "AM_TLS_CERT", "AM_TLS_KEY":
		default:
			continue
		}
		abs, err := filepath.Abs(val)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", name, err)
		}
		out[i] = name + "=" + abs
	}
	return out, nil
}

func validateWorkerPath(root, bootstrap, executable, expected string) error {
	if !filepath.IsAbs(executable) || executable != filepath.Clean(executable) {
		return errors.New("worker executable must be a clean absolute path")
	}
	if strings.EqualFold(executable, bootstrap) {
		if expected != version {
			return fmt.Errorf("bootstrap version is %q, expected %q", version, expected)
		}
		return nil
	}
	if !release.ValidVersion(expected) ||
		!strings.EqualFold(executable, filepath.Join(root, ".ammusic", "versions", expected, "ammusic.exe")) {
		return errors.New("worker executable is outside the expected release directory")
	}
	return nil
}
