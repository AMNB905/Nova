package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"ammusic/internal/httpx"
)

// ---------------------------------------------------------------------------
// 推荐流 / 相似歌曲 / 相关歌曲 / 百科 / AI 相似 —— 内置 QQ 逆向能力
// ---------------------------------------------------------------------------
//
// 这些接口原先由独立的 qqmusic-api 进程（C:\逆向\qqmusic-api，:8080）提供，
// 后端通过 /rev/qq 转发。现在直接编进本进程，登录态读 CookieStore（cookie.QQ），
// 面板换 cookie 立即生效。
//
// 上游是 musicu.fcg 的 module/method 体系，comm 段带 uin + authst（cookie 里的
// qm_keyst），ct=24 模拟 App；这组参数来自 APK 20.5.0.982 的逆向结论。

const (
	moduleQQRecommendEntrance = "music.recommend.RecommendFeedUnifiedEntrance"
	moduleQQTrackRelation     = "music.recommend.TrackRelationServer"
	moduleQQSongDetail        = "music.musichallSong.SongDetailSvr"
	moduleQQSongInfo          = "music.musichallSong.SongInfoServer"
	moduleQQAiSimilar         = "music.ai.CAiNewSimilarSongSvr"

	methodQQRecommendAppend = "GetRecommendAppendSongs"
	methodQQSimilarSongs    = "GetSimilarSongs"
	methodQQRelateInfo      = "GetRelateInfo"
	methodQQGetSongDetail   = "GetSongDetail"
	methodQQAiSimilar       = "get_new_similar_song_blocks"
)

// discoverComm 是 App 版 comm 段（ct=24 / v=2005000982），authst 用 cookie 里的
// qm_keyst。用网页版 comm 调推荐流会返回空列表，别混用。
type discoverComm struct {
	CT           int    `json:"ct"`
	CV           int    `json:"cv"`
	V            string `json:"v"`
	Uin          string `json:"uin"`
	Format       string `json:"format"`
	Authst       string `json:"authst,omitempty"`
	TmeAppID     string `json:"tmeAppID"`
	TmeLoginType string `json:"tmeLoginType"`
}

type discoverReq struct {
	Module string `json:"module"`
	Method string `json:"method"`
	Param  any    `json:"param"`
}

type discoverEnvelope struct {
	Comm discoverComm `json:"comm"`
	Req0 discoverReq  `json:"req_0"`
}

type discoverResp struct {
	Code int `json:"code"`
	Req0 struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	} `json:"req_0"`
}

// discoverEndpoint 上游网关；QQ_DISCOVER_ENDPOINT 可覆盖（联调/单测）。
func discoverEndpoint() string {
	if v := strings.TrimSpace(os.Getenv("QQ_DISCOVER_ENDPOINT")); v != "" {
		return v
	}
	return "https://u.y.qq.com/cgi-bin/musicu.fcg"
}

// discoverAuthst 取 App 票据：qm_keyst > qqmusic_key > psrf_musickey。
func discoverAuthst(cookieStr string) string {
	for _, k := range []string{"qm_keyst", "qqmusic_key", "psrf_musickey"} {
		if v := cookieValue(cookieStr, k); v != "" {
			return v
		}
	}
	return ""
}

// discoverCall 调一个 module/method，返回 data 段原文。
func (s *server) discoverCall(ctx context.Context, cookieStr, module, method string, param any) (json.RawMessage, error) {
	uin := normalizeQQUIN(cookieStr)
	if uin == "" {
		uin = "0"
	}
	env := discoverEnvelope{
		Comm: discoverComm{
			CT: 24, CV: 0, V: "2005000982", Uin: uin, Format: "json",
			Authst: discoverAuthst(cookieStr), TmeAppID: "qqmusic", TmeLoginType: "2",
		},
		Req0: discoverReq{Module: module, Method: method, Param: param},
	}
	body, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	headers := map[string]string{
		"User-Agent":   "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36",
		"Referer":      "https://y.qq.com/",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	raw, err := s.post(ctx, discoverEndpoint(), body, headers)
	if err != nil {
		return nil, err
	}
	var resp discoverResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("qq 上游返回无法解析: %w", err)
	}
	// 顶层 code 非 0（如 500001）时 req_0 可能整段缺失，不能把零值当成功。
	if resp.Code != 0 {
		return nil, fmt.Errorf("qq 上游拒绝（code=%d）", resp.Code)
	}
	if resp.Req0.Code != 0 {
		return nil, fmt.Errorf("qq 上游业务错误（code=%d）", resp.Req0.Code)
	}
	return resp.Req0.Data, nil
}

