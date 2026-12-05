package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ammusic/internal/config"
)

func TestHandlerRejectsRequestsAboveConfiguredConcurrency(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.MaxConcurrentRequests = 1
	cfg.MaxConcurrentUploads = 1
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()

	// Simulate a busy worker without starting a listener or making any upstream
	// calls; the request should be rejected immediately with Retry-After.
	a.requests <- struct{}{}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body=%s; want 503", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("overload response is missing Retry-After")
	}
	snapshot := a.metrics.Snapshot()
	if snapshot.RequestCount != 1 || snapshot.ServerErrorCount != 1 || snapshot.InFlight != 0 {
		t.Fatalf("overload metrics = %#v", snapshot)
	}
}

func TestPerformanceActionIsNotIncludedInRequestSamples(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()

	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/System/api.php?action=performance", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d; want 401", rec.Code)
	}
	if got := a.metrics.Snapshot().RequestCount; got != 0 {
		t.Fatalf("performance read was counted as business traffic: %d", got)
	}
}

func TestServeDownloadServesApkWithContentLength(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "dl"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := []byte("apk-bytes-for-test")
	if err := os.WriteFile(filepath.Join(dir, "dl", "Nova-1.0.0.apk"), body, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	rec := httptest.NewRecorder()
	ok := serveDownload(rec, httptest.NewRequest(http.MethodGet, "/dl/Nova-1.0.0.apk", nil), dir)
	if !ok {
		t.Fatalf("serveDownload returned false, body=%s", rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", rec.Code)
	}
	if got := rec.Body.Len(); got != len(body) {
		t.Fatalf("body length = %d; want %d", got, len(body))
	}
	if got := rec.Header().Get("Content-Type"); got != "application/vnd.android.package-archive" {
		t.Fatalf("content-type = %q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "18" {
		t.Fatalf("content-length = %q; want 18", got)
	}
}

func TestServeDownloadSupportsRange(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "dl"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dl", "Nova-1.0.0.apk"), []byte("0123456789"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/dl/Nova-1.0.0.apk", nil)
	req.Header.Set("Range", "bytes=4-6")
	rec := httptest.NewRecorder()
	if !serveDownload(rec, req, dir) {
		t.Fatal("serveDownload returned false for a range request")
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d; want 206", rec.Code)
	}
	if got := rec.Body.String(); got != "456" {
		t.Fatalf("range body = %q; want 456", got)
	}
}

func TestServeDownloadRejectsNonApkAndTraversal(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "dl"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cases := []string{"/dl/", "/dl/secret.txt", "/dl/../secret.txt", "/dl/a/b.apk"}
	for _, p := range cases {
		rec := httptest.NewRecorder()
		if serveDownload(rec, httptest.NewRequest(http.MethodGet, p, nil), dir) {
			t.Fatalf("%s should not be served", p)
		}
	}
}
