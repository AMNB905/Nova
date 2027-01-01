package wy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ammusic/internal/climax"
	"ammusic/internal/httpx"
)

type chorusEntry struct {
	ID        json.Number `json:"id"`
	StartTime int64       `json:"startTime"`
	EndTime   int64       `json:"endTime"`
}

type chorusResponse struct {
	Code   int           `json:"code"`
	Data   []chorusEntry `json:"data"`
	Chorus []chorusEntry `json:"chorus"`
}

var wyClimaxHTTP = &http.Client{Timeout: 10 * time.Second}

// lookupChorus queries NetEase's anonymous chorus endpoint for one song id.
func lookupChorus(ctx context.Context, id string) (int64, int64, bool) {
	u := "https://music.163.com/api/song/chorus?ids=" + url.QueryEscape("["+id+"]")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, 0, false
	}
	req.Header.Set("User-Agent", neWebUA)
	req.Header.Set("Referer", neRefer)
	resp, err := wyClimaxHTTP.Do(req)
	if err != nil {
		return 0, 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, false
	}
	var out chorusResponse
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return 0, 0, false
	}
	entries := append(append([]chorusEntry(nil), out.Data...), out.Chorus...)
	for _, e := range entries {
		if strings.TrimSpace(e.ID.String()) != strings.TrimSpace(id) {
			continue
		}
		if e.StartTime > 0 && e.EndTime > e.StartTime {
			return e.StartTime, e.EndTime, true
		}
	}
	if len(entries) == 1 {
		e := entries[0]
		if e.StartTime > 0 && e.EndTime > e.StartTime {
			return e.StartTime, e.EndTime, true
		}
	}
	return 0, 0, false
}

func (rt *router) climax(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := strings.TrimSpace(httpx.Q(r, "id"))
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			httpx.Fail(w, http.StatusBadRequest, "歌曲 id 格式不正确")
			return
		}
	}
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "climax", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if start, end, ok := lookupChorus(ctx, id); ok {
			httpx.OK0(w, climax.Point{StartMs: start, EndMs: end})
			return
		}
		// Some songs have no chorus metadata but still have timed lyrics.
		if lrc, err := newClient(ctx, rt.d, credential).lyric(id); err == nil && lrc != "" {
			if point, ok := climax.FromLRC(lrc, 0); ok {
				httpx.OK0(w, point)
				return
			}
		}
		httpx.OK0(w, nil)
	})
}
