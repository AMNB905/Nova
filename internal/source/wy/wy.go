package wy

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

// Register mounts the Netease Cloud Music module under /wy.
func Register(mux *http.ServeMux, d *deps.Deps) {
	rt := &router{d: d}
	mux.HandleFunc("/wy/api/health", rt.health)
	mux.HandleFunc("/wy/api/search", rt.search)
	mux.HandleFunc("/wy/api/singer/search", rt.artistSearchHandler)
	mux.HandleFunc("/wy/api/singer", rt.artistHomeHandler)
	mux.HandleFunc("/wy/api/singer/avatar", rt.artistAvatarHandler)
	mux.HandleFunc("/wy/api/singer/albums", rt.artistAlbumsHandler)
	mux.HandleFunc("/wy/api/singer/songs", rt.artistSongsHandler)
	mux.HandleFunc("/wy/api/singer/detail", rt.artistDetailHandler)
	// artist 是逆向服务的原始命名，保留别名方便直接迁移。
	mux.HandleFunc("/wy/api/artist/search", rt.artistSearchHandler)
	mux.HandleFunc("/wy/api/artist", rt.artistHomeHandler)
	mux.HandleFunc("/wy/api/artist/avatar", rt.artistAvatarHandler)
	mux.HandleFunc("/wy/api/artist/albums", rt.artistAlbumsHandler)
	mux.HandleFunc("/wy/api/artist/songs", rt.artistSongsHandler)
	mux.HandleFunc("/wy/api/artist/detail", rt.artistDetailHandler)
	mux.HandleFunc("/wy/api/url", rt.url)
	mux.HandleFunc("/wy/api/qualities", rt.qualities)
	mux.HandleFunc("/wy/api/account", rt.account)
	mux.HandleFunc("/wy/api/lyric", rt.lyric)
	mux.HandleFunc("/wy/api/climax", rt.climax)
	mux.HandleFunc("/wy/api/user/playlists", rt.userPlaylists)
	mux.HandleFunc("/wy/api/playlist", rt.playlist)
	mux.HandleFunc("/wy/api/similar", rt.similar)
	mux.HandleFunc("/wy/api/recommend/daily", rt.recommendDaily)
	mux.HandleFunc("/wy/api/recommend/feed", rt.recommendFeed)
	mux.HandleFunc("/wy/api/feed", rt.feed)
	mux.HandleFunc("/wy/api/recommend/homepage", rt.recommendHomepage)
	mux.HandleFunc("/wy/api/detail", rt.songDetails)
	mux.HandleFunc("/wy/api/encyclopedia", rt.encyclopedia)
	mux.HandleFunc("/wy/api/lyric/full", rt.lyricFull)
	mux.HandleFunc("/wy/api/wiki", rt.wiki)
	mux.HandleFunc("/wy/api/login/qr", rt.loginQR)
	mux.HandleFunc("/wy/api/login/qr/status", rt.loginQRStatus)
	mux.HandleFunc("/wy/api/login/qr/img", rt.loginQRImg)
	// Standalone scripts in the PHP directory (served directly, not via index.php).
	mux.HandleFunc("/wy/hot.php", rt.hot)
	mux.HandleFunc("/wy/suggest.php", rt.suggest)
	mux.HandleFunc("/wy/keyword.php", rt.keyword)
	mux.HandleFunc("/wy/", rt.notFound)
}

type router struct{ d *deps.Deps }

// ---------------------------------------------------------------------------
// Shared plumbing
// ---------------------------------------------------------------------------

