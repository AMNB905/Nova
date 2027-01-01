package qq

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
)

// Register mounts the QQ Music module on mux. Every route accepts any method
// (OPTIONS is handled by the app-wide middleware).
func Register(mux *http.ServeMux, d *deps.Deps) {
	s := &server{d: d}
	for _, p := range []string{
		"/qq/",
		"/qq/index.html",
		"/qq/api/health",
		"/qq/api/search",
		"/qq/api/hotkey",
		"/qq/api/song",
		"/qq/api/url",
		"/qq/api/qualities",
		"/qq/api/lyric",
		"/qq/api/climax",
		"/qq/api/mv/song",
		"/qq/api/mv/categories",
		"/qq/api/mv/list",
		"/qq/api/mv/info",
		"/qq/api/recognize",
		"/qq/api/daily",
		"/qq/api/newsong",
		"/qq/api/recommend",
		"/qq/api/feed",
		"/qq/api/similar",
		"/qq/api/relate",
		"/qq/api/wiki",
		"/qq/api/encyclopedia",
		"/qq/api/ai-similar",
		"/qq/api/cover",
		"/qq/api/playlist/search",
		"/qq/api/playlist/recommend",
		"/qq/api/playlist/categories",
		"/qq/api/playlist/category",
		"/qq/api/playlist/detail",
		"/qq/api/album/search",
		"/qq/api/album/detail",
		"/qq/api/singer/search",
		"/qq/api/singer",
		"/qq/api/singer/avatar",
		"/qq/api/singer/albums",
		"/qq/api/singer/songs",
		"/qq/api/singer/detail",
		"/qq/api/profile/playlists",
		"/qq/api/profile/favorites",
		"/qq/api/profile/info",
		"/qq/api/profile/favorite/playlists",
		"/qq/api/profile/favorite/albums",
		"/qq/api/profile/favorite/mvs",
		"/qq/api/login/qr",
		"/qq/api/login/check",
	} {
		mux.Handle(p, s)
	}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/qq")
	if rel == "" {
		rel = "/"
	}

	// Player page and health check bypass the device ticket, like PHP.
	if rel == "/" || rel == "/index.html" {
		s.servePage(w, r)
		return
	}
	if rel == "/api/health" {
		s.handleHealth(w, r)
		return
	}

	res := s.d.Guard.Verify(r, security.Options{Require: "device", Bucket: "qq"})
	if res == nil || !res.OK {
		security.Reject(w, res)
		return
	}

	if s.cacheableQuery(r.Method, rel) {
		s.cachedQuery(w, r, qqEndpoint(rel), func(ctx context.Context, out http.ResponseWriter) {
			s.dispatch(out, r.WithContext(ctx), rel)
		})
		return
	}
	s.dispatch(w, r, rel)
}

func (s *server) dispatch(w http.ResponseWriter, r *http.Request, rel string) {
	switch rel {
	case "/api/search":
		s.handleSearch(w, r)
	case "/api/hotkey":
		s.handleHotkey(w, r)
	case "/api/song":
		s.handleSong(w, r)
	case "/api/url":
		s.handleURL(w, r)
	case "/api/qualities":
		s.handleQualities(w, r)
	case "/api/lyric":
		s.handleLyric(w, r)
	case "/api/climax":
		s.handleClimax(w, r)
	case "/api/mv/song":
		s.handleMvSong(w, r)
	case "/api/mv/categories":
		s.handleMvCategories(w, r)
	case "/api/mv/list":
		s.handleMvList(w, r)
	case "/api/mv/info":
		s.handleMvInfo(w, r)
	case "/api/recognize":
		s.handleRecognize(w, r)
	case "/api/daily", "/api/newsong":
		s.handleDaily(w, r, rel == "/api/newsong")
	case "/api/recommend":
		s.handleRecommend(w, r)
	case "/api/feed":
		s.handleFeed(w, r)
	case "/api/similar":
		s.handleSimilarQQ(w, r)
	case "/api/relate":
		s.handleRelate(w, r)
	case "/api/wiki":
		s.handleWiki(w, r)
	case "/api/encyclopedia":
		s.handleEncyclopedia(w, r)
	case "/api/ai-similar":
		s.handleAiSimilar(w, r)
	case "/api/cover":
		s.handleCover(w, r)
	case "/api/playlist/search":
		s.handlePlaylistSearch(w, r)
	case "/api/playlist/recommend":
		s.handlePlaylistRecommend(w, r)
	case "/api/playlist/categories":
		s.handlePlaylistCategories(w, r)
	case "/api/playlist/category":
		s.handlePlaylistCategory(w, r)
	case "/api/playlist/detail":
		s.handlePlaylistDetail(w, r)
	case "/api/album/search":
		s.handleAlbumSearch(w, r)
	case "/api/album/detail":
		s.handleAlbumDetail(w, r)
	case "/api/singer/search":
		s.handleSingerSearch(w, r)
	case "/api/singer":
		s.handleSingerHomepage(w, r)
	case "/api/singer/avatar":
		s.handleSingerAvatar(w, r)
	case "/api/singer/albums":
		s.handleSingerAlbums(w, r)
	case "/api/singer/songs":
		s.handleSingerSongs(w, r)
	case "/api/singer/detail":
		s.handleSingerDetail(w, r)
	case "/api/profile/playlists":
		s.handleProfilePlaylists(w, r)
	case "/api/profile/favorites":
		s.handleProfileFavorites(w, r)
	case "/api/profile/info":
		s.handleProfileInfo(w, r)
	case "/api/profile/favorite/playlists":
		s.handleProfileFavPlaylists(w, r)
	case "/api/profile/favorite/albums":
		s.handleProfileFavAlbums(w, r)
	case "/api/profile/favorite/mvs":
		s.handleProfileFavMvs(w, r)
	case "/api/login/qr":
		s.handleLoginQR(w, r)
	case "/api/login/check":
		s.handleLoginCheck(w, r)
	default:
		httpx.Fail(w, 404, "接口不存在: "+rel)
	}
}

