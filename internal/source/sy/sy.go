// Package sy implements the aggregated home-feed endpoints that used to live in
// docroot/AMmusic/sy/*.php (QQ + Netease recommendation feeds, toplists and the
// static notice payload).
package sy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

const (
	cookieNameQQ = cookie.QQ
	cookieNameWY = cookie.WY
)

type handlers struct {
	d *deps.Deps
}

// Register mounts every sy/*.php script on the path it is served from in the PHP
// deployment (`/sy/<file>.php`).
func Register(mux *http.ServeMux, d *deps.Deps) {
	h := &handlers{d: d}

	mux.HandleFunc("/sy/notice.json", h.notice)
	// 新客户端排行榜统一接口（完整榜单目录 + 榜单歌曲，带名次/涨跌信息）。
	mux.HandleFunc("/qq/api/rank/list", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy") {
			return
		}
		h.qqRankList(w, r)
	})
	mux.HandleFunc("/qq/api/rank/songs", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy") {
			return
		}
		h.qqRankSongs(w, r)
	})
	mux.HandleFunc("/wy/api/rank/list", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy") {
			return
		}
		h.wyRankList(w, r)
	})
	mux.HandleFunc("/wy/api/rank/songs", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy") {
			return
		}
		h.wyRankSongs(w, r)
	})
	// .htaccess / router.php deny these paths.
	mux.HandleFunc("/sy/config.php", h.forbidden)
	mux.HandleFunc("/sy/tests/", h.forbidden)

	// QQ feeds (shell files force their type, exactly like the PHP wrappers).
	mux.HandleFunc("/sy/qq_hot_songs.php", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy:hot_songs") || !h.guard(w, r, "sy:qq_recommend") {
			return
		}
		h.qqMain(w, r, "hot")
	})
	mux.HandleFunc("/sy/qq_hot_playlists.php", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy:hot_playlists") || !h.guard(w, r, "sy:qq_recommend") {
			return
		}
		h.qqMain(w, r, "hot_playlists")
	})
	mux.HandleFunc("/sy/qq_radar_songs.php", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy:qq_recommend") {
			return
		}
		h.qqMain(w, r, "radar")
	})
	mux.HandleFunc("/sy/qq_home_endpoint.php", h.qqHomeEndpoint)
	mux.HandleFunc("/sy/qq_recommend.php", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy:qq_recommend") {
			return
		}
		h.qqMain(w, r, "")
	})
	mux.HandleFunc("/sy/qq_toplist.php", func(w http.ResponseWriter, r *http.Request) {
		if !h.guard(w, r, "sy") {
			return
		}
		h.qqToplist(w, r)
	})

	// Netease feeds.
	mux.HandleFunc("/sy/netease_home_endpoint.php", h.neHomeEndpoint)
	mux.HandleFunc("/sy/netease_recommend.php", func(w http.ResponseWriter, r *http.Request) {
		if !h.neGuards(w, r) {
			return
		}
		h.neRun(w, r, "")
	})
	for path, typ := range map[string]string{
		"/sy/netease_daily_playlists.php": "daily_playlists",
		"/sy/netease_daily_songs.php":     "daily_songs",
		"/sy/netease_highquality.php":     "highquality",
		"/sy/netease_new_songs.php":       "new_songs",
		"/sy/netease_playlist_detail.php": "detail",
		"/sy/netease_playlists.php":       "playlist",
		"/sy/netease_private_fm.php":      "private_fm",
		"/sy/netease_radar_playlists.php": "radar_playlists",
		"/sy/netease_top_playlists.php":   "top_playlists",
		"/sy/netease_toplist.php":         "toplist",
	} {
		forced := typ
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if !h.neGuards(w, r) {
				return
			}
			h.neRun(w, r, forced)
		})
	}
}

// guard runs sec_guard(['require'=>'device','bucket'=>$bucket]).
func (h *handlers) guard(w http.ResponseWriter, r *http.Request, bucket string) bool {
	res := h.d.Guard.Verify(r, security.Options{Require: "device", Bucket: bucket})
	if !res.OK {
		security.Reject(w, res)
		return false
	}
	return true
}

