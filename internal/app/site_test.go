package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/config"
)

func TestRootServesWebsiteForBrowserAndJSONForClients(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()
	h := a.Handler()

	// 浏览器访问根路径：拿到官网 HTML。
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("browser root status = %d; want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("browser root Content-Type = %q; want text/html", ct)
	}
	if !strings.Contains(rec.Body.String(), "<title>Nova") {
		t.Fatal("browser root did not return the website index")
	}

	// 程序化调用（默认 Accept: */*）：仍拿到原有服务信息 JSON。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("client root status = %d; want 200", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"service":"AMmusic-backend"`) {
		t.Fatalf("client root body = %s; want service info JSON", body)
	}

	// /health 固定返回服务信息，不随 Accept 变化。
	req = httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":200`) {
		t.Fatalf("/health = %d %s; want 200 service info", rec.Code, rec.Body.String())
	}
}

func TestSiteAliases(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()
	h := a.Handler()

	for _, path := range []string{"/index.html", "/site/", "/site/index.html"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s = %d %q; want 200 text/html", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/site", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/" {
		t.Fatalf("/site = %d location=%q; want 301 /", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/site/other", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/site/other = %d; want 404", rec.Code)
	}

	// HEAD 请求返回同样的头，不带响应体。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/index.html", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /index.html = %d body=%d; want 200 empty", rec.Code, rec.Body.Len())
	}
}
