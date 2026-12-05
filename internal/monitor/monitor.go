package monitor

import (
	"math"
	"runtime"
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
	rateWindow       = time.Minute
	rateBuckets      = 60
	cpuMinInterval   = 2 * time.Second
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
	rates   [rateBuckets]rateBucket
}

// Monitor is a bounded, process-local view of HTTP work. It stores only route
// groups and a rolling sample window, never raw URLs, query strings, or bodies.
type rateBucket struct {
	second   int64
	requests uint64
	errors   uint64
}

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
	cpuLast    *float64
	hostMu     sync.Mutex
	hostAt     time.Time
	hostIdle   uint64
	hostKernel uint64
	hostUser   uint64
}

type MemoryStats struct {
	HeapAllocMB   float64 `json:"heapAllocMb"`
	HeapInuseMB   float64 `json:"heapInuseMb"`
	HeapSysMB     float64 `json:"heapSysMb"`
	SysMB         float64 `json:"sysMb"`
	TotalAllocMB  float64 `json:"totalAllocMb"`
	LastGCPauseMS float64 `json:"lastGcPauseMs"`
	NumGC         uint32  `json:"numGc"`
	Goroutines    int     `json:"goroutines"`
}

type HostStats struct {
	Available       bool     `json:"available"`
	CPUPercent      *float64 `json:"cpuPercent"`
	MemoryTotalMB   float64  `json:"memoryTotalMb"`
	MemoryUsedMB    float64  `json:"memoryUsedMb"`
	MemoryPercent   *float64 `json:"memoryPercent"`
	ProcessMemoryMB float64  `json:"processMemoryMb"`
}

type hostSample struct {
	available     bool
	cpuAvailable  bool
	cpuIdle       uint64
	cpuKernel     uint64
	cpuUser       uint64
	memoryTotal   uint64
	memoryUsed    uint64
	processMemory uint64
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
	RequestsPerSecond   float64     `json:"requestsPerSecond"`
	ErrorsPerMinute     float64     `json:"errorsPerMinute"`
	ErrorRatePercent    float64     `json:"errorRatePercent"`
	SampledRequestCount int         `json:"sampledRequestCount"`
	ClientErrorCount    int         `json:"clientErrorCount"`
	RecentServerErrors  int         `json:"recentServerErrors"`
	AverageLatencyMS    float64     `json:"averageLatencyMs"`
	P50LatencyMS        float64     `json:"p50LatencyMs"`
	P95LatencyMS        float64     `json:"p95LatencyMs"`
	P99LatencyMS        float64     `json:"p99LatencyMs"`
	CPUPercent          *float64    `json:"cpuPercent"`
	Host                HostStats   `json:"host"`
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
	now := time.Now()
	if latency < 0 {
		latency = 0
	}
	sample := requestSample{
		at:      now,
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
	m.recordRateLocked(shard, status, now)
	shard.mu.Unlock()
}

func (m *Monitor) recordRateLocked(shard *sampleShard, status int, now time.Time) {
	second := now.Unix()
	index := second % rateBuckets
	if index < 0 {
		index += rateBuckets
	}
	bucket := &shard.rates[index]
	if bucket.second != second {
		*bucket = rateBucket{second: second}
	}
	bucket.requests++
	if status >= 500 {
		bucket.errors++
	}
}

func (m *Monitor) rateStats(now time.Time) (float64, float64, float64) {
	if m == nil {
		return 0, 0, 0
	}
	cutoff := now.Unix() - int64(rateWindow/time.Second)
	var requests, errors uint64
	for i := range m.shards {
		shard := &m.shards[i]
		shard.mu.Lock()
		for _, bucket := range shard.rates {
			if bucket.second > cutoff && bucket.second <= now.Unix() {
				requests += bucket.requests
				errors += bucket.errors
			}
		}
		shard.mu.Unlock()
	}
	if requests == 0 {
		return 0, 0, 0
	}
	windowSeconds := now.Sub(m.startedAt).Seconds()
	if windowSeconds < 1 {
		windowSeconds = 1
	} else if windowSeconds > rateWindow.Seconds() {
		windowSeconds = rateWindow.Seconds()
	}
	return float64(requests) / windowSeconds, float64(errors) / windowSeconds * 60, float64(errors) / float64(requests) * 100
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
			HeapAllocMB:   bytesToMB(memory.HeapAlloc),
			HeapInuseMB:   bytesToMB(memory.HeapInuse),
			HeapSysMB:     bytesToMB(memory.HeapSys),
			SysMB:         bytesToMB(memory.Sys),
			TotalAllocMB:  bytesToMB(memory.TotalAlloc),
			LastGCPauseMS: lastGCPauseMS(&memory),
			NumGC:         memory.NumGC,
			Goroutines:    runtime.NumGoroutine(),
		},
		Routes: make([]RouteStat, 0, len(routes)),
	}
	if m != nil {
		out.Host = m.hostStats(now)
		out.RequestsPerSecond, out.ErrorsPerMinute, out.ErrorRatePercent = m.rateStats(now)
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

func (m *Monitor) hostStats(now time.Time) HostStats {
	if m == nil {
		return HostStats{}
	}
	sample := readHostSample()
	out := HostStats{Available: sample.available, ProcessMemoryMB: bytesToMB(sample.processMemory)}
	if sample.memoryTotal > 0 {
		out.MemoryTotalMB = bytesToMB(sample.memoryTotal)
		out.MemoryUsedMB = bytesToMB(sample.memoryUsed)
		percent := float64(sample.memoryUsed) / float64(sample.memoryTotal) * 100
		out.MemoryPercent = &percent
	}
	if !sample.cpuAvailable {
		return out
	}
	m.hostMu.Lock()
	previousAt, previousIdle, previousKernel, previousUser := m.hostAt, m.hostIdle, m.hostKernel, m.hostUser
	m.hostAt, m.hostIdle, m.hostKernel, m.hostUser = now, sample.cpuIdle, sample.cpuKernel, sample.cpuUser
	m.hostMu.Unlock()
	if previousAt.IsZero() || !now.After(previousAt) || sample.cpuIdle < previousIdle || sample.cpuKernel < previousKernel || sample.cpuUser < previousUser {
		return out
	}
	idleDelta := sample.cpuIdle - previousIdle
	kernelDelta := sample.cpuKernel - previousKernel
	userDelta := sample.cpuUser - previousUser
	total := kernelDelta + userDelta
	if total > 0 {
		if idleDelta > total {
			idleDelta = total
		}
		percent := float64(total-idleDelta) / float64(total) * 100
		if percent < 0 {
			percent = 0
		} else if percent > 100 {
			percent = 100
		}
		out.CPUPercent = &percent
	}
	return out
}

func lastGCPauseMS(memory *runtime.MemStats) float64 {
	if memory.NumGC == 0 {
		return 0
	}
	index := (memory.NumGC - 1) % uint32(len(memory.PauseNs))
	return float64(memory.PauseNs[index]) / float64(time.Millisecond)
}

func (m *Monitor) cpuPercent(now time.Time) *float64 {
	seconds, ok := processCPUSeconds()
	if !ok {
		return nil
	}
	m.cpuMu.Lock()
	defer m.cpuMu.Unlock()
	previousAt, previousSeconds := m.cpuAt, m.cpuSeconds
	if !previousAt.IsZero() && now.Sub(previousAt) < cpuMinInterval {
		// 同一时刻的重复采样会让 ΔCPU/Δt 失真（出现 0% 与 100% 抖动），直接复用上次结果。
		return m.cpuLast
	}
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
	m.cpuLast = &percent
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