func setCORS(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, X-Am-App, X-Am-Ticket, X-Am-Ts, X-Am-Nonce, X-Am-Sign, Authorization")
}

// servePage serves the player page copied from the PHP module.
func (s *server) servePage(w http.ResponseWriter, r *http.Request) {
	s.pageOnce.Do(func() {
		path := filepath.Join(s.d.Cfg.DataDir, "qq", "index.html")
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			s.pageHTML = b
			s.pageOK = true
		}
	})
	setCORS(w)
	if !s.pageOK {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("QQ player page not found\n"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(s.pageHTML)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ip := httpx.ClientIP(r)
	n, err := s.d.KV.SlidingWindow(ctx, "sec:rate:ip:qq:health|"+ip, time.Now(), 60*time.Second)
	if err == nil && n > 6 {
		s.strikeIP(ctx, ip)
		security.Reject(w, &security.Result{OK: false, Code: 429, Msg: "健康检查请求过于频繁"})
		return
	}

	t0 := time.Now()
	latency := func() int {
		return int(math.Round(float64(time.Since(t0).Nanoseconds()) / 1e6))
	}
	cookieStr := s.cookieText(ctx)
	songs, err := s.search(ctx, cookieStr, "doll", 30)
	if err != nil {
		httpx.OK0(w, objOf("ok", false, "latencyMs", latency(), "detail", "断联 · "+err.Error()))
		return
	}
	artist := ""
	if len(songs) > 0 {
		artist = songs[0].Artist
	}
	if artist == "" {
		httpx.OK0(w, objOf("ok", false, "latencyMs", latency(), "detail", "断联 · 搜索无结果"))
		return
	}
	if !strings.Contains(artist, "菲菲公主") {
		httpx.OK0(w, objOf("ok", false, "latencyMs", latency(), "detail", "数据异常 · 首条作者「"+artist+"」"))
		return
	}
	ms := latency()
	httpx.OK0(w, objOf("ok", true, "latencyMs", ms, "detail", "延时 "+strconv.Itoa(ms)+" ms"))
}

// strikeIP mirrors security's strike accounting (same KV keys) so the health
// limiter can ban repeat offenders exactly like PHP.
func (s *server) strikeIP(ctx context.Context, ip string) {
	n, err := s.d.KV.Incr(ctx, "sec:strike:ip:"+ip, time.Hour)
	if err != nil {
		return
	}
	strikes := s.d.Cfg.Security.RateStrikes
	if strikes <= 0 {
		strikes = 5
	}
	if n >= int64(strikes) {
		ban := s.d.Cfg.Security.BanSeconds
		if ban <= 0 {
			ban = 900
		}
		_ = s.d.KV.Set(ctx, "sec:ban:ip:"+ip, strconv.FormatInt(time.Now().Unix()+int64(ban), 10), time.Duration(ban)*time.Second)
	}
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	kw := httpx.Q(r, "q")
	if kw == "" {
		httpx.Fail(w, 400, "缺少搜索关键词 q")
		return
	}
	n := 30
	if queryHas(r, "n") {
		n = httpx.Clamp(queryInt(r, "n"), 1, 60)
	}
	songs, err := s.search(r.Context(), s.cookieText(r.Context()), kw, n)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, songs)
}

