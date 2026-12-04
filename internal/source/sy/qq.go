package sy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/upstream"
)

// QQ Music home feeds, ported from sy/qq_recommend.php and sy/qq_toplist.php.
const (
	qqUA          = "Mozilla/5.0 (Linux; Android 13; NeriPlayer) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Mobile Safari/537.36"
	qqReferer     = "https://y.qq.com/"
	qqToplistID   = 26
	qqDissCatgory = 10000000
	qqTimeout     = 15 * time.Second
)

// qqExtra is the "extra" object of a QQ song row.
type qqExtra struct {
	SongMID string `json:"songmid"`
	SongID  string `json:"song_id"`
	TopRank int    `json:"top_rank"`
}

// qqSong is the Song.fromJson aligned row used by hot / detail / radar / search.
type qqSong struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Artist    string   `json:"artist"`
	Album     string   `json:"album"`
	Duration  int      `json:"duration"`
	Size      int64    `json:"size"`
	Bitrate   int      `json:"bitrate"`
	Cover     string   `json:"cover"`
	Link      string   `json:"link"`
	IsVIP     bool     `json:"is_vip"`
	IsInvalid bool     `json:"is_invalid"`
	Source    string   `json:"source"`
	Extra     *qqExtra `json:"extra,omitempty"`
}

// qqToplistSong adds top_rank (qq_toplist.php).
type qqToplistSong struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Duration int     `json:"duration"`
	Size     int64   `json:"size"`
	Bitrate  int     `json:"bitrate"`
	Cover    string  `json:"cover"`
	Source   string  `json:"source"`
	TopRank  int     `json:"top_rank"`
	Extra    qqExtra `json:"extra"`
}

// qqPlaylist is the PlaylistSummary aligned row.
type qqPlaylist struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	PicURL     string `json:"picUrl"`
	PlayCount  int64  `json:"playCount"`
	TrackCount int64  `json:"trackCount"`
	Creator    string `json:"creator"`
	Source     string `json:"source"`
}

// qqSearchSong mirrors Model::song from the removed third-party QQ backend.
type qqSearchSong struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Artist     string  `json:"artist"`
	Album      string  `json:"album"`
	AlbumID    string  `json:"album_id"`
	Duration   int     `json:"duration"`
	Size       int64   `json:"size"`
	Bitrate    int     `json:"bitrate"`
	Source     string  `json:"source"`
	URL        string  `json:"url"`
	Ext        string  `json:"ext"`
	Cover      string  `json:"cover"`
	CoverSmall string  `json:"cover_small"`
	Link       string  `json:"link"`
	Extra      qqExtra `json:"extra"`
	IsInvalid  bool    `json:"is_invalid"`
	IsVIP      bool    `json:"is_vip"`
}

func qqArtistText(singers []any) string {
	names := make([]string, 0, 2)
	for _, raw := range singers {
		s := jmap(raw)
		if name := getStr(s, "name"); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, " / ")
}

func qqCoverURL(albumMid string) string {
	if albumMid == "" {
		return ""
	}
	return "https://y.gtimg.cn/music/photo_new/T002R300x300M000" + albumMid + ".jpg"
}

// rawURLEncode matches PHP rawurlencode (space → %20).
func rawURLEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func (h *handlers) qqGet(ctx context.Context, target, cookie string) ([]byte, error) {
	headers := map[string]string{
		"Referer":         qqReferer,
		"Accept":          "application/json, text/plain, */*",
		"Accept-Language": "zh-CN,zh;q=0.9",
		"User-Agent":      qqUA,
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     target,
		Headers: headers,
		Timeout: qqTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("HTTP 请求失败: %v", err)
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, &upstreamStatusError{status: resp.Status, msg: fmt.Sprintf("HTTP %d", resp.Status)}
	}
	return resp.Body, nil
}

