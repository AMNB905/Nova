package wy

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

// ---------------------------------------------------------------------------
// /wy/api/similar —— 相似歌曲
// ---------------------------------------------------------------------------
//
// 以前这里 HTTP 转发到独立的 netease-api 进程（/api/similar/songs），
// 生产机没部署那台服务时整块功能会 503。现在改成进程内调用
// internal/netease，登录态直接读 CookieStore（cookie.WY）。
//
// 输出保持 App 已上线的 p14 口径（duration 毫秒），不跟着内部模型改单位：
//
//	netease.Song     → 本接口
//	id               → id（数字串）
//	name             → name
//	singers(A/B)     → artistNames（A、B）
//	album            → album
//	duration(ms)     → duration(ms)
//	cover            → coverImgUrl（强制 https）
//	qualities 末位   → quality

const similarUpstreamTimeout = 15 * time.Second

type similarSongOut struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ArtistNames string `json:"artistNames"`
	Album       string `json:"album"`
	Duration    int64  `json:"duration"`
	CoverImgURL string `json:"coverImgUrl"`
	Quality     string `json:"quality,omitempty"`
}

type similarOut struct {
	SongID string           `json:"songid,omitempty"`
	Source string           `json:"source"`
	Songs  []similarSongOut `json:"songs"`
}

func (rt *router) similar(w http.ResponseWriter, r *http.Request) {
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
	songID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || songID <= 0 {
		httpx.Fail(w, http.StatusBadRequest, "歌曲 id 必须是数字")
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 10), 1, 50)

	ctx, cancel := context.WithTimeout(r.Context(), similarUpstreamTimeout)
	defer cancel()
	res, err := rt.newRevClient(r).SimiSongs(ctx, songID, limit, 0)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "网易云相似歌曲失败："+err.Error())
		return
	}

	out := similarOut{SongID: id, Source: "netease", Songs: make([]similarSongOut, 0, len(res.Songs))}
	for _, s := range res.Songs {
		if len(out.Songs) >= limit {
			break
		}
		if s.ID <= 0 {
			continue
		}
		quality := ""
		if q := s.Qualities(); len(q) > 0 {
			quality = q[len(q)-1]
		}
		album, cover := "", ""
		if al := s.AlbumOf(); al != nil {
			album, cover = al.Name, al.PicURL
		}
		out.Songs = append(out.Songs, similarSongOut{
			ID:          strconv.FormatInt(s.ID, 10),
			Name:        s.Name,
			ArtistNames: strings.ReplaceAll(s.SingerNames(), "/", "、"),
			Album:       album,
			Duration:    s.DurationMS(),
			CoverImgURL: forceHTTPS(cover),
			Quality:     quality,
		})
	}
	httpx.OK0(w, out)
}
