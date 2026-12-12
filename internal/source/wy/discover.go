package wy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/netease"
)

// ---------------------------------------------------------------------------
// 推荐 / 详情 / 歌词（逐字）/ 百科 —— 内置网易云逆向能力
// ---------------------------------------------------------------------------
//
// 这套接口原先由独立的 netease-api 进程（C:\逆向\netease-api，:18090）提供，
// 后端通过 /rev/wy 转发。现在把它的客户端直接编进本进程：
//
//   - 少一个进程、少一次 HTTP 跳转，生产机不用再单独部署逆向服务；
//   - 登录态统一走 CookieStore（cookie.WY），面板换 cookie 立即生效；
//   - weapi 加密（播放地址、逐字歌词需要）在 internal/netease/weapi 里。
//
// 字段口径对齐 App 现有解析：
//   trackOut 与 /wy/api/search 一致（duration 单位秒）
//   similar 保持原有 similarOut（duration 毫秒），避免改坏已上线的相似歌曲

const discoverTimeout = 20 * time.Second

// newRevClient 用当前生效的网易云登录态构造内置客户端。
// 请求级 ?cookie= 覆盖与 /wy/api/search 保持一致，便于联调。
// NETEASE_UPSTREAM 可覆盖上游根地址（默认 https://music.163.com），测试时指向 httptest。
func (rt *router) newRevClient(r *http.Request) *netease.Client {
	cookie := loginCookieWithOverride(r, rt.serviceCookie(r))
	return netease.New(netease.Config{
		BaseURL: strings.TrimSpace(os.Getenv("NETEASE_UPSTREAM")),
		Cookie:  cookie,
		Timeout: discoverTimeout,
	})
}

// revTrackOut 把内置模型转成 App 已经吃惯的 trackOut。
func revTrackOut(s netease.Song) trackOut {
	album := ""
	cover := ""
	if al := s.AlbumOf(); al != nil {
		album = al.Name
		cover = al.PicURL
	}
	id := strconv.FormatInt(s.ID, 10)
	var size, bitrate int64
	if hi := s.HighMeta(); hi != nil {
		size, bitrate = hi.Size, s.BitrateBPS()
	}
	return trackOut{
		ID:       id,
		Name:     s.Name,
		Artist:   strings.ReplaceAll(s.SingerNames(), "/", "、"),
		Album:    album,
		Duration: s.DurationMS() / 1000,
		Size:     size,
		Bitrate:  bitrate,
		Cover:    forceHTTPS(cover),
		Link:     "https://music.163.com/song?id=" + id,
		Source:   "netease",
	}
}

// ---------------------------------------------------------------------------
// /wy/api/recommend/daily
// ---------------------------------------------------------------------------

type dailyOut struct {
	Total     int        `json:"total"`
	FromCache bool       `json:"from_cache"`
	Songs     []trackOut `json:"songs"`
}

func (rt *router) recommendDaily(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "recommend-daily", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
		defer cancel()
		res, err := rt.newRevClient(r).RecommendSongs(ctx)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, "网易云每日推荐失败："+err.Error())
			return
		}
		songs := make([]trackOut, 0, len(res.Data.DailySongs))
		for _, s := range res.Data.DailySongs {
			songs = append(songs, revTrackOut(s))
		}
		httpx.OK0(w, dailyOut{Total: len(songs), FromCache: res.Data.FromCache, Songs: songs})
	})
}

// ---------------------------------------------------------------------------
// /wy/api/recommend/feed —— 推荐流瀑布流
// ---------------------------------------------------------------------------

type feedEntryOut struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Cover      string  `json:"cover"`
	PlayCount  float64 `json:"play_count"`
	TrackCount int     `json:"track_count"`
	ArtistName string  `json:"artist_name,omitempty"`
	Copywriter string  `json:"copywriter,omitempty"`
}

type feedBlockOut struct {
	BlockID   string         `json:"block_id"`
	BlockType int            `json:"block_type"`
	Title     string         `json:"title"`
	Total     int            `json:"total"`
	Entries   []feedEntryOut `json:"entries"`
}

type feedOut struct {
	Total  int            `json:"total"`
	Blocks []feedBlockOut `json:"blocks"`
}

func (rt *router) recommendFeed(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	limit := httpx.Clamp(httpx.Int(r, "limit", 6), 1, 20)
	cursor := strings.TrimSpace(httpx.Q(r, "cursor"))
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "recommend-feed", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
		defer cancel()
		view, err := rt.newRevClient(r).PersonalizedFeed(ctx, limit, cursor)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, "网易云推荐流失败："+err.Error())
			return
		}
		out := feedOut{Total: len(view.Old), Blocks: make([]feedBlockOut, 0, len(view.Old))}
		for _, b := range view.Old {
			block := feedBlockOut{BlockID: b.BlockID, BlockType: b.BlockType, Title: b.Title}
			for _, raw := range b.ResourcesOf() {
				var e netease.Entry
				if err := json.Unmarshal(raw, &e); err != nil {
					continue
				}
				block.Entries = append(block.Entries, feedEntryOut{
					ID:         strconv.FormatInt(e.ID, 10),
					Name:       e.Name,
					Cover:      forceHTTPS(e.PicURL),
					PlayCount:  e.PlayCount,
					TrackCount: e.TrackCount,
					ArtistName: e.ArtistName,
					Copywriter: e.Copywriter,
				})
			}
			block.Total = len(block.Entries)
			out.Blocks = append(out.Blocks, block)
		}
		httpx.OK0(w, out)
	})
}

