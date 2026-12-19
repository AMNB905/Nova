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

func TestSiteOverrideFromDataDir(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()
	h := a.Handler()

	browserReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", "text/html")
		return req
	}

	// 没有自定义文件时使用内嵌官网。
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, browserReq())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>Nova") {
		t.Fatalf("embedded root = %d; want embedded Nova site", rec.Code)
	}

	// 写入 data/site/index.html 后无需重启，下一次请求立即使用新页面。
	siteDir := filepath.Join(cfg.DataDir, "site")
	if err := os.MkdirAll(siteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	custom := []byte("<!DOCTYPE html><html><body>custom-site-v1</body></html>")
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), custom, 0o644); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, browserReq())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "custom-site-v1") {
		t.Fatalf("override root = %d body=%q; want custom site", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if !strings.Contains(rec.Body.String(), "custom-site-v1") {
		t.Fatalf("/index.html did not use override: %q", rec.Body.String())
	}

	// 再次替换文件同样立即生效。
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("<html><body>custom-site-v2</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, browserReq())
	if !strings.Contains(rec.Body.String(), "custom-site-v2") {
		t.Fatalf("second override not picked up: %q", rec.Body.String())
	}

	// 非浏览器请求仍返回服务信息 JSON。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), `"service":"AMmusic-backend"`) {
		t.Fatalf("client root changed: %q", rec.Body.String())
	}
}
