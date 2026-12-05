package qs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
)

func TestManagedCookieOverridesDeploymentAndResetRestoresIt(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	legacy := filepath.Join(cfg.DataDir, "qishui-cookie.txt")
	if err := os.WriteFile(legacy, []byte("COOKIE: sessionid=offline-deployment; other=x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QISHUI_COOKIE_FILE", legacy)
	store := cookie.New(nil, filepath.Join(cfg.DataDir, "cookies"))
	c := newClient(&deps.Deps{Cfg: cfg, Cookies: store})
	if got := c.readCookie(); got != "sessionid=offline-deployment; other=x" {
		t.Fatalf("deployment cookie: %q", got)
	}
	if _, err := store.SaveDetailed(context.Background(), cookie.QS, "sessionid=offline-managed"); err != nil {
		t.Fatal(err)
	}
	if got := c.readCookie(); got != "sessionid=offline-managed" {
		t.Fatalf("managed cookie: %q", got)
	}
	if _, err := store.Reset(context.Background(), cookie.QS); err != nil {
		t.Fatal(err)
	}
	if got := c.readCookie(); got != "sessionid=offline-deployment; other=x" {
		t.Fatalf("reset fallback: %q", got)
	}
	if err := os.WriteFile(legacy, []byte("sessionid=offline-updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.readCookie(); got != "sessionid=offline-updated" {
		t.Fatalf("fallback did not reload: %q", got)
	}
}

func TestLegacyCookieRejectsSubstringAndReadsNetscapeHTTPOnly(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	legacy := filepath.Join(cfg.DataDir, "qishui-cookie.txt")
	t.Setenv("QISHUI_COOKIE_FILE", legacy)
	c := newClient(&deps.Deps{Cfg: cfg})
	if err := os.WriteFile(legacy, []byte("not_sessionid=offline"), 0o600); err != nil {
		t.Fatal(err)
	}
	if value, err := c.readLegacyCookie(); err == nil || value != "" {
		t.Fatal("substring-only session key accepted")
	}
	if err := os.WriteFile(legacy, []byte("# Netscape HTTP Cookie File\n#HttpOnly_.example.test\tTRUE\t/\tTRUE\t0\tsessionid\toffline=a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.readCookie(); got != "sessionid=offline=a" {
		t.Fatalf("Netscape cookie: %q", got)
	}
}