// qqJSON decodes a QQ response, unwrapping the common JSONP envelope.
//
// The PHP version retries with a GBK → UTF-8 conversion when the first decode
// fails; that fallback needs a GBK table which is not available without an extra
// module, so invalid payloads surface as "JSON 解析失败" like a failed PHP decode.
func qqJSON(raw []byte) (map[string]any, error) {
	s := strings.TrimSpace(string(raw))
	if i := strings.IndexByte(s, '('); i >= 0 && strings.HasSuffix(s, ")") {
		s = s[i+1 : len(s)-1]
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err == nil && out != nil {
		return out, nil
	}
	return nil, errors.New("JSON 解析失败")
}

func qqQuality(sizeFlac, size320, size128, interval int64) (int64, int) {
	switch {
	case sizeFlac > 0:
		bitrate := 800
		if interval > 0 {
			bitrate = int(sizeFlac * 8 / 1000 / interval)
		}
		return sizeFlac, bitrate
	case size320 > 0:
		return size320, 320
	default:
		return size128, 128
	}
}

// qqPickSize follows qq_recommend.php: flac > 320 > 128, bitrate 320/128.
func qqPickSize(sizeFlac, size320, size128 int64) (int64, int) {
	switch {
	case sizeFlac > 0:
		return sizeFlac, 320
	case size320 > 0:
		return size320, 320
	case size128 > 0:
		return size128, 128
	}
	return 0, 0
}

func qqSongRow(d map[string]any, extra bool) qqSong {
	songmid := getStr(d, "songmid")
	pay := getMap(d, "pay")
	size, bitrate := qqPickSize(int64(getInt(d, "sizeflac")), int64(getInt(d, "size320")), int64(getInt(d, "size128")))
	row := qqSong{
		ID:        songmid,
		Name:      getStr(d, "songname"),
		Artist:    qqArtistText(getArr(d, "singer")),
		Album:     getStr(d, "albumname"),
		Duration:  getInt(d, "interval"),
		Size:      size,
		Bitrate:   bitrate,
		Cover:     qqCoverURL(getStr(d, "albummid")),
		Link:      "https://y.qq.com/n/ryqq/songDetail/" + songmid,
		IsVIP:     getInt(pay, "payplay") == 1,
		IsInvalid: false,
		Source:    "qq",
	}
	if extra {
		row.Extra = &qqExtra{SongMID: songmid, SongID: getStr(d, "songid")}
	}
	return row
}

// qqFetchToplist is qq_fetch_toplist().
func (h *handlers) qqFetchToplist(ctx context.Context, limit int, cookie string) ([]qqSong, error) {
	target := "https://c.y.qq.com/v8/fcg-bin/fcg_v8_toplist_cp.fcg?format=json&topid=" +
		strconv.Itoa(qqToplistID) + "&page=detail&type=top"
	raw, err := h.qqGet(ctx, target, cookie)
	if err != nil {
		return nil, err
	}
	root, err := qqJSON(raw)
	if err != nil {
		return nil, err
	}
	if getInt(root, "code") != 0 {
		return nil, fmt.Errorf("QQ 热歌榜接口错误: code=%s", qqCodeText(root))
	}
	items := make([]qqSong, 0, limit)
	for _, entryRaw := range getArr(root, "songlist") {
		if len(items) >= limit {
			break
		}
		entry := jmap(entryRaw)
		d := getMap(entry, "data")
		songmid := getStr(d, "songmid")
		songname := getStr(d, "songname")
		if songmid == "" || songname == "" {
			continue
		}
		row := qqSongRow(d, true)
		if row.Extra != nil {
			row.Extra.TopRank = getInt(entry, "cur_count")
		}
		items = append(items, row)
	}
	return items, nil
}

// qqFetchPlaylists is qq_fetch_playlists().
func (h *handlers) qqFetchPlaylists(ctx context.Context, limit int, cookie string) ([]qqPlaylist, error) {
	target := "https://c.y.qq.com/splcloud/fcgi-bin/fcg_get_diss_by_tag.fcg" +
		"?format=json&inCharset=utf8&outCharset=utf-8&sin=10&size=30&categoryId=" +
		strconv.Itoa(qqDissCatgory) + "&typeId=1"
	raw, err := h.qqGet(ctx, target, cookie)
	if err != nil {
		return nil, err
	}
	root, err := qqJSON(raw)
	if err != nil {
		return nil, err
	}
	if getInt(root, "code") != 0 {
		return nil, fmt.Errorf("QQ 精选歌单接口错误: code=%s", qqCodeText(root))
	}
	items := make([]qqPlaylist, 0, limit)
	for _, raw := range getArr(getMap(root, "data"), "list") {
		if len(items) >= limit {
			break
		}
		o := jmap(raw)
		dissid := getStr(o, "dissid")
		dissname := getStr(o, "dissname")
		if dissid == "" || dissname == "" {
			continue
		}
		img := getStr(o, "imgurl")
		if strings.HasPrefix(img, "http://") {
			img = "https://" + img[7:]
		}
		items = append(items, qqPlaylist{
			ID:         dissid,
			Name:       dissname,
			PicURL:     img,
			PlayCount:  int64(getInt(o, "listennum")),
			TrackCount: int64(getInt(o, "songnum")),
			Creator:    getStr(getMap(o, "creator"), "name"),
			Source:     "qq",
		})
	}
	return items, nil
}

// qqFetchPlaylistDetail is qq_fetch_playlist_detail().
func (h *handlers) qqFetchPlaylistDetail(ctx context.Context, disstid string, limit int, cookie string) ([]qqSong, error) {
	target := "https://c.y.qq.com/v8/fcg-bin/fcg_v8_playlist_cp.fcg" +
		"?format=json&id=" + rawURLEncode(disstid) +
		"&g_tk=5381&loginUin=0&hostUin=0&inCharset=utf8&outCharset=utf-8&platform=yqq.json&needNewCode=0"
	raw, err := h.qqGet(ctx, target, cookie)
	if err != nil {
		return nil, err
	}
	root, err := qqJSON(raw)
	if err != nil {
		return nil, err
	}
	if getInt(root, "code") != 0 {
		return nil, fmt.Errorf("QQ 歌单详情接口错误: code=%s", qqCodeText(root))
	}
	cdlist := getArr(getMap(root, "data"), "cdlist")
	var songlist []any
	if len(cdlist) > 0 {
		songlist = getArr(jmap(cdlist[0]), "songlist")
	}
	items := make([]qqSong, 0, limit)
	for _, raw := range songlist {
		if len(items) >= limit {
			break
		}
		d := jmap(raw)
		if getStr(d, "songmid") == "" || getStr(d, "songname") == "" {
			continue
		}
		items = append(items, qqSongRow(d, false))
	}
	return items, nil
}

func qqCodeText(root map[string]any) string {
	if v, ok := root["code"]; ok {
		return jstr(v)
	}
	return "unknown"
}

// qqIsVIP performs the music.vkey probe used by the removed third-party backend
// (QQMusic::isVipAccount) and memoises the answer for 10 minutes in the KV so a
// busy search endpoint does not hammer u.y.qq.com.
func (h *handlers) qqIsVIP(ctx context.Context, cookie string) bool {
	if cookie == "" {
		return false
	}
	const key = "sy:qq:vip"
	if v, err := h.d.KV.Get(ctx, key); err == nil {
		return v == "1"
	}
	guid := strconv.FormatInt(time.Now().UnixNano()%9000000000+1000000000, 10)
	songmid := "004YZbkL2MNHoY"
	payload := map[string]any{
		"comm": map[string]any{
			"cv": 4747474, "ct": 24, "format": "json", "inCharset": "utf-8",
			"outCharset": "utf-8", "notice": 0, "platform": "yqq.json", "needNewCode": 1, "uin": 0,
		},
		"req_1": map[string]any{
			"module": "music.vkey.GetVkey",
			"method": "UrlGetVkey",
			"param": map[string]any{
				"guid": guid, "songmid": []string{songmid}, "songtype": []int{0},
				"uin": "0", "loginflag": 1, "platform": "20",
				"filename": []string{"M500" + songmid + songmid + ".mp3"},
			},
		},
	}
	body, _ := phpJSON(payload)
	headers := map[string]string{
		"User-Agent":   "Mozilla/5.0 (iPhone; CPU iPhone OS 9_1 like Mac OS X) AppleWebKit/601.1.46 (KHTML, like Gecko) Version/9.0 Mobile/13B143 Safari/601.1",
		"Referer":      "http://y.qq.com",
		"Content-Type": "application/json",
		"Cookie":       cookie,
	}
	vip := false
	if resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method:  http.MethodPost,
		URL:     "https://u.y.qq.com/cgi-bin/musicu.fcg",
		Body:    body,
		Headers: headers,
		Timeout: qqTimeout,
	}); err == nil && resp.Status == http.StatusOK {
		if root, err := qqJSON(resp.Body); err == nil {
			req1 := getMap(root, "req_1")
			info := getArr(getMap(req1, "data"), "midurlinfo")
			if len(info) > 0 && getStr(jmap(info[0]), "purl") != "" {
				vip = true
			} else if getInt(req1, "code") != 0 {
				return false
			}
		}
	}
	val := "0"
	if vip {
		val = "1"
	}
	_ = h.d.KV.Set(ctx, key, val, 10*time.Minute)
	return vip
}

