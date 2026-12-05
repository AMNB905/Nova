package monitor

import (
	"testing"
	"time"
)

func TestSnapshotAggregatesRequestMetrics(t *testing.T) {
	m := New()
	record := func(method, path string, status int, latency time.Duration) {
		m.Begin()
		m.Observe(method, path, status, latency)
	}
	record("GET", "/qq/api/search.php", 200, 10*time.Millisecond)
	record("POST", "/qq/api/music.php", 404, 20*time.Millisecond)
	record("GET", "/System/api.php", 500, 50*time.Millisecond)

	snapshot := m.Snapshot()
	if snapshot.RequestCount != 3 || snapshot.ServerErrorCount != 1 || snapshot.InFlight != 0 {
		t.Fatalf("counts = requests:%d serverErrors:%d inFlight:%d", snapshot.RequestCount, snapshot.ServerErrorCount, snapshot.InFlight)
	}
	if snapshot.SampledRequestCount != 3 || snapshot.ClientErrorCount != 1 || snapshot.RecentServerErrors != 1 {
		t.Fatalf("recent counts = samples:%d client:%d server:%d", snapshot.SampledRequestCount, snapshot.ClientErrorCount, snapshot.RecentServerErrors)
	}
	if snapshot.P95LatencyMS != 50 {
		t.Fatalf("P95 = %.1f ms; want 50 ms", snapshot.P95LatencyMS)
	}
	if snapshot.ErrorRatePercent <= 0 || snapshot.ErrorsPerMinute <= 0 || snapshot.RequestsPerSecond <= 0 {
		t.Fatalf("request rate metrics missing: rate=%.2f/s errors=%.2f/min percent=%.2f", snapshot.RequestsPerSecond, snapshot.ErrorsPerMinute, snapshot.ErrorRatePercent)
	}
	if len(snapshot.Routes) != 3 {
		t.Fatalf("route aggregation count = %d, rows=%#v", len(snapshot.Routes), snapshot.Routes)
	}
	qqRequests := 0
	for _, route := range snapshot.Routes {
		if route.Route == "/qq" {
			qqRequests += route.Requests
		}
	}
	if qqRequests != 2 {
		t.Fatalf("/qq request total = %d; want 2", qqRequests)
	}
}

func TestSnapshotKeepsOnlyBoundedRecentSamples(t *testing.T) {
	m := New()
	for i := 0; i < maxRecentSamples+100; i++ {
		m.Begin()
		m.Observe("GET", "/qq/api/search.php?secret=not-stored", 200, time.Millisecond)
	}
	snapshot := m.Snapshot()
	if snapshot.RequestCount != maxRecentSamples+100 {
		t.Fatalf("total requests = %d; want %d", snapshot.RequestCount, maxRecentSamples+100)
	}
	if snapshot.SampledRequestCount > maxRecentSamples {
		t.Fatalf("sample count = %d; exceeds ring capacity %d", snapshot.SampledRequestCount, maxRecentSamples)
	}
	if len(snapshot.Routes) != 1 || snapshot.Routes[0].Route != "/qq" {
		t.Fatalf("route data leaked dynamic path: %#v", snapshot.Routes)
	}
}

func TestCPUPercentIgnoresBackToBackSamples(t *testing.T) {
	m := New()
	now := time.Now()
	m.cpuPercent(now)
	first := m.cpuPercent(now.Add(10 * time.Second))
	second := m.cpuPercent(now.Add(10*time.Second + 120*time.Millisecond))
	if first == nil {
		t.Fatalf("first windowed sample returned nil")
	}
	if second == nil || *second != *first {
		t.Fatalf("back-to-back sample = %v; want cached %v", second, first)
	}
}
