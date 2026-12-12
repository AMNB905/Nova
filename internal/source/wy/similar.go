package wy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/source/rev"
)

// ---------------------------------------------------------------------------
// /wy/api/similar —— 相似歌曲，数据来自 netease-api（C:\逆向\netease-api）
// ---------------------------------------------------------------------------
//
// 旧的相似歌曲走的是 apps/netease/index.php 的 `act=similarsong`，字段杂、
// 没有音质、封面时有时无。netease-api 那条 /api/similar/songs 已经把
// singers/album/duration/qualities/cover 全部归一过（见《网易云接口对接文档》
// §4.8），所以这里只做一次「字段改名」，让响应结构与 App 现有解析保持一致：
//
//	netease-api          本接口（App 现有 p14 口径）
//	id                 → id（数字串）
//	name               → name
//	singers            → artistNames
//	album              → album
//	duration(ms)       → duration(ms)
//	cover              → coverImgUrl（强制 https）
//	qualities 末位     → quality
//
// 上游未配置或不通时回 503/502，App 侧据此回落旧接口，不会把「相似歌曲」整块弄没。

const similarUpstreamTimeout = 15 * time.Second

// neteaseRevBase 读配置里的 netease-api 地址（环境变量兜底），与 /rev/wy 同一套。
func neteaseRevBase(configured string) string {
	if base := strings.TrimSpace(configured); base != "" {
		return base
	}
	return strings.TrimSpace(os.Getenv("REV_NETEASE_BASE"))
}

type revSimilarSong struct {
	ID        json.Number `json:"id"`
	Name      string      `json:"name"`
	Singers   string      `json:"singers"`
	Album     string      `json:"album"`
	Cover     string      `json:"cover"`
	Duration  int64       `json:"duration"`
	Qualities []string    `json:"qualities"`
}

type revSimilarResp struct {
	Code int `json:"code"`
	Data struct {
		Songs []revSimilarSong `json:"songs"`
	} `json:"data"`
}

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
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 10), 1, 50)

	base := ""
	if rt.d.Cfg != nil {
		base = neteaseRevBase(rt.d.Cfg.Rev.Netease)
	} else {
		base = neteaseRevBase("")
	}
	if base == "" {
		httpx.Fail(w, http.StatusServiceUnavailable, "网易云逆向服务未配置")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), similarUpstreamTimeout)
	defer cancel()

	cl := rev.New(base, similarUpstreamTimeout)
	body, status, err := cl.Get(ctx, "/api/similar/songs", url.Values{
		"songid": {id},
		"limit":  {strconv.Itoa(limit)},
	})
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "网易云逆向服务不可达："+err.Error())
		return
	}
	if status != http.StatusOK {
		httpx.Fail(w, http.StatusBadGateway, "网易云逆向服务返回 "+strconv.Itoa(status))
		return
	}

	var parsed revSimilarResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "网易云逆向服务响应无法解析")
		return
	}
	if parsed.Code != 0 {
		httpx.Fail(w, http.StatusBadGateway, "网易云相似歌曲返回 code="+strconv.Itoa(parsed.Code))
		return
	}

	// 上游的 limit 参数实际不生效（恒回 5 条），截断放在这边做，保证 limit 语义。
	out := similarOut{SongID: id, Source: "netease", Songs: make([]similarSongOut, 0, len(parsed.Data.Songs))}
	for _, s := range parsed.Data.Songs {
		if len(out.Songs) >= limit {
			break
		}
		songID := strings.TrimSpace(s.ID.String())
		if songID == "" {
			continue
		}
		quality := ""
		if n := len(s.Qualities); n > 0 {
			quality = s.Qualities[n-1]
		}
		out.Songs = append(out.Songs, similarSongOut{
			ID:          songID,
			Name:        s.Name,
			ArtistNames: s.Singers,
			Album:       s.Album,
			Duration:    s.Duration,
			CoverImgURL: forceHTTPS(s.Cover),
			Quality:     quality,
		})
	}
	httpx.OK0(w, out)
}
