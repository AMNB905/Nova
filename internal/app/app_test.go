package app

import (
	"context"
	"net/http"
	"net/http/httptest"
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
