package wy

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"ammusic/internal/httpx"
	"ammusic/internal/recofeed"
)

// ---------------------------------------------------------------------------
// /wy/api/feed —— 网易云刷歌推荐流（私人FM 无限流）
// ---------------------------------------------------------------------------
//
// 上游 GET /api/v1/radio/get 每批只给 3 首左右、每次不同；服务端循环取几批
// 拼成一页（默认 6 首），并跳过 App 已经喂过的 played id。游标无状态：
// 每次调用 next_session = session + 1，真正的去重靠 played 参数。

func (rt *router) feed(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		httpx.Fail(w, 405, "GET only")
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	limit := recofeed.ParseLimit(r, 6, 15)
	session := recofeed.ParseSession(r)
	exclude := make(map[int64]struct{})
	for id := range recofeed.ParsePlayed(httpx.Q(r, "played")) {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			exclude[n] = struct{}{}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
	defer cancel()
	items, err := rt.newRevClient(r).RadioFeed(ctx, limit, exclude)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "网易云推荐流失败："+err.Error())
		return
	}
	tracks := make([]recofeed.Track, 0, len(items))
	for _, it := range items {
		tracks = append(tracks, recofeed.Track{
			ID:         it.ID,
			Name:       it.Name,
			Artist:     it.Artist,
			Album:      it.Album,
			DurationMS: it.DurationMS,
			Cover:      forceHTTPS(strings.TrimSpace(it.Cover)),
		})
	}
	httpx.OK200(w, recofeed.Response("netease", tracks, session, session+1))
}
