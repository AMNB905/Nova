package ac

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

// TestLiveUpstream hits the real AniCh upstream and decodes every payload the
// module exposes. Run with AC_LIVE=1 go test ./internal/source/ac -run TestLiveUpstream -v
func TestLiveUpstream(t *testing.T) {
	if os.Getenv("AC_LIVE") != "1" {
		t.Skip("set AC_LIVE=1 to hit the live upstream")
	}
	cfg := config.Default()
	cfg.RedisAddr = ""
	up := upstream.New(cfg.Upstream)
	s := &server{cfg: cfg, up: up, d: &deps.Deps{Cfg: cfg, KV: cache.NewMemory(), Up: up}}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	latestRaw, err := s.get(ctx, "/bangumi/latest", nil)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	latest, err := decodeLatest(latestRaw)
	if err != nil || len(latest.Data) == 0 {
		t.Fatalf("decode latest: %v items=%d", err, len(latest.Data))
	}
	t.Logf("latest items=%d first=%+v", len(latest.Data), latest.Data[0])

	listRaw, err := s.get(ctx, "/bangumi/list", map[string][]string{"skip": {"0"}})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	list, err := decodeBangumiList(listRaw)
	if err != nil || len(list.Data) == 0 {
		t.Fatalf("decode list: %v items=%d", err, len(list.Data))
	}
	t.Logf("list items=%d first=%+v", len(list.Data), list.Data[0])

	calRaw, err := s.get(ctx, "/bangumi/calendar", nil)
	if err != nil {
		t.Fatalf("calendar: %v", err)
	}
	var cal struct {
		Data []struct {
			Sort int `json:"sort"`
			List []struct {
				ID    int    `json:"id"`
				Title string `json:"title"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(calRaw, &cal); err != nil || len(cal.Data) == 0 {
		t.Fatalf("calendar: %v days=%d", err, len(cal.Data))
	}
	t.Logf("calendar days=%d", len(cal.Data))

	detailRaw, err := s.get(ctx, "/bangumi/detail/34573", nil)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	var detail struct {
		ID    int    `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(detailRaw, &detail); err != nil || detail.ID != 34573 {
		t.Fatalf("detail: %v %s", err, detailRaw[:min(len(detailRaw), 120)])
	}
	t.Logf("detail: %d %s", detail.ID, detail.Title)

	epRaw, err := s.get(ctx, "/bangumi/episodes/34573", nil)
	if err != nil {
		t.Fatalf("episodes: %v", err)
	}
	eps, err := decodeEpisodes(epRaw)
	if err != nil || len(eps.Data) == 0 {
		t.Fatalf("decode episodes: %v items=%d", err, len(eps.Data))
	}
	t.Logf("episodes=%d first=%+v", len(eps.Data), eps.Data[0])

	vodRaw, err := s.get(ctx, "/vod/34573/1", nil)
	if err != nil {
		t.Fatalf("vod: %v", err)
	}
	vods, err := decodeVod(vodRaw)
	if err != nil || len(vods.Data) == 0 {
		t.Fatalf("decode vod: %v items=%d", err, len(vods.Data))
	}
	t.Logf("vod lines=%d first=%s | %s", len(vods.Data), vods.Data[0].Caption, vods.Data[0].URL)

	dmRaw, err := s.get(ctx, "/danmaku", map[string][]string{"bangumi": {"34573"}, "episode": {"1"}, "skip": {"0"}})
	if err != nil {
		t.Fatalf("danmaku: %v", err)
	}
	dm, err := decodeDanmaku(dmRaw)
	if err != nil || len(dm.Data) == 0 {
		t.Fatalf("decode danmaku: %v items=%d", err, len(dm.Data))
	}
	t.Logf("danmaku=%d first=%+v", len(dm.Data), dm.Data[0])
}

// TestLiveHTTP exercises the full HTTP stack (routing + device signature guard
// + caching + JSON envelope) against the live upstream.
func TestLiveHTTP(t *testing.T) {
	if os.Getenv("AC_LIVE") != "1" {
		t.Skip("set AC_LIVE=1 to hit the live upstream")
	}
	cfg := config.Default()
	cfg.RedisAddr = ""
	kv := cache.NewMemory()
	guard := security.NewGuard(cfg.Security, kv)
	up := upstream.New(cfg.Upstream)
	d := &deps.Deps{Cfg: cfg, KV: kv, Guard: guard, Up: up}
	mux := http.NewServeMux()
	Register(mux, d)

	ctx := context.Background()
	ticket, sessionKey, _ := guard.IssueTicket(ctx, "devhash", "k1", security.Ticket{})

	get := func(path string) *httptest.ResponseRecorder {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		nonce := fmt.Sprintf("%032x", time.Now().UnixNano())
		query := ""
		if i := bytes.IndexByte([]byte(path), '?'); i >= 0 {
			query = path[i+1:]
		}
		canonical := security.Canonical(http.MethodGet, pathWithoutQuery(path), query, nil, ts, nonce)
		mac := hmac.New(sha256.New, []byte(sessionKey))
		mac.Write([]byte(canonical))
		sign := hex.EncodeToString(mac.Sum(nil))
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Am-Ts", ts)
		req.Header.Set("X-Am-Nonce", nonce)
		req.Header.Set("X-Am-Sign", sign)
		req.Header.Set("X-Am-Ticket", ticket)
		req.Header.Set("X-Am-App", cfg.Security.AppID)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{
		"/ac/api/health",
		"/ac/api/latest",
		"/ac/api/calendar",
		"/ac/api/bangumi/34573",
		"/ac/api/bangumi/34573/episodes",
		"/ac/api/bangumi/34573/vod/1",
		"/ac/api/bangumi/34573/danmaku?episode=1&skip=0",
	} {
		rec := get(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s -> %d %s", path, rec.Code, rec.Body.String())
		}
		var env struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != 0 || len(env.Data) == 0 {
			t.Fatalf("%s bad envelope: %v %s", path, err, rec.Body.String()[:min(len(rec.Body.String()), 160)])
		}
		t.Logf("%s -> %d bytes", path, len(rec.Body.Bytes()))
	}
}

func pathWithoutQuery(p string) string {
	if i := bytes.IndexByte([]byte(p), '?'); i >= 0 {
		return p[:i]
	}
	return p
}
