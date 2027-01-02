// Package ac exposes the AniCh (番剧 / 影视) upstream as a Nova backend module.
//
// The protocol was reverse engineered in C:\default-workspace\anich (see API.md
// and clone/upstream.py there): base URL discovery via GET /check/api, most
// list endpoints return protobuf (decoded here with a tiny hand-written wire
// reader), details/calendar/tags return JSON, and GET /vod returns a JSON byte
// array whose urls are base64 with one junk character at index 3.
package ac

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
	"golang.org/x/sync/singleflight"
)

const (
	acDefaultBase = "https://anich.sends.eu.org"
	acUA          = "cx.xs.open Android 1.5.32"
	acConfigKey   = "ac:api:config"
	acConfigTTL   = time.Hour
	acMaxCacheLen = 2 << 20
)

type server struct {
	cfg    *config.Config
	d      *deps.Deps
	up     *upstream.Client
	flight singleflight.Group
}

// Register mounts the AniCh module. All endpoints live under /ac/api/.
func Register(mux *http.ServeMux, d *deps.Deps) {
	if d == nil {
		d = &deps.Deps{}
	}
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.Default()
	}
	up := d.Up
	if up == nil {
		up = upstream.New(cfg.Upstream)
	}
	s := &server{cfg: cfg, d: d, up: up}
	mux.HandleFunc("/ac/api/", s.serve)
	mux.HandleFunc("/ac/api", func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, http.StatusNotFound, "not found")
	})
}

type upError struct {
	status int
	msg    string
}

func (e *upError) Error() string { return e.msg }

func (s *server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/ac")
	if !strings.HasPrefix(p, "/api/") {
		httpx.Fail(w, http.StatusNotFound, "not found")
		return
	}
	sub := strings.TrimPrefix(p, "/api/")

	if sub == "health" {
		httpx.OK0(w, map[string]any{"ok": true, "base": s.firstBase()})
		return
	}

	if s.d.Guard == nil {
		security.Reject(w, &security.Result{Code: 401, Msg: "缺少设备凭证"})
		return
	}
	res := s.d.Guard.Verify(r, security.Options{Require: "device", Bucket: "ac"})
	if res == nil || !res.OK {
		security.Reject(w, res)
		return
	}

	switch sub {
	case "latest":
		s.cached(w, r, "latest", 10*time.Minute, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/latest", nil)
			if err != nil {
				return nil, err
			}
			return decodeLatest(raw)
		})
	case "list":
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("scope")), "movie") {
			s.writeMovieHot(w, r)
			return
		}
		q := url.Values{}
		for _, k := range []string{"type", "lang", "year", "genre", "mark", "skip"} {
			if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
				q.Set(k, v)
			}
		}
		if q.Get("skip") == "" {
			q.Set("skip", "0")
		}
		s.cached(w, r, "list", 30*time.Minute, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/list", q)
			if err != nil {
				return nil, err
			}
			return decodeBangumiList(raw)
		})
	case "search":
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("scope")), "movie") {
			s.writeMovieSearch(w, r)
			return
		}
		kw := strings.TrimSpace(r.URL.Query().Get("keyword"))
		if kw == "" {
			httpx.OK0(w, BangumiList{Data: []BangumiListItem{}})
			return
		}
		q := url.Values{"keyword": {kw}, "skip": {defaultString(r.URL.Query().Get("skip"), "0")}}
		s.cached(w, r, "search", 30*time.Minute, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/search", q)
			if err != nil {
				return nil, err
			}
			return decodeBangumiList(raw)
		})
	case "movies/hot":
		s.writeMovieHot(w, r)
	case "movies/search":
		s.writeMovieSearch(w, r)
	case "trends":
		s.passthrough(w, r, "trends", "/bangumi/search_trends", nil, 30*time.Minute)
	case "autocomplete":
		kw := strings.TrimSpace(r.URL.Query().Get("keyword"))
		if kw == "" {
			httpx.OK0(w, map[string]any{"data": []any{}})
			return
		}
		s.passthrough(w, r, "autocomplete", "/bangumi/autocomplete", url.Values{"keyword": {kw}}, 6*time.Hour)
	case "tag":
		q := url.Values{
			"type": {defaultString(r.URL.Query().Get("type"), "genre")},
			"skip": {defaultString(r.URL.Query().Get("skip"), "0")},
		}
		s.passthrough(w, r, "tag", "/bangumi/tag", q, 12*time.Hour)
	case "calendar":
		s.passthrough(w, r, "calendar", "/bangumi/calendar", nil, time.Hour)
	default:
		if strings.HasPrefix(sub, "movies/") {
			s.serveMovies(w, r, strings.TrimPrefix(sub, "movies/"))
			return
		}
		if !strings.HasPrefix(sub, "bangumi/") {
			httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
			return
		}
		s.serveBangumi(w, r, strings.TrimPrefix(sub, "bangumi/"))
	}
}