// ---------------------------------------------------------------------------
// /wy/api/recommend/homepage —— 首页模块块（原始块结构）
// ---------------------------------------------------------------------------

type homepageOut struct {
	Cursor     string          `json:"cursor"`
	Total      int             `json:"total"`
	BlockCodes []string        `json:"block_codes"`
	Blocks     []netease.Block `json:"blocks"`
}

func (rt *router) recommendHomepage(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	refresh := httpx.Q(r, "refresh") == "1" || strings.EqualFold(httpx.Q(r, "refresh"), "true")
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "recommend-homepage", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
		defer cancel()
		res, err := rt.newRevClient(r).Homepage(ctx, refresh)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, "网易云首页模块失败："+err.Error())
			return
		}
		out := homepageOut{Cursor: res.Data.Cursor, Blocks: res.Data.Blocks}
		out.Total = len(res.Data.Blocks)
		out.BlockCodes = make([]string, 0, len(res.Data.Blocks))
		for _, b := range res.Data.Blocks {
			out.BlockCodes = append(out.BlockCodes, b.BlockCode)
		}
		httpx.OK0(w, out)
	})
}

// ---------------------------------------------------------------------------
// /wy/api/detail?ids=347230,186016
// ---------------------------------------------------------------------------

func (rt *router) songDetails(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	raw := strings.TrimSpace(httpx.Q(r, "ids"))
	if raw == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 ids")
		return
	}
	ids := make([]int64, 0, 8)
	for _, part := range strings.Split(raw, ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || n <= 0 {
			httpx.Fail(w, http.StatusBadRequest, "ids 只能是逗号分隔的数字歌曲 id")
			return
		}
		ids = append(ids, n)
		if len(ids) >= 50 {
			break
		}
	}
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "detail", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
		defer cancel()
		res, err := rt.newRevClient(r).SongDetail(ctx, ids)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, "网易云歌曲详情失败："+err.Error())
			return
		}
		list := make([]trackOut, 0, len(res.Songs))
		for _, s := range res.Songs {
			list = append(list, revTrackOut(s))
		}
		httpx.OK0(w, list)
	})
}

// ---------------------------------------------------------------------------
// /wy/api/lyric/full —— 结构化歌词（含逐字 yrc）
// ---------------------------------------------------------------------------
//
// 老的 /wy/api/lyric 只回一段 LRC 字符串，已上线不能改口径；
// 需要逐字歌词（卡拉 OK 扫词）走这个新接口。

type lyricFullOut struct {
	ID      string `json:"id"`
	LRC     string `json:"lrc"`
	TLyric  string `json:"tlyric"`
	RomaLRC string `json:"romalrc"`
	KLyric  string `json:"klyric"`
	YRC     string `json:"yrc"`
	HasWord bool   `json:"has_word"`
}

func (rt *router) lyricFull(w http.ResponseWriter, r *http.Request) {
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
	word := httpx.Q(r, "word") == "1" || strings.EqualFold(httpx.Q(r, "word"), "true")
	credential := rt.serviceCookie(r)
	rt.serveCachedJSON(w, r, "lyric-full", credential, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
		defer cancel()
		res, err := rt.newRevClient(r).Lyric(ctx, songID, word)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, "网易云歌词失败："+err.Error())
			return
		}
		httpx.OK0(w, lyricFullOut{
			ID:      id,
			LRC:     res.LyricText(),
			TLyric:  res.TransText(),
			RomaLRC: res.RomaText(),
			KLyric:  res.KText(),
			YRC:     res.WordText(),
			HasWord: res.WordText() != "",
		})
	})
}

// ---------------------------------------------------------------------------
// /wy/api/wiki? id=
// ---------------------------------------------------------------------------

type wikiOut struct {
	ID         string `json:"id"`
	PageURL    string `json:"page_url"`
	BlockCode  string `json:"block_code"`
	ExtInfoKey string `json:"ext_info_key,omitempty"`
	HTML       string `json:"html,omitempty"`
	HTTPBytes  int    `json:"http_bytes,omitempty"`
}

func (rt *router) wiki(w http.ResponseWriter, r *http.Request) {
	if corsPreflight(w, r) {
		return
	}
	if !rt.guard(w, r, "wy") {
		return
	}
	id := strings.TrimSpace(httpx.Q(r, "id"))
	songID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || songID <= 0 {
		httpx.Fail(w, http.StatusBadRequest, "歌曲 id 必须是数字")
		return
	}
	needHTML := httpx.Q(r, "html") == "1" || strings.EqualFold(httpx.Q(r, "html"), "true")
	out := wikiOut{ID: id, PageURL: netease.WikiPageURL(id), BlockCode: "songWiki", ExtInfoKey: netease.WikiExtInfoKey}
	if needHTML {
		ctx, cancel := context.WithTimeout(r.Context(), discoverTimeout)
		defer cancel()
		entry, err := rt.newRevClient(r).Wiki(ctx, songID, true)
		if err != nil {
			httpx.Fail(w, http.StatusBadGateway, "网易云歌曲百科失败："+err.Error())
			return
		}
		out.PageURL, out.BlockCode, out.ExtInfoKey = entry.PageURL, entry.BlockCode, entry.ExtInfoKey
		out.HTML, out.HTTPBytes = entry.HTML, entry.HTTPBytes
	}
	httpx.OK0(w, out)
}