func corsPreflight(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodOptions {
		return false
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, X-Token, Authorization, X-Upload-Token")
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (rt *router) guard(w http.ResponseWriter, r *http.Request, bucket string) bool {
	res := rt.d.Guard.Verify(r, security.Options{Require: "device", Bucket: bucket})
	if !res.OK {
		security.Reject(w, res)
		return false
	}
	return true
}

func (rt *router) serviceCookie(r *http.Request) string {
	return rt.d.Cookies.Get(r.Context(), cookie.WY)
}

// serveCachedJSON keeps the device guard in each route ahead of this helper.
// Query values (including any cookie override) and the effective server
// credential are fingerprinted before forming the key, so raw values never
// appear in Redis keys or local cache maps.
func (rt *router) serveCachedJSON(w http.ResponseWriter, r *http.Request, endpoint, credential string, load func(http.ResponseWriter, *http.Request)) {
	if r.Method != http.MethodGet {
		load(w, r)
		return
	}
	key := cache.ResultKey("wy:"+endpoint,
		cache.QueryFingerprint(r.URL.Query()),
		cache.CredentialFingerprint(credential),
		cache.CredentialFingerprint(strings.TrimSpace(r.URL.Query().Get("cookie"))),
	)
	cache.ServeJSONResult(r.Context(), rt.d.KV, key, cache.ResultTTL, w, func(ctx context.Context, out http.ResponseWriter) {
		load(out, r.WithContext(ctx))
	})
}

func (rt *router) qrCookie(r *http.Request) string {
	return rt.d.Cookies.Get(r.Context(), cookie.WYQR)
}

// loginCookie mirrors index.php::$loginCookies (QR cookie first, then server).
func (rt *router) loginCookie(r *http.Request) string {
	if qr := rt.qrCookie(r); qr != "" {
		return qr
	}
	return rt.serviceCookie(r)
}

// loginCookieWithOverride handles the request-level cookie override.
func loginCookieWithOverride(r *http.Request, fallback string) string {
	if raw := strings.TrimSpace(r.URL.Query().Get("cookie")); raw != "" {
		return raw
	}
	return fallback
}

// ---------------------------------------------------------------------------
// /api/health
// ---------------------------------------------------------------------------

type healthOut struct {
	OK           bool    `json:"ok"`
	LatencyMs    int64   `json:"latencyMs"`
	AudioSeconds float64 `json:"audioSeconds"`
	Detail       string  `json:"detail"`
}

// healthAllowed ports the 6/min/IP health limiter (sec_rate_hit + sec_strike).
func (rt *router) healthAllowed(w http.ResponseWriter, r *http.Request) bool {
	ctx := r.Context()
	ip := httpx.ClientIP(r)
	n, err := rt.d.KV.SlidingWindow(ctx, "sec:rate:ip:"+"wy:health|"+ip, time.Now(), 60*time.Second)
	if err != nil || n <= 6 {
		return true
	}
	strikes := 5
	banSeconds := 900
	if rt.d.Cfg != nil {
		if rt.d.Cfg.Security.RateStrikes > 0 {
			strikes = rt.d.Cfg.Security.RateStrikes
		}
		if rt.d.Cfg.Security.BanSeconds > 0 {
			banSeconds = rt.d.Cfg.Security.BanSeconds
		}
	}
	if cnt, err := rt.d.KV.Incr(ctx, "sec:strike:ip:"+ip, time.Hour); err == nil && cnt >= int64(strikes) {
		_ = rt.d.KV.Set(ctx, "sec:ban:ip:"+ip,
			strconv.FormatInt(time.Now().Unix()+int64(banSeconds), 10), time.Duration(banSeconds)*time.Second)
	}
	httpx.JSON(w, http.StatusTooManyRequests, map[string]any{"code": 429, "msg": "健康检查请求过于频繁"})
	return false
}

func (rt *router) health(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.healthAllowed(w, r) {
		return
	}
	httpx.OK0(w, rt.runHealth(r))
}

func (rt *router) runHealth(r *http.Request) healthOut {
	ctx := r.Context()
	start := time.Now()
	latency := func() int64 { return int64(math.Round(time.Since(start).Seconds() * 1000)) }
	fail := func(detail string) healthOut {
		return healthOut{OK: false, LatencyMs: latency(), AudioSeconds: 0, Detail: detail}
	}

	svc := rt.serviceCookie(r)
	searchJar := svc
	if qr := rt.qrCookie(r); qr != "" {
		searchJar = qr
	}
	songs, _, err := newClient(ctx, rt.d, searchJar).search("雨过后的风景", 1, 0)
	if err != nil {
		return fail("断联 · " + err.Error())
	}
	if len(songs) == 0 || phpEmpty(songs[0].id) {
		return fail("断联 · 搜索无结果")
	}
	// Playback parity: the anchor URL probe uses the server cookie.
	songURL, err := newClient(ctx, rt.d, svc).songURL(songs[0].id, "standard")
	if err != nil {
		return fail("断联 · " + err.Error())
	}
	if songURL == "" {
		return fail("断联 · 未取得播放直链")
	}
	sec, ok := probeAudioSeconds(ctx, rt.d.Up, songURL)
	if !ok {
		return fail("异常 · 音频时长无法解析")
	}
	trial := sec <= 30
	secText := ""
	if sec >= 100 {
		secText = strconv.Itoa(int(sec)/60) + " 分 " + strconv.Itoa(int(sec)%60) + " 秒"
	} else {
		secText = strconv.FormatFloat(sec, 'f', 1, 64) + " 秒"
	}
	detail := "正常 · 音频 " + secText
	if trial {
		detail = "音源失效 · 仅试听片段 " + secText
	}
	return healthOut{
		OK:           !trial,
		LatencyMs:    latency(),
		AudioSeconds: math.Round(sec*10) / 10,
		Detail:       detail,
	}
}

// ---------------------------------------------------------------------------
// /api/search and track mapping
// ---------------------------------------------------------------------------

type trackOut struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int64  `json:"duration"`
	Size     int64  `json:"size"`
	Bitrate  int64  `json:"bitrate"`
	Cover    string `json:"cover"`
	Link     string `json:"link"`
	Source   string `json:"source"`
}

func searchTrackOut(s searchSong) trackOut {
	return trackOut{
		ID:       s.id,
		Name:     s.name,
		Artist:   s.artists,
		Album:    s.album,
		Duration: s.duration / 1000,
		Size:     0,
		Bitrate:  0,
		Cover:    wyHDImage(s.picURL),
		Link:     "https://music.163.com/song?id=" + s.id,
		Source:   "netease",
	}
}

func normalizeTrackOut(s map[string]any) trackOut {
	id := sget(s, "id")
	return trackOut{
		ID:       id,
		Name:     sget(s, "name"),
		Artist:   sget(s, "artists"),
		Album:    sget(s, "album"),
		Duration: iget(s, "duration") / 1000,
		Size:     0,
		Bitrate:  0,
		Cover:    wyHDImage(sget(s, "picUrl")),
		Link:     "https://music.163.com/song?id=" + id,
		Source:   "netease",
	}
}

func (rt *router) search(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	kw := httpx.Q(r, "q")
	if kw == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少搜索关键词 q")
		return
	}
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "search", credential, func(w http.ResponseWriter, r *http.Request) {
		songs, _, err := newClient(r.Context(), rt.d, credential).search(kw, 30, 0)
		if err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		list := make([]trackOut, 0, len(songs))
		for _, s := range songs {
			list = append(list, searchTrackOut(s))
		}
		httpx.OK0(w, list)
	})
}

