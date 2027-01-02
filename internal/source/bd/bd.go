// Package bd ports the Bodian (波点音乐 / cn.wenyu.bodian) parse service:
// bodian-server.mjs (HTTP wrapper) and bodian_parse.mjs (upstream client,
// signing, audio link, lyrics and LRCX parsing). It is mounted under /bd,
// mirroring the deployment where nginx/PHP proxies /bd/* to the Node process.
package bd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/upstream"
)

var startedAt = time.Now()

var (
	defaultServiceMu sync.RWMutex
	defaultSvc       *service
)

func setDefaultService(s *service) {
	defaultServiceMu.Lock()
	defaultSvc = s
	defaultServiceMu.Unlock()
}

func defaultService() *service {
	defaultServiceMu.RLock()
	defer defaultServiceMu.RUnlock()
	return defaultSvc
}

const (
	defaultCredFile  = "data/bodian/credentials.json"
	defaultAdminFile = "data/bodian/admin_token.txt"
	defaultUpstream  = "https://bd-api.kuwo.cn/api/"

	msgCredMissing  = "波点凭证缺失：请通过 POST /api/credentials 推送 uid/token"
	msgAdminMissing = "admin_token.txt 未配置"
)

var rootEndpoints = []string{
	"/api/health", "/api/credentials", "/api/session",
	"/api/qr/create", "/api/qr/check", "/api/qr/image",
	"/api/checkin", "/api/checkin/status",
	"/api/search", "/api/search/songs",
	"/api/artist", "/api/artist/search", "/api/artist/detail", "/api/artist/songs", "/api/artist/albums", "/api/artist/follow", "/api/artists/followed",
	"/api/album", "/api/album/search", "/api/album/detail", "/api/album/songs", "/api/album/collect", "/api/albums/collected",
	"/api/playlist/search", "/api/playlist/public", "/api/playlists", "/api/playlist/songs",
	"/api/playlist/create", "/api/playlist/edit", "/api/playlist/delete", "/api/playlist/add", "/api/playlist/remove",
	"/api/like", "/api/like/state", "/api/daily", "/api/feed", "/api/collect/state",
	"/api/comments", "/api/comments/like",
	"/api/rank/list", "/api/rank/songs",
	"/api/stream", "/api/song/info", "/api/encyclopedia",
	"/api/info", "/api/link", "/api/lossless", "/api/lyrics", "/api/parse",
}

type service struct {
	up        *upstream.Client
	largeUp   *upstream.Client
	kv        cache.KV
	base      string
	creds     *credStore
	ad        *adCache
	adminFile string

	fallbackDeviceID string
	qr               *qrStore

	commentsMu    sync.Mutex
	commentsCache map[string]bdCommentsCacheEntry

	profilePath string
	profileMu   sync.RWMutex
	profile     *accountProfile

	checkInStatePath string
	checkInStateMu   sync.Mutex
	checkInMu        sync.Mutex
	checkInWake      chan struct{}
}

// Register mounts the Bodian routes under /bd on mux.
func Register(mux *http.ServeMux, d *deps.Deps) {
	s := newService(d)
	setDefaultService(s)
	mux.HandleFunc("/bd", s.handle)
	mux.HandleFunc("/bd/", s.handle)
}

func newService(d *deps.Deps) *service {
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
	// 波点热评接口会忽略分页参数并一次性返回整首歌曲的全部评论（热门歌曲
	// 可达 3 万条 / 20MB 以上），因此单独准备一个放宽响应体上限的客户端。
	largeCfg := cfg.Upstream
	largeCfg.MaxResponseBytes = 64 << 20
	if largeCfg.RequestTimeout < 60*time.Second {
		largeCfg.RequestTimeout = 60 * time.Second
	}
	largeUp := upstream.New(largeCfg)

	credFile := strings.TrimSpace(cfg.Bodian.CredentialsFile)
	if credFile == "" {
		credFile = defaultCredFile
	}
	adminFile := strings.TrimSpace(cfg.Bodian.AdminTokenFile)
	if adminFile == "" {
		adminFile = defaultAdminFile
	}
	base := strings.TrimSpace(cfg.Bodian.UpstreamBase)
	if base == "" {
		base = defaultUpstream
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}

	credDir := filepath.Dir(credFile)
	return &service{
		up:               up,
		largeUp:          largeUp,
		kv:               d.KV,
		base:             base,
		creds:            newCredStore(credFile),
		ad:               newAdCache(),
		adminFile:        adminFile,
		fallbackDeviceID: randomHex(16),
		qr:               newQRStore(),
		profilePath:      filepath.Join(credDir, "profile.json"),
		checkInStatePath: filepath.Join(credDir, "checkin_state.json"),
		checkInWake:      make(chan struct{}, 1),
	}
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	for len(p) > 1 && strings.HasSuffix(p, "/") {
		p = p[:len(p)-1]
	}
	if p == "" {
		p = "/"
	}
	switch {
	case p == "/bd":
		p = "/"
	case strings.HasPrefix(p, "/bd/"):
		p = p[len("/bd"):]
	}
	s.route(w, r, p)
}