// ---------------------------------------------------------------------------
// 歌曲模型：只取展示需要的字段
// ---------------------------------------------------------------------------

type discoverFile struct {
	// MediaMid 是 legacy vkey filename 与文件 hash 用的真实文件 mid。
	MediaMid  string `json:"media_mid"`
	Size128   int64  `json:"size_128mp3"`
	Size320   int64  `json:"size_320mp3"`
	SizeFLAC  int64  `json:"size_flac"`
	SizeHires int64  `json:"size_hires"`
}

// discoverPay 是推荐流曲目的付费标记：pay_play=0 或 time_free=1 才可免费播。
type discoverPay struct {
	PayMonth int `json:"pay_month"`
	PayPlay  int `json:"pay_play"`
	PayDown  int `json:"pay_down"`
	TimeFree int `json:"time_free"`
}

type discoverAlbum struct {
	Mid  string `json:"mid"`
	Name string `json:"name"`
}

type discoverSinger struct {
	Name string `json:"name"`
}

type discoverTrack struct {
	ID       int64            `json:"id"`
	Mid      string           `json:"mid"`
	Name     string           `json:"name"`
	Title    string           `json:"title"`
	Singer   []discoverSinger `json:"singer"`
	Album    discoverAlbum    `json:"album"`
	Interval int              `json:"interval"`
	File     discoverFile     `json:"file"`
	Pay      *discoverPay     `json:"pay"`
}

// freePlay 启发式判断能否免费播（与逆向报告实测一致：pay_play=0 → 匿名 legacy
// vkey 100% 拿到 purl；pay_play=1 → 恒 104003）。pay 缺失按 false 处理。
func (t discoverTrack) freePlay() bool {
	return t.Pay != nil && (t.Pay.PayPlay == 0 || t.Pay.TimeFree == 1)
}

// toSong 把上游 track 转成 App 已经吃惯的 Song（与 /qq/api/search 同一口径）。
func (t discoverTrack) toSong() Song {
	mid := strings.TrimSpace(t.Mid)
	name := strings.TrimSpace(t.Name)
	if name == "" {
		name = strings.TrimSpace(t.Title)
	}
	names := make([]string, 0, len(t.Singer))
	for _, x := range t.Singer {
		if strings.TrimSpace(x.Name) != "" {
			names = append(names, x.Name)
		}
	}
	size, bitrate := pickQuality(t.File.SizeFLAC, t.File.Size320, t.File.Size128, int64(t.Interval))
	song := newSong()
	song.ID = mid
	song.Name = name
	song.Artist = strings.Join(names, "、")
	song.Album = t.Album.Name
	song.Duration = t.Interval
	song.Size = size
	song.Bitrate = bitrate
	song.Cover = songCover(t.Album.Mid)
	song.CoverSmall = smallCover(song.Cover)
	song.Link = "https://y.qq.com/n/ryqq/songDetail/" + mid
	song.Extra.o.set("songmid", mid)
	song.Extra.o.set("song_id", itoa64(t.ID))
	return song
}

// ---------------------------------------------------------------------------
// /qq/api/recommend —— 推荐流（App 首页“猜你喜欢”）
// ---------------------------------------------------------------------------

type recommendOut struct {
	Songs     []Song `json:"songs"`
	HasMore   bool   `json:"has_more"`
	Timestamp int64  `json:"timestamp"`
}