// serveMovies 提供显式的电影接口：
//
//	GET /ac/api/movies/hot?page=1
//	GET /ac/api/movies/search?keyword=...
//	GET /ac/api/movies/detail/{id}
//	GET /ac/api/movies/episodes/{id}
//	GET /ac/api/movies/vod/{id}
func (s *server) serveMovies(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 {
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	if parts[0] == "hot" && len(parts) == 1 {
		s.writeMovieHot(w, r)
		return
	}
	if parts[0] == "search" && len(parts) == 1 {
		s.writeMovieSearch(w, r)
		return
	}
	if len(parts) != 2 {
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	id, err := strconv.Atoi(parts[1])
	if err != nil || !isMovieID(id) {
		httpx.Fail(w, http.StatusBadRequest, "无效的影片 id")
		return
	}
	switch parts[0] {
	case "detail":
		s.writeMovieDetail(w, r, id)
	case "episodes":
		s.writeMovieEpisodes(w, r, id)
	case "vod":
		s.writeMovieVod(w, r, id)
	default:
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
	}
}

func (s *server) serveBangumi(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 {
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		httpx.Fail(w, http.StatusBadRequest, "无效的番剧 id")
		return
	}
	if isMovieID(id) {
		s.serveMovieBangumi(w, r, id, parts)
		return
	}
	idStr := strconv.Itoa(id)

	switch {
	case len(parts) == 1:
		s.passthrough(w, r, "detail:"+idStr, "/bangumi/detail/"+idStr, nil, 2*time.Hour)
	case len(parts) == 2 && parts[1] == "episodes":
		s.cached(w, r, "episodes:"+idStr, 2*time.Hour, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/episodes/"+idStr, nil)
			if err != nil {
				return nil, err
			}
			return decodeEpisodes(raw)
		})
	case len(parts) == 2 && parts[1] == "related":
		s.cached(w, r, "related:"+idStr, 2*time.Hour, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/related/"+idStr, nil)
			if err != nil {
				return nil, err
			}
			return decodeRelated(raw)
		})
	case len(parts) == 2 && parts[1] == "persons":
		s.cached(w, r, "persons:"+idStr, 2*time.Hour, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/persons/"+idStr, nil)
			if err != nil {
				return nil, err
			}
			return decodePersons(raw)
		})
	case len(parts) == 2 && parts[1] == "characters":
		s.cached(w, r, "characters:"+idStr, 2*time.Hour, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/bangumi/characters/"+idStr, nil)
			if err != nil {
				return nil, err
			}
			return decodeCharacters(raw)
		})
	case len(parts) == 3 && parts[1] == "vod":
		ep, err := strconv.Atoi(parts[2])
		if err != nil || ep < 0 {
			httpx.Fail(w, http.StatusBadRequest, "无效的集数")
			return
		}
		epStr := strconv.Itoa(ep)
		s.cached(w, r, "vod:"+idStr+":"+epStr, 5*time.Minute, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/vod/"+idStr+"/"+epStr, nil)
			if err != nil {
				return nil, err
			}
			return decodeVod(raw)
		})
	case len(parts) == 2 && parts[1] == "danmaku":
		ep := defaultString(strings.TrimSpace(r.URL.Query().Get("episode")), "1")
		q := url.Values{
			"bangumi": {idStr},
			"episode": {ep},
			"skip":    {defaultString(r.URL.Query().Get("skip"), "0")},
		}
		s.cached(w, r, "danmaku:"+idStr+":"+ep, 30*time.Minute, func(ctx context.Context) (any, error) {
			raw, err := s.get(ctx, "/danmaku", q)
			if err != nil {
				return nil, err
			}
			return decodeDanmaku(raw)
		})
	default:
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
	}
}