func smallCover(cover string) string {
	if cover == "" {
		return ""
	}
	if strings.Contains(cover, "photo_new/T002R") {
		return replaceCoverSize(cover, "T002R300x300")
	}
	if strings.Contains(cover, "music_cover/") {
		return replaceLastSize(cover, "300")
	}
	return cover
}

func upgradeCover(cover string) string {
	if cover == "" {
		return ""
	}
	if strings.Contains(cover, "photo_new/T002R") {
		return replaceCoverSize(cover, "T002R1500x1500")
	}
	if strings.Contains(cover, "music_cover/") {
		return replaceLastSize(cover, "1000")
	}
	return cover
}

// replaceCoverSize rewrites T002R{w}x{w} inside a photo_new URL.
func replaceCoverSize(cover, size string) string {
	idx := strings.Index(cover, "T002R")
	if idx < 0 {
		return cover
	}
	rest := cover[idx+len("T002R"):]
	end := strings.IndexByte(rest, '/')
	if end < 0 {
		return cover
	}
	return cover[:idx] + size + rest[end:]
}

// replaceLastSize rewrites the trailing "/<digits>" of a music_cover URL.
func replaceLastSize(cover, size string) string {
	idx := strings.LastIndex(cover, "/")
	if idx < 0 {
		return cover
	}
	tail := cover[idx+1:]
	digits := 0
	for digits < len(tail) && tail[digits] >= '0' && tail[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return cover
	}
	return cover[:idx+1] + size + tail[digits:]
}