func (s *server) handleHotkey(w http.ResponseWriter, r *http.Request) {
	num := 30
	if queryHas(r, "num") {
		num = httpx.Clamp(queryInt(r, "num"), 1, 30)
	}
	items, err := s.hotkey(r.Context(), s.cookieText(r.Context()), num)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handleSong(w http.ResponseWriter, r *http.Request) {
	mid := httpx.Q(r, "mid")
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	song, err := s.fetchSongDetail(r.Context(), s.cookieText(r.Context()), mid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, song)
}

func (s *server) handleURL(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mid := httpx.Q(r, "mid")
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	cookieStr := s.cookieText(ctx)
	song, err := s.fetchSongDetail(ctx, cookieStr, mid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	quality := httpx.QDefault(r, "quality", "auto")
	url, err := s.getDownloadURL(ctx, cookieStr, song, quality)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, objOf("url", url))
}

type qualityTier struct {
	Quality   string `json:"quality"`
	Label     string `json:"label"`
	Ext       string `json:"ext"`
	Available bool   `json:"available"`
}

func (s *server) handleQualities(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mid := httpx.Q(r, "mid")
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	cookieStr := s.cookieText(ctx)
	song, err := s.fetchSongDetail(ctx, cookieStr, mid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	urlMap, err := s.getAllQualityURLs(ctx, cookieStr, song)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}

	// 每档给一串候选前缀，按优先级取第一个有 purl 的探测：
	// 无损中兴常见 AI00 缺失、实际可用 F000/A000；只看 AI00 会误报「无损不可用」。
	prefixes := []struct {
		quality, label, ext string
		candidates          []string
	}{
		{"flac", "无损", "flac", []string{"AI00", "Q001", "Q000", "F000", "A000"}},
		{"320", "高品", "mp3", []string{"M800"}},
		{"128", "标准", "mp3", []string{"M500"}},
		{"aac", "流畅", "m4a", []string{"C400", "C320", "C200"}},
	}
	result := make([]qualityTier, len(prefixes)+1)
	var wg = make(chan struct{}, len(prefixes))
	for i, t := range prefixes {
		result[i] = qualityTier{Quality: t.quality, Label: t.label, Ext: t.ext}
		url := ""
		for _, cand := range t.candidates {
			if u := urlMap[cand]; u != "" {
				url = u
				break
			}
		}
		go func(i int, url string) {
			defer func() { wg <- struct{}{} }()
			if url != "" {
				result[i].Available = s.probeAudioURL(ctx, url)
			}
		}(i, url)
	}
	for i := 0; i < len(prefixes); i++ {
		<-wg
	}
	// 「自动」可播 = 任一档可播，无需再单独探一次，避免重复串行探测拖慢接口。
	autoAvailable := false
	for _, t := range result[:len(prefixes)] {
		if t.Available {
			autoAvailable = true
			break
		}
	}
	result[len(prefixes)] = qualityTier{Quality: "auto", Label: "自动", Ext: "auto", Available: autoAvailable}
	httpx.OK0(w, objOf("songs", result))
}

func (s *server) handleLyric(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mid := httpx.Q(r, "mid")
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	cookieStr := s.cookieText(ctx)
	song, err := s.fetchSongDetail(ctx, cookieStr, mid)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	lyric, err := s.getLyrics(ctx, cookieStr, song)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	// 兼容旧版客户端的 {code, data: "<LRC>"} 口径，额外附带结构化多语歌词。
	payload := map[string]any{"code": 0, "data": lyric.Original}
	if lyric.Translation != "" {
		payload["translationLrc"] = lyric.Translation
	}
	if lyric.Roman != "" {
		payload["romanLrc"] = lyric.Roman
	}
	httpx.JSON(w, http.StatusOK, payload)
}

func (s *server) handleCover(w http.ResponseWriter, r *http.Request) {
	url := httpx.Q(r, "url")
	if url == "" {
		httpx.Fail(w, 400, "缺少 url")
		return
	}
	if !reHTTPPrefix.MatchString(url) {
		httpx.Fail(w, 400, "非法 url")
		return
	}
	body, err := s.get(r.Context(), url, map[string]string{
		"Referer":    "https://y.qq.com/",
		"User-Agent": "Mozilla/5.0 Chrome/119",
	})
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	setCORS(w)
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

/* ---------- small helpers ---------- */

func errParse(msg string) error { return errors.New(msg) }

func itoa(n int) string { return strconv.Itoa(n) }

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func randomDigits() string {
	return strconv.FormatInt(1000000000+rand.Int63n(9000000000), 10)
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func setCookieHeader(headers map[string]string, cookieStr string) {
	if cookieStr != "" {
		headers["Cookie"] = cookieStr
	}
}

func phpStrDefault(v any, def string) string {
	if !jisset(v) {
		return def
	}
	return jstr(v)
}

// queryHas reports whether the raw query string carries the key (isset()).
func queryHas(r *http.Request, name string) bool {
	_, ok := r.URL.Query()[name]
	return ok
}

// queryInt mimics (int)$q[name] for a present key (empty string -> 0).
func queryInt(r *http.Request, name string) int {
	vs, ok := r.URL.Query()[name]
	if !ok || len(vs) == 0 {
		return 0
	}
	return int(phpLeadingInt(vs[0]))
}

// queryIntDefault mirrors (int)($q[name] ?? def).
func queryIntDefault(r *http.Request, name string, def int) int {
	if !queryHas(r, name) {
		return def
	}
	return queryInt(r, name)
}