// ---------------------------------------------------------------------------
// /api/url and /api/qualities
// ---------------------------------------------------------------------------

type urlOut struct {
	URL string `json:"url"`
}

func levelOf(quality string) string {
	switch quality {
	case "flac":
		return "lossless"
	case "320":
		return "exhigh"
	case "128":
		return "standard"
	case "aac":
		return "standard"
	default:
		return "standard"
	}
}

func (rt *router) url(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	quality := httpx.QDefault(r, "quality", "auto")
	cl := newClient(r.Context(), rt.d, rt.serviceCookie(r))
	songURL := ""
	if quality == "auto" {
		for _, lv := range []string{"hires", "lossless", "exhigh", "standard"} {
			u, err := cl.songURL(id, lv)
			if err != nil {
				httpx.Fail(w, http.StatusInternalServerError, err.Error())
				return
			}
			if u != "" {
				songURL = u
				break
			}
		}
	} else {
		u, err := cl.songURL(id, levelOf(quality))
		if err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		songURL = u
	}
	httpx.OK0(w, urlOut{URL: songURL})
}

type qualityItem struct {
	Quality   string `json:"quality"`
	Label     string `json:"label"`
	Ext       string `json:"ext"`
	Available bool   `json:"available"`
}

type qualityOut struct {
	Songs []qualityItem `json:"songs"`
}