func (s *server) handleRecommend(w http.ResponseWriter, r *http.Request) {
	page := httpx.Clamp(queryIntDefault(r, "page", 0), 0, 50)
	reqType := httpx.Clamp(queryIntDefault(r, "req_type", 1), 0, 10)
	num := httpx.Clamp(queryIntDefault(r, "num", 20), 1, 50)
	data, err := s.discoverCall(r.Context(), s.cookieText(r.Context()), moduleQQRecommendEntrance, methodQQRecommendAppend, map[string]any{
		"Page":          page,
		"ReqType":       reqType,
		"EntranceSongs": []string{},
		"NeedNum":       num,
	})
	if err != nil {
		httpx.Fail(w, 502, "qq 推荐流失败："+err.Error())
		return
	}
	var d struct {
		VecSongs  []struct{ Track discoverTrack } `json:"VecSongs"`
		HasMore   bool                            `json:"HasMore"`
		TimeStamp int64                           `json:"TimeStamp"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		httpx.Fail(w, 502, "qq 推荐流解析失败："+err.Error())
		return
	}
	out := recommendOut{HasMore: d.HasMore, Timestamp: d.TimeStamp, Songs: make([]Song, 0, len(d.VecSongs))}
	for _, x := range d.VecSongs {
		if x.Track.Mid == "" {
			continue
		}
		out.Songs = append(out.Songs, x.Track.toSong())
	}
	httpx.OK0(w, out)
}

// ---------------------------------------------------------------------------
// /qq/api/similar?songid= —— 相似歌曲
// ---------------------------------------------------------------------------
//
// 上游只认数字 songid（不是 songmid）。搜索接口的 extra.song_id 就是这个值。

func (s *server) handleSimilarQQ(w http.ResponseWriter, r *http.Request) {
	rawID := httpx.Q(r, "songid")
	if rawID == "" {
		rawID = httpx.Q(r, "id")
	}
	songID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || songID <= 0 {
		httpx.Fail(w, 400, "缺少数字 songid（搜索结果的 extra.song_id），songmid 不能直接用")
		return
	}
	data, err := s.discoverCall(r.Context(), s.cookieText(r.Context()), moduleQQTrackRelation, methodQQSimilarSongs, map[string]any{
		"songid": songID, "bluetooth": 0, "ext": "",
	})
	if err != nil {
		httpx.Fail(w, 502, "qq 相似歌曲失败："+err.Error())
		return
	}
	var d struct {
		VecSong    []struct{ Track discoverTrack } `json:"vecSong"`
		VecSongNew []struct{ Track discoverTrack } `json:"vecSongNew"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		httpx.Fail(w, 502, "qq 相似歌曲解析失败："+err.Error())
		return
	}
	tracks := make([]discoverTrack, 0, len(d.VecSong)+len(d.VecSongNew))
	for _, x := range d.VecSong {
		tracks = append(tracks, x.Track)
	}
	if len(tracks) == 0 {
		for _, x := range d.VecSongNew {
			tracks = append(tracks, x.Track)
		}
	}
	out := make([]Song, 0, len(tracks))
	for _, t := range tracks {
		if t.Mid == "" {
			continue
		}
		out = append(out, t.toSong())
	}
	httpx.OK0(w, out)
}

// ---------------------------------------------------------------------------
// /qq/api/relate?mid= —— 相关歌曲 / 同曲异版
// ---------------------------------------------------------------------------

func (s *server) handleRelate(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	data, err := s.discoverCall(r.Context(), s.cookieText(r.Context()), moduleQQSongDetail, methodQQRelateInfo, map[string]any{
		"songMid": mid, "simple": 0,
	})
	if err != nil {
		httpx.Fail(w, 502, "qq 相关歌曲失败："+err.Error())
		return
	}
	httpx.OK0(w, json.RawMessage(data))
}

// ---------------------------------------------------------------------------
// /qq/api/wiki?mid=&html=1 —— 歌曲百科
// ---------------------------------------------------------------------------

type wikiSongOut struct {
	Mid       string            `json:"mid"`
	Name      string            `json:"name"`
	Desc      string            `json:"desc"`
	Album     string            `json:"album"`
	AlbumMid  string            `json:"album_mid"`
	Cover     string            `json:"cover"`
	Company   string            `json:"company,omitempty"`
	Language  string            `json:"language,omitempty"`
	Genre     string            `json:"genre,omitempty"`
	Authors   map[string]string `json:"authors,omitempty"`
	Singers   []string          `json:"singers,omitempty"`
	WikiURL   string            `json:"wiki_url"`
	PageURL   string            `json:"page_url"`
	HasDetail int               `json:"has_detail"`
	HTML      string            `json:"html,omitempty"`
}