// route keeps the dispatch order of bodian-server.mjs: credentials -> health ->
// root -> credential gate -> searches -> musicId gate -> per-song routes.
func (s *service) route(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/api/credentials" {
		s.handleCredentials(w, r)
		return
	}
	if p == "/api/health" || p == "/healthz" {
		s.handleHealth(w)
		return
	}
	if p == "/" {
		httpx.OK200(w, struct {
			Service   string   `json:"service"`
			Version   int      `json:"version"`
			Endpoints []string `json:"endpoints"`
		}{"am-bodian", 2, rootEndpoints})
		return
	}
	if s.routePublic(w, r, p) {
		return
	}
	// 刷歌推荐流走匿名访问（仅用 devId/qimei36 头），不要求已配置波点登录凭证。
	if p == "/api/feed" {
		s.handleFeed(w, r, s.creds.Creds())
		return
	}

	creds := s.creds.Creds()
	if creds == nil {
		httpx.Fail(w, 503, msgCredMissing)
		return
	}
	if bdCacheableModuleResult(r.Method, p) {
		s.serveResult(w, r, strings.TrimPrefix(p, "/api/"), creds, func(ctx context.Context, out http.ResponseWriter) {
			s.routeModule(out, r.WithContext(ctx), p, creds)
		})
		return
	}
	if s.routeModule(w, r, p, creds) {
		return
	}
	bp := newParser(s, creds)
	ctx := r.Context()
	q := r.URL.Query()

	// --- search ---
	if p == "/api/search" {
		kw := firstNonEmpty(q.Get("keyword"), q.Get("kw"))
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return
		}
		s.serveResult(w, r, "search", creds, func(ctx context.Context, out http.ResponseWriter) {
			res, err := bp.searchSongs(ctx, kw, numParam(r, "page", 1), numParam(r, "size", 20))
			if err != nil {
				failErr(out, err)
				return
			}
			httpx.OK200(out, res)
		})
		return
	}
	if p == "/api/artist" {
		kw := q.Get("keyword")
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return
		}
		s.serveResult(w, r, "artist", creds, func(ctx context.Context, out http.ResponseWriter) {
			res, err := bp.searchArtists(ctx, kw, numParam(r, "page", 1), numParam(r, "size", 10))
			if err != nil {
				failErr(out, err)
				return
			}
			httpx.OK200(out, res)
		})
		return
	}
	if p == "/api/album" {
		kw := q.Get("keyword")
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return
		}
		s.serveResult(w, r, "album", creds, func(ctx context.Context, out http.ResponseWriter) {
			res, err := bp.searchAlbums(ctx, kw, numParam(r, "page", 1), numParam(r, "size", 10))
			if err != nil {
				failErr(out, err)
				return
			}
			httpx.OK200(out, res)
		})
		return
	}

	// --- per-song routes require musicId (checked before path dispatch, as in JS) ---
	musicID, ok := musicIDParam(r)
	if !ok {
		httpx.Fail(w, 400, "缺少 musicId")
		return
	}

	switch p {
	case "/api/info":
		res, err := bp.musicInfo(ctx, musicID)
		if err != nil {
			failErr(w, err)
			return
		}
		httpx.OK200(w, res)
	case "/api/link":
		format := q.Get("format")
		if format == "" {
			format = "mp3"
		}
		br := q.Get("br")
		if br == "" {
			br = "320kmp3"
		}
		res, err := bp.audioURL(ctx, musicID, format, br, "")
		if err != nil {
			failErr(w, err)
			return
		}
		httpx.OK200(w, res)
	case "/api/lossless":
		format := q.Get("format")
		if format == "" {
			format = "zp"
		}
		br := q.Get("br")
		if br == "" {
			br = "20000"
		}
		res, err := bp.losslessURL(ctx, musicID, format, br)
		if err != nil {
			failErr(w, err)
			return
		}
		httpx.OK200(w, res)
	case "/api/lyrics":
		s.serveResult(w, r, "lyrics", creds, func(ctx context.Context, out http.ResponseWriter) {
			res, err := bp.lyrics(ctx, musicID, q.Get("name"), q.Get("artist"))
			if err != nil {
				failErr(out, err)
				return
			}
			if res == nil {
				httpx.Fail(out, 404, "歌词不存在")
				return
			}
			httpx.OK200(out, res)
		})
	case "/api/parse":
		res, err := bp.parse(ctx, musicID, q.Get("lyrics") != "0")
		if err != nil {
			failErr(w, err)
			return
		}
		httpx.OK200(w, res)
	default:
		httpx.Fail(w, 404, "未知路径 "+p)
	}
}