func (rt *router) qualities(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	cl := newClient(r.Context(), rt.d, rt.serviceCookie(r))

	losslessRaw, err := cl.musicURL(id, "lossless")
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	losslessURL, losslessBR := firstURLAndBR(losslessRaw)

	exhighRaw, err := cl.musicURL(id, "exhigh")
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	exhighURL, exhighBR := firstURLAndBR(exhighRaw)

	stdURL, err := cl.songURL(id, "standard")
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}

	flacAvail := losslessURL != "" && losslessBR > 400000
	mp3Avail := exhighURL != "" && exhighBR > 200000
	stdAvail := stdURL != ""
	httpx.OK0(w, qualityOut{Songs: []qualityItem{
		{Quality: "flac", Label: "无损", Ext: "flac", Available: flacAvail},
		{Quality: "320", Label: "高品", Ext: "mp3", Available: mp3Avail},
		{Quality: "128", Label: "标准", Ext: "mp3", Available: stdAvail},
		{Quality: "aac", Label: "流畅", Ext: "m4a", Available: stdAvail},
		{Quality: "auto", Label: "自动", Ext: "auto", Available: flacAvail || mp3Avail || stdAvail},
	}})
}

// ---------------------------------------------------------------------------
// /api/account
// ---------------------------------------------------------------------------

type accountOut struct {
	LoggedIn bool    `json:"loggedIn"`
	UID      *string `json:"uid,omitempty"`
	Nickname *string `json:"nickname,omitempty"`
	Avatar   *string `json:"avatar,omitempty"`
}

func (rt *router) account(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	raw := loginCookieWithOverride(r, rt.serviceCookie(r))
	if !baseJar().mergeRaw(raw).has("MUSIC_U") {
		httpx.OK0(w, accountOut{LoggedIn: false})
		return
	}
	info := newClient(r.Context(), rt.d, raw).fetchAccountInfo()
	if info == nil {
		httpx.OK0(w, accountOut{LoggedIn: false})
		return
	}
	uid := strVal(info["uid"])
	nick := strVal(info["nickname"])
	avatar := wyHDImage(strVal(info["avatarUrl"]))
	httpx.OK0(w, accountOut{LoggedIn: true, UID: &uid, Nickname: &nick, Avatar: &avatar})
}

// ---------------------------------------------------------------------------
// /api/lyric
// ---------------------------------------------------------------------------

func (rt *router) lyric(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "lyric", credential, func(w http.ResponseWriter, r *http.Request) {
		lrc, err := newClient(r.Context(), rt.d, credential).lyric(id)
		if err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpx.OK0(w, lrc)
	})
}

// ---------------------------------------------------------------------------
// /api/user/playlists and /api/playlist
// ---------------------------------------------------------------------------

type playlistItemOut struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	TrackCount  int64  `json:"track_count"`
	PlayCount   int64  `json:"play_count"`
	Creator     string `json:"creator"`
	Description string `json:"description"`
	IsLike      bool   `json:"is_like"`
	Link        string `json:"link"`
}

type playlistsOut struct {
	UID       string            `json:"uid"`
	More      bool              `json:"more"`
	Playlists []playlistItemOut `json:"playlists"`
}

func (rt *router) userPlaylists(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	uid := httpx.Q(r, "uid")
	if uid == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少用户 id")
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 30), 1, 100)
	offset := httpx.Int(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	list, more, err := newClient(r.Context(), rt.d, rt.loginCookie(r)).
		userPlaylists(uid, int64(limit), int64(offset))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := playlistsOut{UID: uid, More: more, Playlists: make([]playlistItemOut, 0, len(list))}
	for _, p := range list {
		out.Playlists = append(out.Playlists, playlistItemOut{
			Source:      "netease",
			ID:          p.id,
			Name:        p.name,
			Cover:       p.cover,
			TrackCount:  p.trackCount,
			PlayCount:   p.playCount,
			Creator:     p.creator,
			Description: p.description,
			IsLike:      p.isLike,
			Link:        p.link,
		})
	}
	httpx.OK0(w, out)
}

type playlistOut struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Cover       string     `json:"cover"`
	Creator     string     `json:"creator"`
	TrackCount  int64      `json:"track_count"`
	PlayCount   int64      `json:"play_count"`
	Description string     `json:"description"`
	IsLike      bool       `json:"is_like"`
	Tracks      []trackOut `json:"tracks"`
}

