package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ammusic/internal/config"
)

func newMVTestApp(t *testing.T) (*App, string) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	mvDir := filepath.Join(cfg.DataDir, "mv")
	files := map[string]string{
		"index.html":             "<!doctype html><html><body>gallery</body></html>",
		"player.html":            "<!doctype html><html><body>player</body></html>",
		"manifest.json":          `{"name":"lyric-mv","version":"2.0.0","effects":[]}`,
		"effects/tune.abc123.js": "export const tune = 1;",
		"previews/tune.jpg":      "jpeg-bytes",
	}
	for name, content := range files {
		target := filepath.Join(mvDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfg.DataDir, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	return a, cfg.DataDir
}

func TestServeMVStaticBundle(t *testing.T) {
	a, _ := newMVTestApp(t)

	cases := []struct {
		path        string
		wantCode    int
		wantType    string
		wantCache   string
		wantContain string
	}{
		{"/mv/", 200, "text/html; charset=utf-8", "no-cache", "gallery"},
		{"/mv/player.html", 200, "text/html; charset=utf-8", "no-cache", "player"},
		{"/mv/manifest.json", 200, "application/json; charset=utf-8", "no-cache", `"lyric-mv"`},
		{"/mv/effects/tune.abc123.js", 200, "text/javascript; charset=utf-8", "public, max-age=31536000, immutable", "export const tune"},
		{"/mv/previews/tune.jpg", 200, "image/jpeg", "public, max-age=3600", "jpeg-bytes"},
		{"/mv/missing.js", 404, "", "", ""},
		{"/mv/effects/", 404, "", "", ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.wantCode {
			t.Errorf("GET %s = %d body=%s; want %d", tc.path, rec.Code, rec.Body.String(), tc.wantCode)
			continue
		}
		if tc.wantCode != 200 {
			continue
		}
		if got := rec.Header().Get("Content-Type"); got != tc.wantType {
			t.Errorf("GET %s content-type = %q; want %q", tc.path, got, tc.wantType)
		}
		if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
			t.Errorf("GET %s cache-control = %q; want %q", tc.path, got, tc.wantCache)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("GET %s access-control-allow-origin = %q; want *", tc.path, got)
		}
		if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
			t.Errorf("GET %s cross-origin-resource-policy = %q; want cross-origin", tc.path, got)
		}
		if !strings.Contains(rec.Body.String(), tc.wantContain) {
			t.Errorf("GET %s body missing %q: %q", tc.path, tc.wantContain, rec.Body.String())
		}
	}

	// HEAD is allowed and carries no body.
	head := httptest.NewRecorder()
	a.Handler().ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/mv/manifest.json", nil))
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Fatalf("HEAD /mv/manifest.json = %d len=%d; want 200 empty body", head.Code, head.Body.Len())
	}

	// POST is rejected with Allow header.
	post := httptest.NewRecorder()
	a.Handler().ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/mv/manifest.json", nil))
	if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /mv/manifest.json = %d allow=%q; want 405 GET, HEAD", post.Code, post.Header().Get("Allow"))
	}

	// /mv redirects to /mv/.
	redirect := httptest.NewRecorder()
	a.Handler().ServeHTTP(redirect, httptest.NewRequest(http.MethodGet, "/mv", nil))
	if redirect.Code != http.StatusMovedPermanently || redirect.Header().Get("Location") != "/mv/" {
		t.Fatalf("GET /mv = %d location=%q; want 301 /mv/", redirect.Code, redirect.Header().Get("Location"))
	}
}

func TestServeMVRejectsTraversal(t *testing.T) {
	a, _ := newMVTestApp(t)
	for _, target := range []string{
		"/mv/../secret.txt",
		"/mv/../secret%2etxt",
		"/mv/..%2fsecret.txt",
		"/mv/%2e%2e/secret.txt",
		"/mv//etc/passwd",
		"/mv/effects/..%5c..%5csecret.txt",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		a.serveMV(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("serveMV(%s) = %d body=%q; want 404", target, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "top-secret") {
			t.Errorf("serveMV(%s) leaked secret content", target)
		}
	}
	if _, ok := cleanMVPath("../secret.txt"); ok {
		t.Error("cleanMVPath accepted traversal")
	}
	if _, ok := cleanMVPath(".hidden"); ok {
		t.Error("cleanMVPath accepted hidden file")
	}
	if _, ok := cleanMVPath("effects/a\\b.js"); ok {
		t.Error("cleanMVPath accepted backslash")
	}
}
