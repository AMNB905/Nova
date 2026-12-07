package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigPathAndAddressOverrides(t *testing.T) {
	launch, install := t.TempDir(), t.TempDir()
	t.Chdir(launch)
	t.Setenv("AMMUSIC_CONFIG", "")
	t.Setenv("AM_ADDR", "")
	defaultPath := filepath.Join(install, "config.json")
	for path, content := range map[string]string{
		defaultPath:   `{"addr":"install-default"}`,
		"config.json": `{"addr":"launch-default"}`,
		"env.json":    `{"addr":"env-file"}`,
		"flag.json":   `{"addr":"flag-file"}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, envPath, envAddr string
		o                      options
		want                   string
	}{
		{"install config", "", "", options{}, "install-default"},
		{"console config", "", "", options{configPath: "config.json"}, "launch-default"},
		{"relative environment path", "env.json", "", options{}, "env-file"},
		{"relative flag path", "missing.json", "", options{configPath: "flag.json"}, "flag-file"},
		{"environment address", "env.json", "env-addr", options{}, "env-addr"},
		{"flag address", "env.json", "env-addr", options{addr: "flag-addr"}, "flag-addr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AMMUSIC_CONFIG", tc.envPath)
			t.Setenv("AM_ADDR", tc.envAddr)
			cfg, err := tc.o.load(defaultPath)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Addr != tc.want {
				t.Fatalf("address %q, want %q", cfg.Addr, tc.want)
			}
		})
	}
	if _, err := (options{configPath: "missing.json"}).load(defaultPath); err == nil {
		t.Fatal("missing explicit config was ignored")
	}
	if _, err := (options{}).load(filepath.Join(install, "absent.json")); err != nil {
		t.Fatalf("missing default config: %v", err)
	}
}
