package ac

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		return signedRequest(mux, cfg, ticket, sessionKey, http.MethodGet, path, true)
	}

	type checkCase struct {
		path string
		want func(t *testing.T, data json.RawMessage)
	}

	cases := []checkCase{
		{"/ac/api/health", func(t *testing.T, data json.RawMessage) {
			var v struct {
				OK   bool   `json:"ok"`
				Base string `json:"base"`
			}
			if err := json.Unmarshal(data, &v); err != nil || !v.OK || v.Base == "" {
				t.Fatalf("health data=%s", data)
			}
		}},
		{"/ac/api/latest", func(t *testing.T, data json.RawMessage) {
			var v struct {
				Data []LatestItem `json:"data"`
			}
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 || v.Data[0].ID == 0 || v.Data[0].Title == "" {
				t.Fatalf("latest invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/list?skip=0", func(t *testing.T, data json.RawMessage) {
			var v BangumiList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 || v.Data[0].ID == 0 || v.Data[0].Title == "" {
				t.Fatalf("list invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/list?type=tv&skip=0", func(t *testing.T, data json.RawMessage) {
			var v BangumiList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 {
				t.Fatalf("list(type=tv) invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/search?keyword=" + encodeQuery("进击的巨人") + "&skip=0", func(t *testing.T, data json.RawMessage) {
			var v BangumiList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 {
				t.Fatalf("search invalid: %v %s", err, snippet(data))
			}
			found := false
			for _, it := range v.Data {
				if it.ID == 34573 {
					found = true
				}
			}
			if !found {
				t.Fatalf("search missing 34573: %+v", v.Data[:min(len(v.Data), 3)])
			}
		}},
		{"/ac/api/search", func(t *testing.T, data json.RawMessage) {
			var v BangumiList
			if err := json.Unmarshal(data, &v); err != nil || v.Data == nil || len(v.Data) != 0 {
				t.Fatalf("empty search should return []: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/trends", func(t *testing.T, data json.RawMessage) {
			var v struct {
				Data []struct {
					Value string `json:"value"`
				} `json:"data"`
			}
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 {
				t.Fatalf("trends invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/autocomplete?keyword=" + encodeQuery("巨人"), func(t *testing.T, data json.RawMessage) {
			var v struct {
				Data []struct {
					ID    int    `json:"id"`
					Title string `json:"title"`
				} `json:"data"`
			}
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 || v.Data[0].Title == "" {
				t.Fatalf("autocomplete invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/tag?type=genre&skip=0", func(t *testing.T, data json.RawMessage) {
			var v []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			}
			if err := json.Unmarshal(data, &v); err != nil || len(v) == 0 || v[0].Name == "" {
				t.Fatalf("tag invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/calendar", func(t *testing.T, data json.RawMessage) {
			var v struct {
				Data []struct {
					Sort int `json:"sort"`
					List []struct {
						ID    int    `json:"id"`
						Title string `json:"title"`
					} `json:"list"`
				} `json:"data"`
			}
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 {
				t.Fatalf("calendar invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/bangumi/34573", func(t *testing.T, data json.RawMessage) {
			var v struct {
				ID       int    `json:"id"`
				Title    string `json:"title"`
				Overview string `json:"overview"`
				Episodes int    `json:"episodes_total"`
			}
			if err := json.Unmarshal(data, &v); err != nil || v.ID != 34573 || v.Title == "" || v.Overview == "" || v.Episodes == 0 {
				t.Fatalf("detail invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/bangumi/34573/episodes", func(t *testing.T, data json.RawMessage) {
			var v EpisodeList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 || v.Data[0].Title == "" {
				t.Fatalf("episodes invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/bangumi/34573/related", func(t *testing.T, data json.RawMessage) {
			var v RelatedList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 || v.Data[0].ID == 0 || v.Data[0].Title == "" {
				t.Fatalf("related invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/bangumi/34573/persons", func(t *testing.T, data json.RawMessage) {
			var v PersonList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 || v.Data[0].Name == "" {
				t.Fatalf("persons invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/bangumi/34573/characters", func(t *testing.T, data json.RawMessage) {
			var v CharacterList
			if err := json.Unmarshal(data, &v); err != nil || v.Data == nil {
				t.Fatalf("characters invalid: %v %s", err, snippet(data))
			}
		}},
		{"/ac/api/bangumi/34573/vod/1", func(t *testing.T, data json.RawMessage) {
			var v VodList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) < 10 {
				t.Fatalf("vod invalid: %v %s", err, snippet(data))
			}
			httpCount := 0
			for _, it := range v.Data {
				if it.URL == "" || it.URL == it.RawURL {
					t.Fatalf("vod url not decoded: %+v", it)
				}
				if len(it.URL) > 4 && it.URL[:4] == "http" {
					httpCount++
				}
			}
			if httpCount == 0 {
				t.Fatalf("vod has no decoded http url: %+v", v.Data[0])
			}
		}},
		{"/ac/api/bangumi/34573/danmaku?episode=1&skip=0", func(t *testing.T, data json.RawMessage) {
			var v DanmakuList
			if err := json.Unmarshal(data, &v); err != nil || len(v.Data) == 0 {
				t.Fatalf("danmaku invalid: %v %s", err, snippet(data))
			}
			usable := 0
			for _, d := range v.Data {
				if d.Text != "" && d.Time >= 0 {
					usable++
				}
			}
			if usable == 0 {
				t.Fatalf("danmaku no usable items")
			}
		}},
	}

	for _, c := range cases {
		rec := get(c.path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s -> %d %s", c.path, rec.Code, snippet(rec.Body.Bytes()))
		}
		var env struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != 0 || len(env.Data) == 0 || string(env.Data) == "null" {
			t.Fatalf("%s bad envelope: %v %s", c.path, err, snippet(rec.Body.Bytes()))
		}
		c.want(t, env.Data)
		t.Logf("OK %-58s %6d bytes", c.path, len(rec.Body.Bytes()))

		// 第二次请求应命中缓存并返回完全一致的内容
		rec2 := get(c.path)
		if rec2.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), rec2.Body.Bytes()) {
			t.Fatalf("%s cache replay mismatch: %d len=%d vs %d", c.path, rec2.Code, len(rec.Body.Bytes()), len(rec2.Body.Bytes()))
		}
	}

	// 健康检查不要求设备签名，HEAD 也可用
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := signedRequest(mux, cfg, ticket, sessionKey, method, "/ac/api/health", false)
		if rec.Code != http.StatusOK {
			t.Fatalf("health %s without auth -> %d", method, rec.Code)
		}
	}

	// 负向用例：鉴权、方法、参数、未知路径
	if rec := signedRequest(mux, cfg, ticket, sessionKey, http.MethodGet, "/ac/api/latest", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("latest without auth -> %d, want 401", rec.Code)
	}
	if rec := signedRequest(mux, cfg, ticket, sessionKey, http.MethodGet, "/ac/api/latest", "bad-sig"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("latest bad sig -> %d, want 401", rec.Code)
	}
	if rec := signedRequest(mux, cfg, ticket, sessionKey, http.MethodPost, "/ac/api/latest", true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST latest -> %d, want 405", rec.Code)
	}
	for _, p := range []string{
		"/ac/api/bangumi/abc",
		"/ac/api/bangumi/0",
		"/ac/api/bangumi/34573/vod/abc",
	} {
		if rec := get(p); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s -> %d, want 400", p, rec.Code)
		}
	}
	for _, p := range []string{
		"/ac/api/unknown",
		"/ac/api/bangumi/34573/nope",
		"/ac/api",
	} {
		if rec := get(p); rec.Code != http.StatusNotFound {
			t.Fatalf("%s -> %d, want 404 (body=%s)", p, rec.Code, snippet(rec.Body.Bytes()))
		}
	}
	t.Logf("negative cases OK")
}

func signedRequest(mux http.Handler, cfg *config.Config, ticket, sessionKey, method, path string, auth any) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	if auth == false {
		mux.ServeHTTP(rec, req)
		return rec
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	nonce := hex.EncodeToString(nb)
	query := ""
	if i := bytes.IndexByte([]byte(path), '?'); i >= 0 {
		query = path[i+1:]
	}
	canonical := security.Canonical(method, pathWithoutQuery(path), query, nil, ts, nonce)
	sign := "bad-signature"
	if auth == true {
		mac := hmac.New(sha256.New, []byte(sessionKey))
		mac.Write([]byte(canonical))
		sign = hex.EncodeToString(mac.Sum(nil))
	}
	req.Header.Set("X-Am-Ts", ts)
	req.Header.Set("X-Am-Nonce", nonce)
	req.Header.Set("X-Am-Sign", sign)
	req.Header.Set("X-Am-Ticket", ticket)
	req.Header.Set("X-Am-App", cfg.Security.AppID)
	mux.ServeHTTP(rec, req)
	return rec
}

func encodeQuery(s string) string {
	return url.QueryEscape(s)
}

func snippet(b []byte) string {
	if len(b) > 200 {
		return string(b[:200])
	}
	return string(b)
}

func pathWithoutQuery(p string) string {
	if i := bytes.IndexByte([]byte(p), '?'); i >= 0 {
		return p[:i]
	}
	return p
}
