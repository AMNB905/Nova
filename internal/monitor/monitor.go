package monitor

import (
	"math"
	"runtime"
	rmetrics "runtime/metrics"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	shardCount       = 16
	samplesPerShard  = 256
	maxRecentSamples = shardCount * samplesPerShard
	recentWindow     = 5 * time.Minute
	cpuMetricName    = "/cpu/classes/total:cpu-seconds"
)

type requestSample struct {
	at      time.Time
	method  string
	route   string
	status  int
	latency time.Duration
}

type sampleShard struct {
	mu      sync.Mutex
	samples [samplesPerShard]requestSample
	next    int
}

// Monitor is a bounded, process-local view of HTTP work. It stores only route
// groups and a rolling sample window, never raw URLs, query strings, or bodies.
type Monitor struct {
	startedAt time.Time
	requests  atomic.Uint64
	serverErr atomic.Uint64
	inFlight  atomic.Int64
	nextShard atomic.Uint64
	shards    [shardCount]sampleShard

	cpuMu      sync.Mutex
	cpuAt      time.Time
	cpuSeconds float64
}

type MemoryStats struct {
	HeapAllocMB  float64 `json:"heapAllocMb"`
	HeapInuseMB  float64 `json:"heapInuseMb"`
	HeapSysMB    float64 `json:"heapSysMb"`
	SysMB        float64 `json:"sysMb"`
	TotalAllocMB float64 `json:"totalAllocMb"`
	NumGC        uint32  `json:"numGc"`
	Goroutines   int     `json:"goroutines"`
}

type RouteStat struct {
	Method           string  `json:"method"`
	Route            string  `json:"route"`
	Requests         int     `json:"requests"`
	ClientErrors     int     `json:"clientErrors"`
	ServerErrors     int     `json:"serverErrors"`
	AverageLatencyMS float64 `json:"averageLatencyMs"`
	P95LatencyMS     float64 `json:"p95LatencyMs"`
}

type Snapshot struct {
	StartedAt           string      `json:"startedAt"`
	UptimeSeconds       int64       `json:"uptimeSeconds"`
	RequestCount        uint64      `json:"requestCount"`
	ServerErrorCount    uint64      `json:"serverErrorCount"`
	InFlight            int64       `json:"inFlight"`
	SampledRequestCount int         `json:"sampledRequestCount"`
	ClientErrorCount    int         `json:"clientErrorCount"`
	RecentServerErrors  int         `json:"recentServerErrors"`
	AverageLatencyMS    float64     `json:"averageLatencyMs"`
	P50LatencyMS        float64     `json:"p50LatencyMs"`
	P95LatencyMS        float64     `json:"p95LatencyMs"`
	P99LatencyMS        float64     `json:"p99LatencyMs"`
	CPUPercent          *float64    `json:"cpuPercent"`
	Memory              MemoryStats `json:"memory"`
	Routes              []RouteStat `json:"routes"`
}

type routeAggregate struct {
	method       string
	route        string
	requests     int
	clientErrors int
	serverErrors int
	latencyTotal time.Duration
	latencies    []time.Duration
}

func New() *Monitor {
	return &Monitor{startedAt: time.Now()}
}

func (m *Monitor) Begin() {
	if m != nil {
		m.inFlight.Add(1)
	}
}

// Observe completes one measured request. Call Begin immediately before the
// handler starts so snapshots can report the number of active requests.
func (m *Monitor) Observe(method, path string, status int, latency time.Duration) {
	if m == nil {
		return
	}
	m.inFlight.Add(-1)
	m.requests.Add(1)
	if status >= 500 {
		m.serverErr.Add(1)
	}
	if latency < 0 {
		latency = 0
	}
	sample := requestSample{
		at:      time.Now(),
		method:  methodGroup(method),
		route:   routeGroup(path),
		status:  status,
		latency: latency,
	}
	index := int(m.nextShard.Add(1) % shardCount)
	shard := &m.shards[index]
	shard.mu.Lock()
	shard.samples[shard.next] = sample
	shard.next = (shard.next + 1) % samplesPerShard
	shard.mu.Unlock()
}

