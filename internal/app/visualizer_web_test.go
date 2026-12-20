package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeVisualizerWebStaticBundle(t *testing.T) {
	a, dataDir := newMVTestApp(t)
	root := filepath.Join(dataDir, "visualizer-web")
	files := map[string]string{
		"index.html":                "<html>visualizer</html>",
		"assets/main-abc.js":        "console.log('main')",
		"nova/manifest.json":        `{"name":"folia-visualizer-web"}`,
		"nova/packs/base-test.zip":  "zip-bytes",
		"nova/previews/classic.jpg": "jpeg-bytes",
	}
	for name, content := range files {
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	cases := []struct {
		path        string
		wantCode    int
		wantType    string
		wantCache   string
		wantContain string
	}{
		{"/visualizer-web/", 200, "text/html; charset=utf-8", "no-cache", "visualizer"},
		{"/visualizer-web/index.html", 200, "text/html; charset=utf-8", "no-cache", "visualizer"},
		{"/visualizer-web/assets/main-abc.js", 200, "text/javascript; charset=utf-8", "public, max-age=31536000, immutable", "console.log"},
		{"/visualizer-web/nova/manifest.json", 200, "application/json; charset=utf-8", "no-cache", "folia-visualizer-web"},
		{"/visualizer-web/nova/packs/base-test.zip", 200, "application/zip", "public, max-age=31536000, immutable", "zip-bytes"},
		{"/visualizer-web/nova/previews/classic.jpg", 200, "image/jpeg", "public, max-age=3600", "jpeg-bytes"},
		{"/visualizer-web/missing.js", 404, "", "", ""},
		{"/visualizer-web/assets/", 404, "", "", ""},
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
			t.Errorf("GET %s ACAO = %q; want *", tc.path, got)
		}
		if !strings.Contains(rec.Body.String(), tc.wantContain) {
			t.Errorf("GET %s body missing %q: %q", tc.path, tc.wantContain, rec.Body.String())
		}
	}
	redirect := httptest.NewRecorder()
	a.Handler().ServeHTTP(redirect, httptest.NewRequest(http.MethodGet, "/visualizer-web", nil))
	if redirect.Code != http.StatusPermanentRedirect {
		t.Fatalf("GET /visualizer-web = %d; want 308", redirect.Code)
	}
	for _, p := range []string{"/visualizer-web/../secret.txt", "/visualizer-web/..%2fsecret.txt", "/visualizer-web/%2e%2e/secret.txt"} {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if strings.Contains(rec.Body.String(), "top-secret") {
			t.Fatalf("GET %s leaked secret", p)
		}
	}
}