func (rt *router) playlist(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌单 id")
		return
	}
	// meta=1 / offset+limit：给「边取边显示封面」用。
	// meta 只回歌单本身（一次 detail 请求，几百毫秒），分页只回该段曲目，
	// 客户端拿到 meta 就能先把封面画出来，再按页把歌一首首填进去。
	if httpx.Q(r, "meta") == "1" || httpx.Q(r, "offset") != "" || httpx.Q(r, "limit") != "" {
		rt.playlistPaged(w, r, id)
		return
	}
	info, err := newClient(r.Context(), rt.d, rt.loginCookie(r)).playlistDetail(id)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if info == nil {
		httpx.Fail(w, http.StatusNotFound, "歌单不存在或获取失败")
		return
	}
	tracks := make([]trackOut, 0)
	for _, it := range lget(info, "tracks") {
		if song, ok := it.(map[string]any); ok {
			tracks = append(tracks, normalizeTrackOut(song))
		}
	}
	httpx.OK0(w, playlistOut{
		ID:          sget(info, "id"),
		Name:        sget(info, "name"),
		Cover:       wyHDImage(sget(info, "coverImgUrl")),
		Creator:     sget(info, "creator"),
		TrackCount:  iget(info, "trackCount"),
		PlayCount:   iget(info, "playCount"),
		Description: sget(info, "description"),
		IsLike:      phpBool(info["is_like"]),
		Tracks:      tracks,
	})
}

// playlistPaged 是 playlist 的轻量分支：meta=1 只回元信息（顺带前 4 首，够画封面），
// limit/offset 只回该段曲目。
func (rt *router) playlistPaged(w http.ResponseWriter, r *http.Request, id string) {
	cl := newClient(r.Context(), rt.d, rt.loginCookie(r))
	info, ids, err := cl.playlistLight(id)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if info == nil {
		httpx.Fail(w, http.StatusNotFound, "歌单不存在或获取失败")
		return
	}
	out := playlistOut{
		ID:          sget(info, "id"),
		Name:        sget(info, "name"),
		Cover:       wyHDImage(sget(info, "coverImgUrl")),
		Creator:     sget(info, "creator"),
		TrackCount:  iget(info, "trackCount"),
		PlayCount:   iget(info, "playCount"),
		Description: sget(info, "description"),
		IsLike:      phpBool(info["is_like"]),
		Tracks:      make([]trackOut, 0),
	}
	if out.TrackCount == 0 {
		out.TrackCount = int64(len(ids))
	}
	if httpx.Q(r, "meta") == "1" {
		// detail 自带的那几首（若上游给了）——客户端拿它们先铺两侧封面
		for _, it := range lget(info, "tracks") {
			if len(out.Tracks) >= 4 {
				break
			}
			if song, ok := it.(map[string]any); ok {
				out.Tracks = append(out.Tracks, normalizeTrackOut(song))
			}
		}
		httpx.OK0(w, out)
		return
	}

	offset, _ := strconv.Atoi(httpx.Q(r, "offset"))
	limit, _ := strconv.Atoi(httpx.Q(r, "limit"))
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	if offset < len(ids) {
		end := offset + limit
		if end > len(ids) {
			end = len(ids)
		}
		for _, song := range cl.songsDetailBatch(ids[offset:end]) {
			if s, ok := song.(map[string]any); ok {
				out.Tracks = append(out.Tracks, normalizeTrackOut(s))
			}
		}
	}
	httpx.OK0(w, out)
}

// ---------------------------------------------------------------------------
// QR login
// ---------------------------------------------------------------------------

type qrOut struct {
	Unikey  string `json:"unikey"`
	Qrurl   string `json:"qrurl"`
	Channel string `json:"channel"`
	Img     string `json:"img"`
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); strings.Contains(strings.ToLower(proto), "https") {
		return "https"
	}
	return "http"
}

func (rt *router) loginQR(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	qr, err := newClient(r.Context(), rt.d, rt.serviceCookie(r)).loginQrUnikey()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	prefix := strings.TrimSuffix(r.URL.Path, "/api/login/qr")
	base := requestScheme(r) + "://" + r.Host + prefix + "/"
	httpx.OK0(w, qrOut{
		Unikey:  qr.unikey,
		Qrurl:   qr.qrurl,
		Channel: qr.channel,
		Img:     base + "api/login/qr/img?key=" + url.QueryEscape(qr.unikey),
	})
}