func (m *Monitor) Snapshot() Snapshot {
	now := time.Now()
	var samples []requestSample
	if m != nil {
		samples = make([]requestSample, 0, maxRecentSamples)
		cutoff := now.Add(-recentWindow)
		for i := range m.shards {
			shard := &m.shards[i]
			shard.mu.Lock()
			for _, sample := range shard.samples {
				if !sample.at.IsZero() && !sample.at.Before(cutoff) {
					samples = append(samples, sample)
				}
			}
			shard.mu.Unlock()
		}
	}

	latencies := make([]time.Duration, 0, len(samples))
	routes := make(map[string]*routeAggregate)
	var clientErrors, serverErrors int
	for _, sample := range samples {
		latencies = append(latencies, sample.latency)
		key := sample.method + " " + sample.route
		agg := routes[key]
		if agg == nil {
			agg = &routeAggregate{method: sample.method, route: sample.route, latencies: make([]time.Duration, 0, 8)}
			routes[key] = agg
		}
		agg.requests++
		agg.latencyTotal += sample.latency
		agg.latencies = append(agg.latencies, sample.latency)
		if sample.status >= 500 {
			agg.serverErrors++
			serverErrors++
		} else if sample.status >= 400 {
			agg.clientErrors++
			clientErrors++
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })

	memory := runtime.MemStats{}
	runtime.ReadMemStats(&memory)
	out := Snapshot{
		SampledRequestCount: len(samples),
		ClientErrorCount:    clientErrors,
		RecentServerErrors:  serverErrors,
		Memory: MemoryStats{
			HeapAllocMB:  bytesToMB(memory.HeapAlloc),
			HeapInuseMB:  bytesToMB(memory.HeapInuse),
			HeapSysMB:    bytesToMB(memory.HeapSys),
			SysMB:        bytesToMB(memory.Sys),
			TotalAllocMB: bytesToMB(memory.TotalAlloc),
			NumGC:        memory.NumGC,
			Goroutines:   runtime.NumGoroutine(),
		},
		Routes: make([]RouteStat, 0, len(routes)),
	}
	if m != nil {
		out.StartedAt = m.startedAt.Format(time.RFC3339)
		out.UptimeSeconds = int64(now.Sub(m.startedAt).Seconds())
		if out.UptimeSeconds < 0 {
			out.UptimeSeconds = 0
		}
		out.RequestCount = m.requests.Load()
		out.ServerErrorCount = m.serverErr.Load()
		out.InFlight = m.inFlight.Load()
		out.CPUPercent = m.cpuPercent(now)
	}
	if len(latencies) > 0 {
		var total time.Duration
		for _, latency := range latencies {
			total += latency
		}
		out.AverageLatencyMS = durationMS(total / time.Duration(len(latencies)))
		out.P50LatencyMS = percentileMS(latencies, 0.50)
		out.P95LatencyMS = percentileMS(latencies, 0.95)
		out.P99LatencyMS = percentileMS(latencies, 0.99)
	}
	for _, agg := range routes {
		sort.Slice(agg.latencies, func(i, j int) bool { return agg.latencies[i] < agg.latencies[j] })
		out.Routes = append(out.Routes, RouteStat{
			Method: agg.method, Route: agg.route, Requests: agg.requests,
			ClientErrors: agg.clientErrors, ServerErrors: agg.serverErrors,
			AverageLatencyMS: durationMS(agg.latencyTotal / time.Duration(agg.requests)),
			P95LatencyMS:     percentileMS(agg.latencies, 0.95),
		})
	}
	sort.Slice(out.Routes, func(i, j int) bool {
		if out.Routes[i].Requests == out.Routes[j].Requests {
			return out.Routes[i].Route < out.Routes[j].Route
		}
		return out.Routes[i].Requests > out.Routes[j].Requests
	})
	if len(out.Routes) > 12 {
		out.Routes = out.Routes[:12]
	}
	return out
}

func (m *Monitor) cpuPercent(now time.Time) *float64 {
	sample := []rmetrics.Sample{{Name: cpuMetricName}}
	rmetrics.Read(sample)
	if sample[0].Value.Kind() != rmetrics.KindFloat64 {
		return nil
	}
	seconds := sample[0].Value.Float64()
	m.cpuMu.Lock()
	defer m.cpuMu.Unlock()
	previousAt, previousSeconds := m.cpuAt, m.cpuSeconds
	m.cpuAt, m.cpuSeconds = now, seconds
	if previousAt.IsZero() || seconds < previousSeconds || !now.After(previousAt) {
		return nil
	}
	elapsed := now.Sub(previousAt).Seconds()
	if elapsed <= 0 {
		return nil
	}
	cpuCount := runtime.NumCPU()
	if cpuCount < 1 {
		cpuCount = 1
	}
	percent := (seconds - previousSeconds) / elapsed / float64(cpuCount) * 100
	if math.IsNaN(percent) || math.IsInf(percent, 0) || percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	return &percent
}

func percentileMS(sorted []time.Duration, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	index := int(math.Ceil(float64(len(sorted))*p)) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return durationMS(sorted[index])
}

func durationMS(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
func bytesToMB(n uint64) float64         { return float64(n) / (1024 * 1024) }

func methodGroup(method string) string {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
		return method
	default:
		return "OTHER"
	}
}

func routeGroup(path string) string {
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		return "/"
	}
	first, _, _ := strings.Cut(path, "/")
	switch first {
	case "qq", "wy", "qs", "bd", "sy", "sv", "xk", "Accounts", "System", "security", "Upload.php", "uploads", "room", "voice", "api.php", "version.json", "guide", "Musiccard":
		return "/" + first
	default:
		return "/other"
	}
}