// neGuards reproduces the double sec_guard of the netease entry points:
// netease_recommend.php (bucket sy:netease_recommend) is required first, then
// netease_home_endpoint.php adds the sy bucket.
func (h *handlers) neGuards(w http.ResponseWriter, r *http.Request) bool {
	return h.guard(w, r, "sy:netease_recommend") && h.guard(w, r, "sy")
}

func (h *handlers) forbidden(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, http.StatusForbidden, struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}{Code: 403, Msg: "forbidden"})
}

// notice serves the static data/sy/notice.json (router.php explicitly lets this
// file through the deny list).
func (h *handlers) notice(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(h.d.Cfg.DataDir, "sy", "notice.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		httpx.JSON(w, http.StatusNotFound, struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Path string `json:"path"`
		}{Code: 404, Msg: "not found", Path: "/sy/notice.json"})
		return
	}
	var body json.RawMessage = raw
	if !json.Valid(body) {
		body = json.RawMessage(`null`)
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// qqHomeEndpoint / neHomeEndpoint are the shared adapters. In PHP they can only
// run when a shell file defined QQ_HOME_TYPE / NETEASE_HOME_TYPE first, so a
// direct hit answers 500 "endpoint type missing"; a ?type= override is honoured
// here so the adapter path stays usable on its own.
func (h *handlers) qqHomeEndpoint(w http.ResponseWriter, r *http.Request) {
	if !h.guard(w, r, "sy:qq_recommend") {
		return
	}
	typ := strings.TrimSpace(r.URL.Query().Get("type"))
	if typ == "" {
		httpx.JSON(w, http.StatusInternalServerError, struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: 500, Message: "endpoint type missing"})
		return
	}
	h.qqMain(w, r, typ)
}

func (h *handlers) neHomeEndpoint(w http.ResponseWriter, r *http.Request) {
	if !h.neGuards(w, r) {
		return
	}
	typ := strings.TrimSpace(r.URL.Query().Get("type"))
	if typ == "" {
		httpx.JSON(w, http.StatusInternalServerError, struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: 500, Message: "endpoint type missing"})
		return
	}
	h.neRun(w, r, typ)
}

type qqResp struct {
	Code    int    `json:"code"`
	Type    string `json:"type"`
	Source  string `json:"source"`
	Items   any    `json:"items"`
	Message string `json:"message"`
}

func (h *handlers) qqCookie(ctx context.Context) string {
	if v := h.d.Cookies.Get(ctx, cookieNameQQ); v != "" {
		return v
	}
	return h.d.Cfg.SY.QQCookie
}

// qqMain is qq_main().
func (h *handlers) qqMain(w http.ResponseWriter, r *http.Request, forcedType string) {
	ctx := r.Context()
	typeName := forcedType
	if typeName == "" {
		typeName = r.URL.Query().Get("type")
		if typeName == "" {
			typeName = "hot"
		}
	}
	limit := clampLimit(r, "limit", 30, 1, 50)
	keyword := strings.TrimSpace(formParam(r, "keyword"))
	id := strings.TrimSpace(formParam(r, "id"))
	cookieVal := h.qqCookie(ctx)

	render := func(code int, items any, msg string) {
		writeQQ(w, qqResp{Code: code, Type: typeName, Source: "qq", Items: items, Message: msg})
	}
	fail := func(err error) {
		code := 500
		if isAuthStatus(err.Error()) {
			code = 401
		}
		render(code, []qqSong{}, err.Error())
	}

	switch typeName {
	case "hot":
		items, err := h.qqFetchToplist(ctx, limit, cookieVal)
		if err != nil {
			fail(err)
			return
		}
		render(200, items, "ok")
	case "playlist":
		items, err := h.qqFetchPlaylists(ctx, limit, cookieVal)
		if err != nil {
			fail(err)
			return
		}
		render(200, items, "ok")
	case "detail":
		if id == "" {
			render(400, []qqSong{}, "detail 类型必须提供 id 参数(QQ 歌单 disstid)")
			return
		}
		items, err := h.qqFetchPlaylistDetail(ctx, id, limit, cookieVal)
		if err != nil {
			fail(err)
			return
		}
		render(200, items, "ok")
	case "radar":
		items, err := h.qqSearch(ctx, "私人雷达", limit, cookieVal)
		if err != nil {
			fail(err)
			return
		}
		render(200, items, "ok")
	case "hot_playlists":
		catID := strings.TrimSpace(formParam(r, "category_id"))
		if catID == "" {
			catID = "10000000"
		}
		items, err := h.qqCategoryPlaylists(ctx, catID, limit, cookieVal)
		if err != nil {
			fail(err)
			return
		}
		render(200, items, "ok")
	case "search":
		if keyword == "" {
			render(400, []qqSong{}, "search 类型必须提供 keyword 参数")
			return
		}
		items, err := h.qqSearch(ctx, keyword, limit, cookieVal)
		if err != nil {
			fail(err)
			return
		}
		render(200, items, "ok")
	default:
		render(400, []qqSong{}, "未知 type: "+typeName+"（支持 hot/playlist/detail/radar/hot_playlists/search）")
	}
}

