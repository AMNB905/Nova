package sy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/upstream"
)

// Netease home feeds, ported from sy/netease_recommend.php.
const (
	neUA      = "Mozilla/5.0 (Linux; Android 10; NeriPlayer) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Mobile Safari/537.36"
	neTimeout = 15 * time.Second
)

type neSong struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Artist     string  `json:"artist"`
	Album      string  `json:"album"`
	AlbumID    int64   `json:"albumId"`
	DurationMs int64   `json:"durationMs"`
	CoverURL   *string `json:"coverUrl"`
	ChannelID  string  `json:"channelId"`
	AudioID    string  `json:"audioId"`
}

type nePlaylist struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	PicURL     string `json:"picUrl"`
	PlayCount  int64  `json:"playCount"`
	TrackCount int64  `json:"trackCount"`
}

type neDailyPlaylist struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	PicURL     string `json:"picUrl"`
	PlayCount  int64  `json:"playCount"`
	TrackCount int64  `json:"trackCount"`
	Creator    string `json:"creator"`
}

type neResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	Items   any    `json:"items"`
	Message string `json:"message"`
}

type neKeywordResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	Keyword string `json:"keyword"`
	Items   any    `json:"items"`
	Message string `json:"message"`
}

type neDetailResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	ID      string `json:"id"`
	Items   any    `json:"items"`
	Message string `json:"message"`
}

type neURLResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	ID      string `json:"id"`
	URL     string `json:"url"`
	BR      int    `json:"br"`
	Message string `json:"message"`
}

type neToplistResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Items   any    `json:"items"`
	Message string `json:"message"`
}

type neCatResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	Cat     string `json:"cat"`
	Items   any    `json:"items"`
	Message string `json:"message"`
}

type neMsgResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type neUsageResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Usage   string `json:"usage"`
}

type neErrResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Type    string `json:"type"`
}

// formParam reads a parameter the way PHP's $_REQUEST does: GET first, then the
// raw (urlencoded) request body.
func formParam(r *http.Request, key string) string {
	if v := r.URL.Query().Get(key); v != "" {
		return v
	}
	if body := httpx.Body(r); len(body) > 0 {
		if vals, err := url.ParseQuery(string(body)); err == nil {
			return vals.Get(key)
		}
	}
	return ""
}

func clampLimit(r *http.Request, key string, def, lo, hi int) int {
	n := def
	if raw := strings.TrimSpace(formParam(r, key)); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			n = v
		} else {
			n = 0
		}
	}
	return httpx.Clamp(n, lo, hi)
}

func csrfFromCookie(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "__csrf=") {
			return part[len("__csrf="):]
		}
	}
	return ""
}

