// Package quality holds the cross-source audio-quality probe registry and the
// shared CDN probe helper. Each source package registers a probe function in
// init(); /api/quality/probe fans out to them and returns measured (not just
// metadata-declared) availability.
package quality

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/deps"
)

// Tier is one normalized quality rung. Available means the full track at this
// rung is reachable; Playable means some audio is reachable (possibly a
// preview/trial clip), which is why Trial exists separately.
type Tier struct {
	Quality   string `json:"quality"`
	Label     string `json:"label"`
	Ext       string `json:"ext"`
	Available bool   `json:"available"`
	Playable  bool   `json:"playable"`
	Trial     bool   `json:"trial"`
	Bitrate   int64  `json:"bitrate"`
	Size      int64  `json:"size"`
	Native    string `json:"native,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Song is the minimal per-source identity echoed back by a probe.
type Song struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	DurationSec int    `json:"duration"`
	Cover       string `json:"cover,omitempty"`
}

// Result is one probed item.
type Result struct {
	Song
	Qualities []Tier `json:"qualities"`
	Best      string `json:"best"`
	Playable  bool   `json:"playable"`
	Note      string `json:"note,omitempty"`
	Error     string `json:"error,omitempty"`
	ElapsedMS int64  `json:"elapsedMs"`
}

// ProbeFunc resolves one source song id and measures every quality rung.
type ProbeFunc func(ctx context.Context, d *deps.Deps, id string) (Song, []Tier, error)

var (
	mu     sync.RWMutex
	probes = map[string]ProbeFunc{}
)

// Register wires a source probe. Called from source package init().
func Register(source string, fn ProbeFunc) {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" || fn == nil {
		return
	}
	mu.Lock()
	probes[source] = fn
	mu.Unlock()
}

// Sources lists registered source names in a stable order.
func Sources() []string {
	mu.RLock()
	out := make([]string, 0, len(probes))
	for name := range probes {
		out = append(out, name)
	}
	mu.RUnlock()
	sort.Strings(out)
	return out
}

// Probe runs one source probe.
func Probe(ctx context.Context, d *deps.Deps, source, id string) (Result, error) {
	source = strings.ToLower(strings.TrimSpace(source))
	id = strings.TrimSpace(id)
	started := time.Now()
	res := Result{Song: Song{Source: source, ID: id}}
	mu.RLock()
	fn := probes[source]
	mu.RUnlock()
	if fn == nil {
		res.Error = "不支持的音源 " + source
		res.ElapsedMS = time.Since(started).Milliseconds()
		return res, fmt.Errorf("%s", res.Error)
	}
	song, tiers, err := fn(ctx, d, id)
	if song.Source == "" {
		song.Source = source
	}
	if song.ID == "" {
		song.ID = id
	}
	res.Song = song
	if err != nil {
		res.Error = err.Error()
	}
	res.Qualities = Finalize(tiers)
	res.Best, res.Playable = summarize(res.Qualities)
	if !res.Playable && res.Error == "" {
		res.Note = "没有取到可播放地址：可能 Cookie 失效、无版权或需要 VIP"
	}
	res.ElapsedMS = time.Since(started).Milliseconds()
	return res, err
}

// Finalize applies the stable display order and appends the synthetic auto
// rung used by the app's existing quality pickers.
func Finalize(tiers []Tier) []Tier {
	rank := map[string]int{
		"hires": 0, "flac": 1, "320": 2, "128": 3, "aac": 4,
		"spatial": 5, "dolby": 6,
	}
	out := append([]Tier(nil), tiers...)
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i].Quality]
		rj, jok := rank[out[j].Quality]
		if !iok {
			ri = 90
		}
		if !jok {
			rj = 90
		}
		if ri != rj {
			return ri < rj
		}
		return out[i].Quality < out[j].Quality
	})
	best, playable := summarize(out)
	out = append(out, Tier{
		Quality:   "auto",
		Label:     "自动",
		Ext:       "auto",
		Available: best != "",
		Playable:  playable,
		Note:      "任一无损/高品档完整可播即为可用",
	})
	return out
}

func summarize(tiers []Tier) (best string, playable bool) {
	order := []string{"hires", "flac", "320", "128", "aac"}
	for _, q := range order {
		for _, t := range tiers {
			if t.Quality == q && t.Available {
				if best == "" {
					best = q
				}
				playable = true
			}
			if t.Playable {
				playable = true
			}
		}
	}
	if best == "" {
		for _, t := range tiers {
			if t.Available {
				best = t.Quality
				break
			}
		}
	}
	return best, playable
}

// CanonicalBitrate returns a nominal bitrate (bps) for a canonical rung.
func CanonicalBitrate(quality string) int64 {
	switch quality {
	case "hires":
		return 1_500_000
	case "flac":
		return 900_000
	case "320":
		return 320_000
	case "128":
		return 128_000
	case "aac":
		return 96_000
	}
	return 0
}

// Classify maps a measured effective bitrate + format to the best canonical
// rung, so a "lossless" request that upstream downgraded to 128k is reported
// as 128k rather than as lossless.
func Classify(ext string, effectiveBPS int64) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	switch {
	case effectiveBPS >= 1_200_000 && (ext == "flac" || ext == "zp" || ext == ""):
		return "hires"
	case effectiveBPS >= 500_000 && (ext == "flac" || ext == "zp" || ext == ""):
		return "flac"
	case effectiveBPS >= 240_000:
		return "320"
	case effectiveBPS >= 96_000:
		return "128"
	case effectiveBPS > 0:
		return "aac"
	}
	return ""
}

// EffectiveBPS estimates the full-track bitrate from the real byte size. A
// 30-second trial of a 4-minute song collapses to roughly one eighth of the
// nominal bitrate, which is exactly what we want to catch.
func EffectiveBPS(size, durationSec int64) int64 {
	if size <= 0 || durationSec <= 0 {
		return 0
	}
	return size * 8 / durationSec
}

// CDNResult is the outcome of a ranged CDN request.
type CDNResult struct {
	OK     bool
	Status int
	Total  int64
	Sample int64
	Err    string
}

// ProbeCDN issues a 1 KiB ranged GET. Total is parsed from Content-Range so callers
// can compare the real full-file size with the song duration.
func ProbeCDN(ctx context.Context, hc *http.Client, rawURL, referer string) CDNResult {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return CDNResult{Err: "empty url"}
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return CDNResult{Err: err.Error()}
	}
	req.Header.Set("Range", "bytes=0-1023")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 15) Chrome/119 Mobile")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return CDNResult{Err: err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	out := CDNResult{Status: resp.StatusCode, Sample: int64(len(body))}
	out.Total = parseContentRangeTotal(resp.Header.Get("Content-Range"))
	if out.Total == 0 && resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
		out.Total = resp.ContentLength
	}
	out.OK = (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent) && len(body) > 0
	if !out.OK && out.Err == "" {
		out.Err = "http " + strconv.Itoa(resp.StatusCode)
	}
	return out
}

func parseContentRangeTotal(v string) int64 {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if i := strings.LastIndex(v, "/"); i >= 0 {
		n, err := strconv.ParseInt(strings.TrimSpace(v[i+1:]), 10, 64)
		if err == nil && n > 0 {
			return n
		}
	}
	return 0
}