// passthrough fetches an upstream JSON endpoint and wraps it in the module
// envelope without reshaping it.
func (s *server) passthrough(w http.ResponseWriter, r *http.Request, name, path string, q url.Values, ttl time.Duration) {
	s.cached(w, r, name, ttl, func(ctx context.Context) (any, error) {
		raw, err := s.get(ctx, path, q)
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, &upError{status: http.StatusBadGateway, msg: "影视源返回了无法解析的数据"}
		}
		return v, nil
	})
}

func (s *server) cached(w http.ResponseWriter, r *http.Request, name string, ttl time.Duration, load func(context.Context) (any, error)) {
	key := cache.ResultKey("ac:"+name, cache.QueryFingerprint(r.URL.Query()))
	kv := s.kv()
	if kv != nil {
		if v, err := kv.Get(r.Context(), key); err == nil && v != "" {
			writeRawData(w, []byte(v))
			return
		}
	}
	// 同一缓存 key 的并发未命中只放一个请求去上游，其余等结果直接复用，避免同时打开多个页面时重复打上游。
	type flightResult struct {
		body []byte
		err  error
	}
	ch := s.flight.DoChan(key, func() (any, error) {
		if kv != nil {
			if v, err := kv.Get(context.WithoutCancel(r.Context()), key); err == nil && v != "" {
				return flightResult{body: []byte(v)}, nil
			}
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 25*time.Second)
		defer cancel()
		data, err := load(ctx)
		if err != nil {
			return flightResult{err: err}, nil
		}
		body, err := json.Marshal(data)
		if err != nil {
			return flightResult{err: err}, nil
		}
		if kv != nil && len(body) <= acMaxCacheLen {
			_ = kv.Set(context.WithoutCancel(r.Context()), key, string(body), ttl)
		}
		return flightResult{body: body}, nil
	})
	select {
	case <-r.Context().Done():
		return
	case res := <-ch:
		if res.Err != nil {
			s.fail(w, res.Err)
			return
		}
		fr := res.Val.(flightResult)
		if fr.err != nil {
			s.fail(w, fr.err)
			return
		}
		writeRawData(w, fr.body)
	}
}

func writeRawData(w http.ResponseWriter, data []byte) {
	buf := make([]byte, 0, len(data)+24)
	buf = append(buf, `{"code":0,"data":`...)
	buf = append(buf, data...)
	buf = append(buf, '}')
	httpx.RawJSON(w, http.StatusOK, buf)
}

func (s *server) fail(w http.ResponseWriter, err error) {
	var ue *upError
	if errors.As(err, &ue) {
		code := ue.status
		if code < 400 || code > 599 {
			code = http.StatusBadGateway
		}
		httpx.FailStatus(w, code, code, ue.msg)
		return
	}
	httpx.FailStatus(w, http.StatusBadGateway, http.StatusBadGateway, "影视源暂时不可用，请稍后再试")
}

func (s *server) kv() cache.KV {
	if s.d == nil {
		return nil
	}
	return s.d.KV
}

func defaultString(v, def string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return def
	}
	return v
}

func (s *server) firstBase() string {
	if s.cfg != nil {
		if b := strings.TrimRight(strings.TrimSpace(s.cfg.Anich.BaseURL), "/"); b != "" {
			return b
		}
	}
	return acDefaultBase
}

type apiConfig struct {
	BaseURL string   `json:"baseUrl"`
	APIs    []string `json:"apis"`
}