type qqToplistOK struct {
	Code  int    `json:"code"`
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Items any    `json:"items"`
}

type qqToplistErr struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	ID    int    `json:"id"`
	Items any    `json:"items"`
}

// qqToplist is qq_toplist.php (jsonOut envelope: HTTP status is always 200).
func (h *handlers) qqToplist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	topid := 26
	if v := strings.TrimSpace(formParam(r, "id")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			topid = n
		}
	} else if v := strings.TrimSpace(formParam(r, "topid")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			topid = n
		}
	}
	if topid <= 0 {
		topid = 26
	}
	limit := clampLimit(r, "limit", 50, 1, 50)

	fail := func(msg string) {
		writeCommon(w, qqToplistErr{Code: 502, Msg: msg, ID: topid, Items: []qqToplistSong{}})
	}

	items, name, err := h.qqFetchToplistByID(ctx, topid, limit)
	if err != nil {
		fail(err.Error())
		return
	}
	writeCommon(w, qqToplistOK{Code: 200, ID: topid, Name: name, Items: items})
}

// qqFetchToplistByID ports the qq_toplist.php mapper (500x500 cover, top_rank).
func (h *handlers) qqFetchToplistByID(ctx context.Context, topid, limit int) ([]qqToplistSong, string, error) {
	target := "https://c.y.qq.com/v8/fcg-bin/fcg_v8_toplist_cp.fcg?format=json&topid=" +
		strconv.Itoa(topid) + "&page=detail&type=top"
	resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method: http.MethodGet,
		URL:    target,
		Headers: map[string]string{
			"Referer":         "https://y.qq.com/",
			"Accept":          "application/json, text/plain, */*",
			"Accept-Language": "zh-CN,zh;q=0.9",
			"User-Agent":      qqUA,
		},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return nil, "", fmt.Errorf("QQ 请求失败: %v", err)
	}
	if resp.Status >= 400 {
		return nil, "", fmt.Errorf("QQ 请求失败: HTTP %d", resp.Status)
	}
	root, err := qqJSON(resp.Body)
	if err != nil {
		return nil, "", err
	}
	if getInt(root, "code") != 0 {
		return nil, "", fmt.Errorf("QQ 榜单接口错误: code=%s", qqCodeText(root))
	}
	info := getMap(root, "topinfo")
	items := make([]qqToplistSong, 0, limit)
	for _, entryRaw := range getArr(root, "songlist") {
		if len(items) >= limit {
			break
		}
		entry := jmap(entryRaw)
		d := getMap(entry, "data")
		mid := getStr(d, "songmid")
		name := getStr(d, "songname")
		if mid == "" || name == "" {
			continue
		}
		size, bitrate := qqPickSize(int64(getInt(d, "sizeflac")), int64(getInt(d, "size320")), int64(getInt(d, "size128")))
		cover := ""
		if albumMid := getStr(d, "albummid"); albumMid != "" {
			cover = "https://y.qq.com/music/photo_new/T002R500x500M000" + albumMid + ".jpg"
		}
		rank := getInt(entry, "cur_count")
		items = append(items, qqToplistSong{
			ID:       mid,
			Name:     name,
			Artist:   qqArtistText(getArr(d, "singer")),
			Album:    getStr(d, "albumname"),
			Duration: getInt(d, "interval"),
			Size:     size,
			Bitrate:  bitrate,
			Cover:    cover,
			Source:   "qq",
			TopRank:  rank,
			Extra:    qqExtra{SongMID: mid, SongID: getStr(d, "songid"), TopRank: rank},
		})
	}
	return items, getStr(info, "name"), nil
}