// qqSearch replaces the third-party /Music/qq/api/search hop with the same QQ
// upstream the third party used (soso/fcgi-bin/search_for_qq_cp).
func (h *handlers) qqSearch(ctx context.Context, keyword string, limit int, cookie string) ([]qqSearchSong, error) {
	n := limit
	if n < 1 {
		n = 1
	}
	if n > 60 {
		n = 60
	}
	target := "http://c.y.qq.com/soso/fcgi-bin/search_for_qq_cp?w=" + rawURLEncode(keyword) +
		"&format=json&p=1&n=" + strconv.Itoa(n)
	headers := map[string]string{
		"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 9_1 like Mac OS X) AppleWebKit/601.1.46 (KHTML, like Gecko) Version/9.0 Mobile/13B143 Safari/601.1",
		"Referer":    "http://m.y.qq.com",
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method: http.MethodGet, URL: target, Headers: headers, Timeout: qqTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("QQ 搜索接口错误: %v", err)
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, &upstreamStatusError{status: resp.Status, msg: fmt.Sprintf("HTTP %d", resp.Status)}
	}
	root, err := qqJSON(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("QQ 搜索接口错误: %v", err)
	}
	vip := h.qqIsVIP(ctx, cookie)
	items := make([]qqSearchSong, 0, n)
	songBlock := getMap(getMap(root, "data"), "song")
	for _, raw := range getArr(songBlock, "list") {
		item := jmap(raw)
		if item == nil {
			continue
		}
		pay := getMap(item, "pay")
		if !vip && getInt(pay, "payplay") == 1 {
			continue
		}
		names := make([]string, 0, 2)
		for _, s := range getArr(item, "singer") {
			names = append(names, getStr(jmap(s), "name"))
		}
		songmid := getStr(item, "songmid")
		cover := ""
		if albumMid := getStr(item, "albummid"); albumMid != "" {
			cover = "https://y.gtimg.cn/music/photo_new/T002R1500x1500M000" + albumMid + ".jpg"
		}
		size, bitrate := qqQuality(
			int64(getInt(item, "sizeflac")),
			int64(getInt(item, "size320")),
			int64(getInt(item, "size128")),
			int64(getInt(item, "interval")),
		)
		items = append(items, qqSearchSong{
			ID:         songmid,
			Name:       getStr(item, "songname"),
			Artist:     strings.Join(names, "、"),
			Album:      getStr(item, "albumname"),
			Duration:   getInt(item, "interval"),
			Size:       size,
			Bitrate:    bitrate,
			Source:     "qq",
			URL:        "",
			Ext:        "",
			Cover:      cover,
			CoverSmall: smallCover(cover),
			Link:       "https://y.qq.com/n/ryqq/songDetail/" + songmid,
			Extra:      qqExtra{SongMID: songmid, SongID: getStr(item, "songid")},
			IsInvalid:  false,
			IsVIP:      vip,
		})
		if len(items) >= n {
			break
		}
	}
	return items, nil
}