// baseList resolves the upstream base urls: configured base first, then the
// /check/api discovery result (cached for an hour), then the built-in default.
func (s *server) baseList(ctx context.Context) []string {
	seen := map[string]bool{}
	var out []string
	add := func(b string) {
		b = strings.TrimRight(strings.TrimSpace(b), "/")
		if b == "" || seen[b] {
			return
		}
		seen[b] = true
		out = append(out, b)
	}
	if s.cfg != nil {
		add(s.cfg.Anich.BaseURL)
	}
	cfg, ok := s.loadAPIConfig(ctx)
	if ok {
		add(cfg.BaseURL)
		for _, b := range cfg.APIs {
			add(b)
		}
	}
	add(acDefaultBase)
	return out
}

func (s *server) loadAPIConfig(ctx context.Context) (apiConfig, bool) {
	var cfg apiConfig
	kv := s.kv()
	if kv != nil {
		if v, err := kv.Get(ctx, acConfigKey); err == nil && v != "" {
			if json.Unmarshal([]byte(v), &cfg) == nil && cfg.BaseURL != "" {
				return cfg, true
			}
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	resp, err := s.up.Do(probeCtx, upstream.Request{
		Method:  http.MethodGet,
		URL:     s.firstBase() + "/check/api",
		Headers: map[string]string{"User-Agent": acUA, "Accept": "*/*"},
		Timeout: 8 * time.Second,
	})
	if err != nil || resp.Status < 200 || resp.Status >= 300 {
		return cfg, false
	}
	if json.Unmarshal(resp.Body, &cfg) != nil || cfg.BaseURL == "" {
		return cfg, false
	}
	if kv != nil {
		if b, err := json.Marshal(cfg); err == nil {
			_ = kv.Set(ctx, acConfigKey, string(b), acConfigTTL)
		}
	}
	return cfg, true
}

// get performs a GET against the AniCh upstream with retry across bases for
// transient failures (429 / 5xx / network errors), mirroring clone/upstream.py.
func (s *server) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	bases := s.baseList(ctx)
	if len(bases) == 0 {
		bases = []string{acDefaultBase}
	}
	query := ""
	if len(q) > 0 {
		query = "?" + q.Encode()
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		base := bases[attempt%len(bases)]
		resp, err := s.up.Do(ctx, upstream.Request{
			Method:  http.MethodGet,
			URL:     base + path + query,
			Headers: map[string]string{"User-Agent": acUA, "Accept": "*/*"},
			Timeout: 20 * time.Second,
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, &upError{status: http.StatusGatewayTimeout, msg: "影视源请求超时，请稍后再试"}
			}
			lastErr = &upError{status: http.StatusBadGateway, msg: "影视源暂时不可用，请稍后再试"}
			sleep(ctx, attempt)
			continue
		}
		if resp.Status >= 200 && resp.Status < 300 {
			return resp.Body, nil
		}
		msg := upstreamMessage(resp.Body)
		retryable := resp.Status == http.StatusTooManyRequests ||
			(resp.Status >= 500 && msg == "")
		if retryable && attempt < 2 {
			lastErr = &upError{status: http.StatusBadGateway, msg: "影视源暂时不可用，请稍后再试"}
			sleep(ctx, attempt)
			continue
		}
		switch {
		case resp.Status == http.StatusNotFound:
			return nil, &upError{status: http.StatusNotFound, msg: "未找到该内容"}
		case msg != "":
			return nil, &upError{status: http.StatusBadGateway, msg: "影视源返回错误：" + msg}
		default:
			return nil, &upError{status: http.StatusBadGateway, msg: fmt.Sprintf("影视源暂时不可用（%d）", resp.Status)}
		}
	}
	if lastErr == nil {
		lastErr = &upError{status: http.StatusBadGateway, msg: "影视源暂时不可用，请稍后再试"}
	}
	return nil, lastErr
}

func sleep(ctx context.Context, attempt int) {
	d := time.Duration(400+attempt*500) * time.Millisecond
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// upstreamMessage extracts `message` from the upstream's JSON error envelope
// ({"error":true,"message":"..."}), returning "" when the body is not JSON.
func upstreamMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var m struct {
		Error   bool   `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(trimmed), &m) != nil {
		return ""
	}
	msg := strings.TrimSpace(m.Message)
	if !m.Error && msg == "ok" {
		return ""
	}
	if msg == "" {
		return ""
	}
	return msg
}