type qrStatusOut struct {
	Code       int     `json:"code"`
	Message    string  `json:"message"`
	Nickname   *string `json:"nickname,omitempty"`
	AvatarURL  *string `json:"avatarUrl,omitempty"`
	UID        *string `json:"uid,omitempty"`
	Saved      *bool   `json:"saved,omitempty"`
	CookieHint *string `json:"cookieHint,omitempty"`
	Cookie     *string `json:"cookie,omitempty"`
}

func cookieLines(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case []any:
		for _, it := range x {
			out = append(out, strVal(it))
		}
	case string:
		if strings.TrimSpace(x) != "" {
			out = append(out, x)
		}
	}
	return out
}

// qrCookieRaw mirrors index.php: take each Set-Cookie's leading k=v segment.
func qrCookieRaw(lines []string) string {
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		seg := strings.TrimSpace(line)
		if i := strings.IndexByte(seg, ';'); i >= 0 {
			seg = seg[:i]
		}
		parts = append(parts, strings.TrimSpace(seg))
	}
	return strings.TrimRight(strings.Join(parts, "; "), "; ")
}

// cookieStringFromLines mirrors index.php::cookieStringFromArray.
func cookieStringFromLines(lines []string) string {
	jar := &cookieJar{vals: map[string]string{}}
	for _, line := range lines {
		seg := strings.TrimSpace(line)
		if i := strings.IndexByte(seg, ';'); i >= 0 {
			seg = seg[:i]
		}
		seg = strings.TrimSpace(seg)
		eq := strings.IndexByte(seg, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(seg[:eq])
		v := strings.TrimSpace(seg[eq+1:])
		if k == "" || v == "" {
			continue
		}
		jar.set(k, v)
	}
	if len(jar.order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(jar.order))
	for _, k := range jar.order {
		parts = append(parts, k+"="+jar.vals[k])
	}
	return strings.Join(parts, "; ")
}

func (rt *router) loginQRStatus(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	key := httpx.Q(r, "key")
	if key == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少 key")
		return
	}
	j, err := newClient(r.Context(), rt.d, rt.serviceCookie(r)).loginQrCheck(key)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	code := int(intVal(j["code"]))
	data := qrStatusOut{Code: code, Message: sget(j, "message")}
	lines := cookieLines(j["cookie"])
	if code == 803 || (code == 200 && len(lines) > 0) {
		// A device login is personal. Administrators may explicitly promote a
		// returned cookie via System, but this endpoint never writes globals.
		nick := sget(j, "nickname")
		avatar := wyHDImage(sget(j, "avatarUrl"))
		uid := sget(j, "uid")
		saved := false
		hint := "仅返回本次扫码 Cookie，未修改服务器全局凭据"
		ck := cookieStringFromLines(lines)
		data.Nickname = &nick
		data.AvatarURL = &avatar
		data.UID = &uid
		data.Saved = &saved
		data.CookieHint = &hint
		data.Cookie = &ck
	}
	httpx.OK0(w, data)
}

func (rt *router) loginQRImg(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	key := httpx.Q(r, "key")
	if key == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少 key")
		return
	}
	target := "https://api.qrserver.com/v1/create-qr-code/?data=" +
		url.QueryEscape("https://music.163.com/login?codekey="+key) + "&size=300x300"
	resp, err := rt.d.Up.DoRetry(r.Context(), upstream.Request{
		Method:  http.MethodGet,
		URL:     target,
		Headers: map[string]string{"User-Agent": "Mozilla/5.0"},
		Timeout: 15 * time.Second,
	})
	if err != nil || resp.Status != http.StatusOK || len(resp.Body) < 100 {
		httpx.Fail(w, http.StatusBadGateway, "二维码生成失败")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Cache-Control", "no-store")
	h.Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(resp.Body)
}

func (rt *router) notFound(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	// index.php runs sec_guard before the router switch, so unknown paths are
	// also gated by the device ticket.
	if !rt.guard(w, r, "wy") {
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/wy")
	if path == "" {
		path = "/"
	}
	httpx.Fail(w, http.StatusNotFound, "接口不存在: "+path)
}