// qqCategoryPlaylists replaces the third-party /api/playlist/category hop with
// the direct fcg_get_diss_by_tag call the third party used.
func (h *handlers) qqCategoryPlaylists(ctx context.Context, categoryID string, limit int, cookie string) ([]qqPlaylist, error) {
	if categoryID == "" {
		categoryID = "10000000"
	}
	if limit < 1 {
		limit = 20
	}
	target := "https://c.y.qq.com/splcloud/fcgi-bin/fcg_get_diss_by_tag.fcg" +
		"?picmid=1&rnd=0.1&gtk=5381&loginUin=0&hostUin=0&format=json&inCharset=utf8" +
		"&outCharset=utf-8&notice=0&platform=yqq.json&needNewCode=0" +
		"&categoryId=" + rawURLEncode(categoryID) + "&sortId=5&sin=0&ein=" + strconv.Itoa(limit-1)
	raw, err := h.qqGet(ctx, target, cookie)
	if err != nil {
		return nil, err
	}
	root, err := qqJSON(raw)
	if err != nil {
		return nil, err
	}
	if getInt(root, "code") != 0 {
		return nil, fmt.Errorf("QQ 分类歌单接口错误: code=%s", qqCodeText(root))
	}
	items := make([]qqPlaylist, 0, limit)
	for _, raw := range getArr(getMap(root, "data"), "list") {
		o := jmap(raw)
		id := strings.TrimSpace(getStr(o, "dissid"))
		name := strings.TrimSpace(getStr(o, "dissname"))
		if id == "" || name == "" {
			continue
		}
		cover := getStr(o, "imgurl")
		if strings.HasPrefix(cover, "http://") {
			cover = "https://" + cover[7:]
		}
		track := getInt(o, "song_count")
		if track == 0 {
			track = getInt(o, "song_num")
		}
		items = append(items, qqPlaylist{
			ID:         id,
			Name:       name,
			PicURL:     upgradeCover(cover),
			PlayCount:  int64(getInt(o, "listennum")),
			TrackCount: int64(track),
			Creator:    getStr(getMap(o, "creator"), "name"),
			Source:     "qq",
		})
		if len(items) >= limit {
			break
		}
	}
	if len(items) == 0 {
		return nil, errors.New("QQ 分类歌单为空")
	}
	return items, nil
}