func (s *server) fetchWikiSong(ctx context.Context, cookieStr, mid string) (wikiSongOut, error) {
	data, err := s.discoverCall(ctx, cookieStr, moduleQQSongInfo, methodQQGetSongDetail, map[string]any{
		"songMid": mid,
	})
	if err != nil {
		return wikiSongOut{}, err
	}
	var d struct {
		Basic struct {
			Name      string `json:"name"`
			Desc      string `json:"desc"`
			WikiURL   string `json:"wikiurl"`
			JumpURL   string `json:"jumpURL"`
			HasDetail int    `json:"hasDetail"`
			Album     struct {
				Mid  string `json:"mid"`
				Name string `json:"name"`
			} `json:"album"`
		} `json:"basic"`
		Ex struct {
			CompanyName string `json:"companyName"`
			Language    string `json:"language"`
			Genre       string `json:"genre"`
		} `json:"ex"`
		SingerList []struct {
			Name string `json:"name"`
		} `json:"singerList"`
		SongAuthor struct {
			WordAuthor     struct{ Name string } `json:"wordAuthor"`
			MusicAuthor    struct{ Name string } `json:"musicAuthor"`
			ProducerAuthor struct{ Name string } `json:"producerAuthor"`
			ArrangerAuthor struct{ Name string } `json:"ArrangerAuthor"`
		} `json:"songAuthor"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return wikiSongOut{}, err
	}
	out := wikiSongOut{
		Mid:       mid,
		Name:      d.Basic.Name,
		Desc:      d.Basic.Desc,
		Album:     d.Basic.Album.Name,
		AlbumMid:  d.Basic.Album.Mid,
		Cover:     songCover(d.Basic.Album.Mid),
		Company:   d.Ex.CompanyName,
		Language:  d.Ex.Language,
		Genre:     d.Ex.Genre,
		WikiURL:   d.Basic.WikiURL,
		PageURL:   d.Basic.JumpURL,
		HasDetail: d.Basic.HasDetail,
		Authors:   map[string]string{},
	}
	if out.PageURL == "" {
		out.PageURL = "https://i2.y.qq.com/n3/client/pages/music_wiki/index.html?songmid=" + mid + "&songtype=0&_hidehd=1&_miniplayer=1"
	}
	for k, v := range map[string]string{
		"word":     d.SongAuthor.WordAuthor.Name,
		"music":    d.SongAuthor.MusicAuthor.Name,
		"producer": d.SongAuthor.ProducerAuthor.Name,
		"arranger": d.SongAuthor.ArrangerAuthor.Name,
	} {
		if strings.TrimSpace(v) != "" {
			out.Authors[k] = v
		}
	}
	for _, sg := range d.SingerList {
		if strings.TrimSpace(sg.Name) != "" {
			out.Singers = append(out.Singers, sg.Name)
		}
	}
	return out, nil
}

func (s *server) handleWiki(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	out, err := s.fetchWikiSong(r.Context(), s.cookieText(r.Context()), mid)
	if err != nil {
		httpx.Fail(w, 502, "qq 百科失败："+err.Error())
		return
	}
	if httpx.Q(r, "html") == "1" || strings.EqualFold(httpx.Q(r, "html"), "true") {
		page := out.WikiURL
		if page == "" {
			page = out.PageURL
		}
		reqHeaders := map[string]string{"User-Agent": uaPC, "Referer": "https://y.qq.com/"}
		setCookieHeader(reqHeaders, s.cookieText(r.Context()))
		if body, err := s.get(r.Context(), page, reqHeaders); err == nil {
			out.HTML = string(body)
		} else {
			httpx.Fail(w, 502, "qq 百科页面抓取失败："+err.Error())
			return
		}
	}
	httpx.OK0(w, out)
}

// ---------------------------------------------------------------------------
// /qq/api/ai-similar?num= —— AI 相似推荐
// ---------------------------------------------------------------------------

func (s *server) handleAiSimilar(w http.ResponseWriter, r *http.Request) {
	num := httpx.Clamp(queryIntDefault(r, "num", 20), 1, 50)
	cookieStr := s.cookieText(r.Context())
	uin := normalizeQQUIN(cookieStr)
	data, err := s.discoverCall(r.Context(), cookieStr, moduleQQAiSimilar, methodQQAiSimilar, map[string]any{
		"uin": uin, "need_num": num,
	})
	if err != nil {
		httpx.Fail(w, 502, "qq AI 相似失败："+err.Error())
		return
	}
	httpx.OK0(w, json.RawMessage(data))
}