// weapi performs an encrypted weapi POST.
func (h *handlers) weapi(ctx context.Context, target string, payload any, cookie string) (map[string]any, error) {
	jsonBody, err := phpJSON(payload)
	if err != nil {
		return nil, err
	}
	if payload == nil {
		jsonBody = []byte("{}")
	}
	fields, err := weapiEncrypt(jsonBody)
	if err != nil {
		return nil, err
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	full := target + sep + "csrf_token=" + url.QueryEscape(csrfFromCookie(cookie))
	form := url.Values{}
	form.Set("params", fields["params"])
	form.Set("encSecKey", fields["encSecKey"])

	headers := map[string]string{
		"Accept":          "*/*",
		"Accept-Language": "zh-CN,zh-Hans;q=0.9",
		"Connection":      "keep-alive",
		"Referer":         "https://music.163.com",
		"Host":            "music.163.com",
		"User-Agent":      neUA,
		"Content-Type":    "application/x-www-form-urlencoded",
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	return h.neDo(ctx, full, []byte(form.Encode()), headers)
}

// plainAPI performs the unencrypted api/v6 form POST.
func (h *handlers) plainAPI(ctx context.Context, target string, params [][2]string, cookie string) (map[string]any, error) {
	form := url.Values{}
	for _, kv := range params {
		form.Set(kv[0], kv[1])
	}
	headers := map[string]string{
		"Accept":          "*/*",
		"Accept-Language": "zh-CN,zh-Hans;q=0.9",
		"Connection":      "keep-alive",
		"Referer":         "https://music.163.com",
		"Host":            "music.163.com",
		"User-Agent":      neUA,
		"Content-Type":    "application/x-www-form-urlencoded",
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	return h.neDo(ctx, target, []byte(form.Encode()), headers)
}

func (h *handlers) neDo(ctx context.Context, target string, body []byte, headers map[string]string) (map[string]any, error) {
	resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method:  http.MethodPost,
		URL:     target,
		Body:    body,
		Headers: headers,
		Timeout: neTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("网络错误: %v", err)
	}
	raw := string(resp.Body)
	if resp.Status >= 400 {
		return nil, fmt.Errorf("网易云 HTTP %d: %s", resp.Status, truncateRunes(raw, 300))
	}
	var root map[string]any
	if json.Unmarshal(resp.Body, &root) != nil || root == nil {
		preview := strings.Join(strings.Fields(raw), " ")
		if len(preview) > 300 {
			preview = preview[:300]
		}
		return nil, fmt.Errorf("网易云响应不是 JSON (http=%d, content-type=%s): %s",
			resp.Status, resp.Header.Get("Content-Type"), preview)
	}
	return root, nil
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// preheat mirrors netease_preheat_personalized_session.
func (h *handlers) preheat(ctx context.Context, cookie string) {
	if cookie == "" {
		return
	}
	_, _ = h.weapi(ctx, "https://music.163.com/weapi/nuser/account/get", nil, cookie)
}

func neSongFrom(obj map[string]any) neSong {
	artists := getArr(obj, "ar")
	if artists == nil {
		artists = getArr(obj, "artists")
	}
	names := make([]string, 0, 2)
	for _, a := range artists {
		if name := getStr(jmap(a), "name"); name != "" {
			names = append(names, name)
		}
	}
	album := getMap(obj, "al")
	if album == nil {
		album = getMap(obj, "album")
	}
	id := int64(getInt(obj, "id"))
	return neSong{
		ID:         id,
		Name:       getStr(obj, "name"),
		Artist:     strings.Join(names, " / "),
		Album:      getStr(album, "name"),
		AlbumID:    int64(getInt(album, "id")),
		DurationMs: int64(getInt(obj, "dt")),
		CoverURL:   coverPtr(getStr(album, "picUrl")),
		ChannelID:  "netease",
		AudioID:    strconv.FormatInt(id, 10),
	}
}

func coverPtr(s string) *string {
	if s == "" {
		return nil
	}
	v := strings.ReplaceAll(s, "http://", "https://")
	return &v
}

// parseSearchSongs mirrors parse_search_songs()/parse_song_list().
func parseSearchSongs(songs []any) []neSong {
	out := make([]neSong, 0, len(songs))
	for _, raw := range songs {
		obj := jmap(raw)
		if obj == nil {
			continue
		}
		out = append(out, neSongFrom(obj))
	}
	return out
}

// parseHomeSongs mirrors parse_home_songs().
func parseHomeSongs(songs []any) []neSong {
	out := make([]neSong, 0, len(songs))
	for _, raw := range songs {
		container := jmap(raw)
		if container == nil {
			continue
		}
		song := container
		if inner := getMap(container, "song"); inner != nil {
			song = inner
		}
		id := int64(getInt(song, "id"))
		name := getStr(song, "name")
		if id <= 0 || name == "" {
			continue
		}
		album := getMap(song, "al")
		if album == nil {
			album = getMap(song, "album")
		}
		if album == nil {
			album = map[string]any{}
		}
		cover := getStr(album, "picUrl")
		if cover == "" {
			cover = getStr(album, "picUrl_str")
		}
		if cover == "" {
			cover = getStr(container, "picUrl")
		}
		if cover == "" {
			cover = getStr(container, "coverUrl")
		}
		dur := getInt(song, "dt")
		if dur == 0 {
			dur = getInt(song, "duration")
		}
		artists := getArr(song, "ar")
		if artists == nil {
			artists = getArr(song, "artists")
		}
		names := make([]string, 0, 2)
		for _, a := range artists {
			if n := getStr(jmap(a), "name"); n != "" {
				names = append(names, n)
			}
		}
		out = append(out, neSong{
			ID:         id,
			Name:       name,
			Artist:     strings.Join(names, " / "),
			Album:      getStr(album, "name"),
			AlbumID:    int64(getInt(album, "id")),
			DurationMs: int64(dur),
			CoverURL:   coverPtr(cover),
			ChannelID:  "netease",
			AudioID:    strconv.FormatInt(id, 10),
		})
	}
	return out
}

func parseDailyPlaylists(playlists []any) []neDailyPlaylist {
	out := make([]neDailyPlaylist, 0, len(playlists))
	for _, raw := range playlists {
		pl := jmap(raw)
		if pl == nil {
			continue
		}
		id := int64(getInt(pl, "id"))
		name := getStr(pl, "name")
		if id <= 0 || name == "" {
			continue
		}
		pic := getStr(pl, "picUrl")
		if pic == "" {
			pic = getStr(pl, "coverImgUrl")
		}
		play := getInt(pl, "playCount")
		if play == 0 {
			play = getInt(pl, "playcount")
		}
		track := getInt(pl, "trackCount")
		if track == 0 {
			track = getInt(pl, "songCount")
		}
		out = append(out, neDailyPlaylist{
			ID:         id,
			Name:       name,
			PicURL:     strings.ReplaceAll(pic, "http://", "https://"),
			PlayCount:  int64(play),
			TrackCount: int64(track),
			Creator:    getStr(getMap(pl, "creator"), "nickname"),
		})
	}
	return out
}

func parseRecommendPlaylists(root map[string]any) ([]nePlaylist, error) {
	if getInt(root, "code") != 200 {
		return nil, fmt.Errorf("api_code=%s", apiCode(root))
	}
	out := make([]nePlaylist, 0, 30)
	for _, raw := range getArr(root, "result") {
		obj := jmap(raw)
		if obj == nil {
			continue
		}
		id := int64(getInt(obj, "id"))
		name := getStr(obj, "name")
		pic := strings.ReplaceAll(getStr(obj, "picUrl"), "http://", "https://")
		if id != 0 && name != "" && pic != "" {
			out = append(out, nePlaylist{
				ID:         id,
				Name:       name,
				PicURL:     pic,
				PlayCount:  int64(getInt(obj, "playCount")),
				TrackCount: int64(getInt(obj, "trackCount")),
			})
		}
	}
	return out, nil
}

// parseTopPlaylists is the shared body of top_playlists / highquality.
func parseTopPlaylists(list []any, limit int) []nePlaylist {
	out := make([]nePlaylist, 0, limit)
	for _, raw := range list {
		if len(out) >= limit {
			break
		}
		pl := jmap(raw)
		id := int64(getInt(pl, "id"))
		name := getStr(pl, "name")
		if id <= 0 || name == "" {
			continue
		}
		out = append(out, nePlaylist{
			ID:         id,
			Name:       name,
			PicURL:     strings.ReplaceAll(getStr(pl, "coverImgUrl"), "http://", "https://"),
			PlayCount:  int64(getInt(pl, "playCount")),
			TrackCount: int64(getInt(pl, "trackCount")),
		})
	}
	return out
}

func apiCode(root map[string]any) string {
	if v, ok := root["code"]; ok {
		return jstr(v)
	}
	return "unknown"
}

func isLoginRejected(code int) bool { return code == 301 || code == 50000005 }

// neUserCookie resolves auth=<Accounts token> → the user's own netease cookie
// (Accounts/data/sessions.json + netease_cookies/<uid>.json).
func (h *handlers) neUserCookie(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	base := filepath.Join(h.d.Cfg.DataDir, "accounts")
	raw, err := os.ReadFile(filepath.Join(base, "sessions.json"))
	if err != nil {
		return ""
	}
	var sessions struct {
		Items map[string]struct {
			UserID    string `json:"userId"`
			ExpiresAt int64  `json:"expiresAt"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &sessions) != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	sess, ok := sessions.Items[hex.EncodeToString(sum[:])]
	if !ok || sess.ExpiresAt < time.Now().Unix() {
		return ""
	}
	file := filepath.Join(base, "netease_cookies", sess.UserID+".json")
	raw, err = os.ReadFile(file)
	if err != nil {
		return ""
	}
	var data struct {
		Cookie string `json:"cookie"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	return strings.TrimSpace(data.Cookie)
}

// neRun is run() from netease_recommend.php.
func (h *handlers) neRun(w http.ResponseWriter, r *http.Request, forcedType string) {
	ctx := r.Context()
	typeName := forcedType
	if typeName == "" {
		typeName = strings.ToLower(strings.TrimSpace(formParam(r, "type")))
	}
	limit := clampLimit(r, "limit", 30, 1, 50)

	cookie := h.d.Cookies.Get(ctx, cookieNameWY)
	if cookie == "" {
		cookie = h.d.Cfg.SY.WYCookie
	}
	if uc := h.neUserCookie(formParam(r, "auth")); uc != "" {
		cookie = uc
	}

	fail := func(msg string) { writeNE(w, neErrResp{Code: 500, Message: msg, Type: typeName}) }

	switch typeName {
	case "new_songs":
		root, err := h.weapi(ctx, "https://music.163.com/weapi/personalized/newsong",
			pNewsong{Type: "recommend", Limit: strconv.Itoa(limit), AreaID: "0"}, "")
		if err != nil {
			fail(err.Error())
			return
		}
		if getInt(root, "code") != 200 {
			fail("api_code=" + apiCode(root))
			return
		}
		writeNE(w, neResp{Code: 200, Type: typeName, Items: parseHomeSongs(getArr(root, "result")), Message: "ok"})

	case "daily_songs", "private_fm", "daily_playlists":
		if cookie == "" {
			writeNE(w, neResp{Code: 401, Type: typeName, Items: []neSong{}, Message: "服务器未配置有效的网易云登录 Cookie"})
			return
		}
		h.preheat(ctx, cookie)
		if typeName == "private_fm" {
			h.privateFM(w, ctx, typeName, limit, cookie)
			return
		}
		specURL := "https://music.163.com/weapi/v1/discovery/recommend/resource"
		var payload any
		if typeName == "daily_songs" {
			specURL = "https://music.163.com/weapi/v3/discovery/recommend/songs"
			payload = pAfresh{Afresh: "true"}
		}
		root, err := h.weapi(ctx, specURL, payload, cookie)
		if err != nil {
			root, err = h.weapi(ctx, specURL, payload, cookie) // single retry after the preheat
		}
		if err != nil {
			fail(err.Error())
			return
		}
		if getInt(root, "code") != 200 {
			writeNE(w, neResp{Code: 401, Type: typeName, Items: []neSong{}, Message: "网易云登录已失效，请更新服务器 Cookie"})
			return
		}
		if typeName == "daily_playlists" {
			writeNE(w, neResp{Code: 200, Type: typeName, Items: parseDailyPlaylists(getArr(root, "recommend")), Message: "ok"})
			return
		}
		daily := getArr(getMap(root, "data"), "dailySongs")
		writeNE(w, neResp{Code: 200, Type: typeName, Items: parseHomeSongs(daily), Message: "ok"})

	case "playlist":
		payload := pLimit{Limit: strconv.Itoa(limit)}
		root, err := h.weapi(ctx, "https://music.163.com/weapi/personalized/playlist", payload, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		if getInt(root, "code") != 200 && isLoginRejected(getInt(root, "code")) {
			root, err = h.weapi(ctx, "https://music.163.com/weapi/personalized/playlist", payload, "")
			if err != nil {
				fail(err.Error())
				return
			}
		}
		items, err := parseRecommendPlaylists(root)
		if err != nil {
			fail(err.Error())
			return
		}
		writeNE(w, neResp{Code: 200, Type: "playlist", Items: items, Message: "ok"})

	case "hot", "radar", "search":
		keyword := ""
		switch typeName {
		case "hot":
			keyword = "热歌"
		case "radar":
			keyword = "私人雷达"
		default:
			keyword = strings.TrimSpace(formParam(r, "keyword"))
			if keyword == "" {
				writeNE(w, neMsgResp{Code: 400, Message: "search 类型需要 keyword 参数"})
				return
			}
		}
		root, err := h.weapi(ctx, "https://music.163.com/weapi/cloudsearch/get/web",
			pSearch{S: keyword, Type: "1", Limit: strconv.Itoa(limit), Offset: "0", Total: "true"}, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		if code := getInt(root, "code"); code != 200 && isLoginRejected(code) {
			msg := "需要网易云登录 Cookie(至少 MUSIC_U), 请通过 cookie 参数传入 (urlencoded)"
			if cookie != "" {
				msg = fmt.Sprintf("网易云拒绝了该请求 (api_code=%d), Cookie 可能已失效, 请重新登录", code)
			}
			writeNE(w, neResp{Code: 401, Type: typeName, Items: []neSong{}, Message: msg})
			return
		}
		if getInt(root, "code") != 200 {
			fail("api_code=" + apiCode(root))
			return
		}
		songs := getArr(getMap(root, "result"), "songs")
		writeNE(w, neKeywordResp{Code: 200, Type: typeName, Keyword: keyword, Items: parseSearchSongs(songs), Message: "ok"})

	case "detail":
		id := strings.TrimSpace(formParam(r, "id"))
		if id == "" {
			writeNE(w, neMsgResp{Code: 400, Message: "detail 类型需要 id 参数(网易云歌单 id)"})
			return
		}
		root, err := h.weapi(ctx, "https://music.163.com/weapi/v3/playlist/detail",
			pDetail{ID: id, N: "100000", S: "8"}, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		if code := getInt(root, "code"); code != 200 && isLoginRejected(code) {
			msg := "需要网易云登录 Cookie(至少 MUSIC_U), 请通过 cookie 参数传入 (urlencoded)"
			if cookie != "" {
				msg = fmt.Sprintf("网易云拒绝了该请求 (api_code=%d), Cookie 可能已失效, 请重新登录", code)
			}
			writeNE(w, neResp{Code: 401, Type: "detail", Items: []neSong{}, Message: msg})
			return
		}
		songs := getArr(getMap(root, "playlist"), "tracks")
		if len(songs) == 0 {
			songs = getArr(getMap(root, "result"), "tracks")
		}
		writeNE(w, neDetailResp{Code: 200, Type: "detail", ID: id, Items: parseSearchSongs(songs), Message: "ok"})

	case "url":
		id := strings.TrimSpace(formParam(r, "id"))
		if id == "" {
			writeNE(w, neMsgResp{Code: 400, Message: "url 类型需要 id 参数(网易云歌曲 id)"})
			return
		}
		br := 320000
		if v := strings.TrimSpace(formParam(r, "br")); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				br = n
			}
		}
		root, err := h.weapi(ctx, "https://music.163.com/weapi/song/enhance/player/url",
			pSongURL{IDs: "[" + id + "]", BR: strconv.Itoa(br)}, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		data := getArr(root, "data")
		first := map[string]any{}
		if len(data) > 0 {
			first = jmap(data[0])
		}
		playURL := getStr(first, "url")
		if getInt(root, "code") != 200 || playURL == "" {
			msg := "无法获取播放地址"
			if cookie == "" {
				msg += "(需要网易云 Cookie)"
			}
			writeNE(w, neURLResp{Code: 401, Type: "url", ID: id, URL: "", Message: msg})
			return
		}
		writeNE(w, neURLResp{Code: 200, Type: "url", ID: id, URL: playURL, BR: getInt(first, "br"), Message: "ok"})

	case "toplist":
		id := strings.TrimSpace(formParam(r, "id"))
		if id == "" {
			writeNE(w, neMsgResp{Code: 400, Message: "toplist 类型需要 id 参数(榜单/歌单 id)"})
			return
		}
		root, err := h.plainAPI(ctx, "https://music.163.com/api/v6/playlist/detail",
			[][2]string{{"id", id}, {"n", strconv.Itoa(limit)}, {"s", "0"}}, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		if code := getInt(root, "code"); code != 200 {
			writeNE(w, neResp{Code: 401, Type: "toplist", Items: []neSong{},
				Message: fmt.Sprintf("网易云拒绝了该请求 (code=%d), 榜单可能已失效", code)})
			return
		}
		pl := getMap(root, "playlist")
		writeNE(w, neToplistResp{Code: 200, Type: "toplist", ID: id, Name: getStr(pl, "name"),
			Items: parseSearchSongs(getArr(pl, "tracks")), Message: "ok"})

	case "radar_playlists":
		defs := []struct {
			id   int
			name string
		}{
			{5320167908, "时光雷达"},
			{5362359247, "宝藏雷达"},
			{5300458264, "新歌雷达"},
			{5327906368, "乐迷雷达"},
			{5341776086, "神秘雷达"},
		}
		items := make([]nePlaylist, 0, len(defs))
		for _, def := range defs {
			root, err := h.plainAPI(ctx, "https://music.163.com/api/v6/playlist/detail",
				[][2]string{{"id", strconv.Itoa(def.id)}, {"n", "1"}, {"s", "0"}}, cookie)
			if err != nil {
				items = append(items, nePlaylist{ID: int64(def.id), Name: def.name})
				continue
			}
			pl := getMap(root, "playlist")
			id := getInt(pl, "id")
			if id == 0 {
				id = def.id
			}
			name := getStr(pl, "name")
			if name == "" {
				name = def.name
			}
			items = append(items, nePlaylist{
				ID:         int64(id),
				Name:       name,
				PicURL:     strings.ReplaceAll(getStr(pl, "coverImgUrl"), "http://", "https://"),
				PlayCount:  int64(getInt(pl, "playCount")),
				TrackCount: int64(getInt(pl, "trackCount")),
			})
		}
		writeNE(w, neResp{Code: 200, Type: "radar_playlists", Items: items, Message: "ok"})

	case "top_playlists":
		cat := strings.TrimSpace(formParam(r, "cat"))
		if cat == "" {
			cat = "全部"
		}
		root, err := h.weapi(ctx, "https://music.163.com/weapi/playlist/list",
			pList{Cat: cat, Order: "hot", Limit: strconv.Itoa(limit), Offset: "0", Total: "true"}, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		if code := getInt(root, "code"); code != 200 {
			writeNE(w, neResp{Code: 401, Type: "top_playlists", Items: []nePlaylist{},
				Message: fmt.Sprintf("网易云拒绝了该请求 (code=%d)", code)})
			return
		}
		writeNE(w, neCatResp{Code: 200, Type: "top_playlists", Cat: cat,
			Items: parseTopPlaylists(getArr(root, "playlists"), limit), Message: "ok"})

	case "highquality":
		cat := strings.TrimSpace(formParam(r, "cat"))
		if cat == "" {
			cat = "全部"
		}
		root, err := h.weapi(ctx, "https://music.163.com/weapi/playlist/highquality/list",
			pHigh{Cat: cat, Limit: strconv.Itoa(limit), Lasttime: "0", Total: "true"}, cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		if code := getInt(root, "code"); code != 200 {
			writeNE(w, neResp{Code: 401, Type: "highquality", Items: []nePlaylist{},
				Message: fmt.Sprintf("网易云拒绝了该请求 (code=%d)", code)})
			return
		}
		writeNE(w, neCatResp{Code: 200, Type: "highquality", Cat: cat,
			Items: parseTopPlaylists(getArr(root, "playlists"), limit), Message: "ok"})

	default:
		writeNE(w, neUsageResp{
			Code:    400,
			Message: "未知 type",
			Usage:   "netease_recommend.php?type=playlist|new_songs|daily_songs|daily_playlists|private_fm|hot|radar|detail|search|url|toplist|radar_playlists|top_playlists|highquality&limit=30&id=xxx&cat=xxx&keyword=xxx",
		})
	}
}

// privateFM reproduces the 10-batch radio pulls with dedupe.
func (h *handlers) privateFM(w http.ResponseWriter, ctx context.Context, typeName string, limit int, cookie string) {
	fmLimit := limit
	if fmLimit < 10 {
		fmLimit = 10
	}
	if fmLimit > 30 {
		fmLimit = 30
	}
	items := make([]neSong, 0, fmLimit)
	seen := make(map[string]struct{}, fmLimit)
	lastCode := 0
	for batch := 0; batch < 10 && len(items) < fmLimit; batch++ {
		root, err := h.weapi(ctx, "https://music.163.com/weapi/v1/radio/get", nil, cookie)
		if err != nil {
			if batch == 0 {
				writeNE(w, neErrResp{Code: 500, Message: err.Error(), Type: typeName})
				return
			}
			break
		}
		lastCode = getInt(root, "code")
		if lastCode != 200 {
			break
		}
		for _, song := range parseHomeSongs(getArr(root, "data")) {
			if song.AudioID == "" {
				continue
			}
			if _, ok := seen[song.AudioID]; ok {
				continue
			}
			seen[song.AudioID] = struct{}{}
			items = append(items, song)
			if len(items) >= fmLimit {
				break
			}
		}
		if len(items) < fmLimit {
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	if lastCode != 200 {
		writeNE(w, neResp{Code: 401, Type: typeName, Items: []neSong{},
			Message: "网易云登录已失效，请更新服务器 Cookie"})
		return
	}
	writeNE(w, neResp{Code: 200, Type: typeName, Items: items, Message: "ok"})
}

// --- ordered weapi payload structs (key order matches the PHP arrays) -------

type pNewsong struct {
	Type   string `json:"type"`
	Limit  string `json:"limit"`
	AreaID string `json:"areaId"`
}

type pAfresh struct {
	Afresh string `json:"afresh"`
}

type pLimit struct {
	Limit string `json:"limit"`
}

type pSearch struct {
	S      string `json:"s"`
	Type   string `json:"type"`
	Limit  string `json:"limit"`
	Offset string `json:"offset"`
	Total  string `json:"total"`
}

type pDetail struct {
	ID string `json:"id"`
	N  string `json:"n"`
	S  string `json:"s"`
}

type pSongURL struct {
	IDs string `json:"ids"`
	BR  string `json:"br"`
}

type pList struct {
	Cat    string `json:"cat"`
	Order  string `json:"order"`
	Limit  string `json:"limit"`
	Offset string `json:"offset"`
	Total  string `json:"total"`
}

type pHigh struct {
	Cat      string `json:"cat"`
	Limit    string `json:"limit"`
	Lasttime string `json:"lasttime"`
	Total    string `json:"total"`
}
