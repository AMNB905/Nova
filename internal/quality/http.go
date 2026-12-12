package quality

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
)

const (
	maxProbeItems = 20
	probeWorkers  = 4
	probeTimeout  = 20 * time.Second
)

type probeData struct {
	Results    []Result `json:"results"`
	Sources    []string `json:"sources"`
	Total      int      `json:"total"`
	ElapsedMS  int64    `json:"elapsedMs"`
	ProbeLimit int      `json:"probeLimit"`
}

// RegisterEndpoint mounts the unified probe endpoint. A device ticket is
// required, matching the per-source endpoints.
func RegisterEndpoint(mux *http.ServeMux, d *deps.Deps) {
	mux.HandleFunc("/api/quality/probe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Token, Authorization")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			httpx.Fail(w, http.StatusMethodNotAllowed, "只支持 GET/POST")
			return
		}
		res := d.Guard.Verify(r, security.Options{Require: "device", Bucket: "quality"})
		if res == nil || !res.OK {
			security.Reject(w, res)
			return
		}
		targets, err := parseTargets(r)
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, err.Error())
			return
		}

		started := time.Now()
		results := make([]Result, len(targets))
		jobs := make(chan int)
		var wg sync.WaitGroup
		workers := probeWorkers
		if len(targets) < workers {
			workers = len(targets)
		}
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
					// Probe keeps a per-item error in the result instead of failing
					// the whole batch: one dead source must not hide the others.
					item, _ := Probe(ctx, d, targets[idx].source, targets[idx].id)
					cancel()
					results[idx] = item
				}
			}()
		}
		for i := range targets {
			jobs <- i
		}
		close(jobs)
		wg.Wait()

		httpx.OK0(w, probeData{
			Results:    results,
			Sources:    Sources(),
			Total:      len(results),
			ElapsedMS:  time.Since(started).Milliseconds(),
			ProbeLimit: maxProbeItems,
		})
	})
}

type target struct {
	source string
	id     string
}

func parseTargets(r *http.Request) ([]target, error) {
	q := r.URL.Query()
	raw := strings.TrimSpace(q.Get("items"))
	if raw == "" {
		source := strings.TrimSpace(q.Get("source"))
		id := strings.TrimSpace(q.Get("id"))
		if source == "" || id == "" {
			return nil, errText("缺少 source+id，或 items=qq:mid,wy:id")
		}
		raw = source + ":" + id
	}
	parts := strings.Split(raw, ",")
	out := make([]target, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		source, id, ok := strings.Cut(part, ":")
		source = strings.ToLower(strings.TrimSpace(source))
		id = strings.TrimSpace(id)
		if !ok || source == "" || id == "" {
			return nil, errText("items 格式应为 source:id，用逗号分隔")
		}
		key := source + ":" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, target{source: source, id: id})
		if len(out) > maxProbeItems {
			return nil, errText("一次最多探测 20 首")
		}
	}
	if len(out) == 0 {
		return nil, errText("items 为空")
	}
	return out, nil
}

type errText string

func (e errText) Error() string { return string(e) }