func (s *service) handleHealth(w http.ResponseWriter) {
	cred := s.creds.Creds()
	res := struct {
		OK        bool   `json:"ok"`
		UID       any    `json:"uid"`
		Token     string `json:"token"`
		UpdatedAt any    `json:"updatedAt"`
		UptimeSec int64  `json:"uptimeSec"`
	}{OK: true, Token: "missing", UptimeSec: int64(time.Since(startedAt).Seconds())}
	if cred != nil {
		res.UID = cred.UID
		res.Token = "loaded"
		if cred.UpdatedAt != "" {
			res.UpdatedAt = cred.UpdatedAt
		}
	}
	httpx.OK200(w, res)
}

// handleCredentials requires POST + the X-BD-Token admin header, then replaces
// the credential file (10 timestamped backups are kept).
func (s *service) handleCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.Fail(w, 405, "POST only")
		return
	}
	admin := ""
	if raw, err := os.ReadFile(s.adminFile); err == nil {
		admin = strings.TrimSpace(string(raw))
	}
	if admin == "" {
		httpx.Fail(w, 500, msgAdminMissing)
		return
	}
	if r.Header.Get("X-BD-Token") != admin {
		httpx.Fail(w, 403, "invalid admin token")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		failErr(w, err)
		return
	}
	m := map[string]any{}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &m); err != nil {
			failErr(w, err)
			return
		}
	}
	if !truthy(m["uid"]) || !truthy(m["token"]) {
		httpx.Fail(w, 400, "需要 uid 与 token")
		return
	}
	now := time.Now().UTC()
	cred := &Credentials{
		UID:       asString(m["uid"]),
		Token:     asString(m["token"]),
		UpdatedAt: now.Format("2006-01-02T15:04:05.000Z"),
	}
	if truthy(m["devId"]) {
		cred.DevID = asString(m["devId"])
	}
	if err := s.creds.Save(cred, now); err != nil {
		failErr(w, err)
		return
	}
	s.profileMu.Lock()
	if s.profile != nil && s.profile.UID != cred.UID {
		s.profile = nil
	}
	s.profileMu.Unlock()
	s.notifyCheckIn()
	s.clearCommentsCache()
	httpx.OK200(w, struct {
		Updated bool   `json:"updated"`
		UID     string `json:"uid"`
		Token   string `json:"token"`
	}{true, cred.UID, previewToken(cred.Token)})
}

func previewToken(t string) string {
	if len(t) > 6 {
		t = t[:6]
	}
	return t + "…"
}

func failErr(w http.ResponseWriter, err error) {
	httpx.Fail(w, 500, err.Error())
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// numParam mirrors num(q.get(name), def): a numeric query value, otherwise the
// documented default (absent/empty values use the default).
func numParam(r *http.Request, name string, def float64) float64 {
	vals, ok := r.URL.Query()[name]
	if !ok || len(vals) == 0 {
		return def
	}
	if strings.TrimSpace(vals[0]) == "" {
		return def
	}
	n, ok := jsParseNumber(vals[0])
	if !ok {
		return def
	}
	return n
}

// musicIDParam mirrors num(q.get("musicId") || q.get("id"), 0) and the
// following falsy check.
func musicIDParam(r *http.Request) (float64, bool) {
	q := r.URL.Query()
	raw := q.Get("musicId")
	if raw == "" {
		raw = q.Get("id")
	}
	if raw == "" {
		return 0, false
	}
	n, ok := jsParseNumber(raw)
	if !ok || n == 0 {
		return 0, false
	}
	return n, true
}
