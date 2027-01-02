package qq

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"time"
)

type vkeyComm struct {
	Cv          int    `json:"cv"`
	Ct          int    `json:"ct"`
	Format      string `json:"format"`
	InCharset   string `json:"inCharset"`
	OutCharset  string `json:"outCharset"`
	Notice      int    `json:"notice"`
	Platform    string `json:"platform"`
	NeedNewCode int    `json:"needNewCode"`
	Uin         int    `json:"uin"`
}

type vkeyParam struct {
	Guid      string   `json:"guid"`
	Songmid   []string `json:"songmid"`
	Songtype  []int    `json:"songtype"`
	Uin       string   `json:"uin"`
	Loginflag int      `json:"loginflag"`
	Platform  string   `json:"platform"`
	Filename  []string `json:"filename"`
}

type vkeyReq struct {
	Module string    `json:"module"`
	Method string    `json:"method"`
	Param  vkeyParam `json:"param"`
}

type vkeyBody struct {
	Comm vkeyComm `json:"comm"`
	Req1 vkeyReq  `json:"req_1"`
}

func defaultVkeyComm() vkeyComm {
	return vkeyComm{
		Cv: 4747474, Ct: 24, Format: "json",
		InCharset: "utf-8", OutCharset: "utf-8",
		Notice: 0, Platform: "yqq.json", NeedNewCode: 1, Uin: 0,
	}
}

// qualityMap is the full prefix -> extension table, order preserved like PHP.
// qualityMapKeys lists download prefixes in preference order: lossless first,
// then mp3/m4a, and only at the very end the legacy ogg "RS0x" placeholders that
// QQ still returns for tracks the account cannot play in full.
var qualityMapKeys = []string{
	"AI00", "Q001", "Q000", "F000", "A000",
	"M800", "C600", "M500", "C400", "C320", "C200",
	"O600", "O801", "RS03", "RS02", "RS01",
}

var qualityExt = map[string]string{
	"AI00": "flac", "Q001": "flac", "Q000": "flac", "F000": "flac", "A000": "flac",
	"RS03": "ogg", "RS02": "ogg", "RS01": "ogg", "O801": "ogg", "O600": "ogg",
	"M800": "mp3", "C600": "m4a", "C400": "m4a", "M500": "mp3", "C320": "m4a", "C200": "m4a",
}

var nonVipPrefixes = []string{"M500", "C400", "C320", "C200", "O600", "O801", "RS02", "RS01", "RS03"}

var qualityLevels = map[string][]string{
	"flac": {"AI00", "Q001", "Q000", "F000", "A000"},
	"320":  {"M800"},
	"128":  {"M500"},
	"aac":  {"C400", "C320", "C200"},
}

var qualityOrder = []string{"flac", "320", "128", "aac"}

// search prefers the desktop gateway; the legacy soso fcgi host now answers 500
// for most networks, so it is kept only as a fallback.
func (s *server) search(ctx context.Context, cookieStr, keyword string, limit int) ([]Song, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 60 {
		limit = 60
	}
	if songs, err := s.searchMusicu(ctx, cookieStr, keyword, limit); err == nil && len(songs) > 0 {
		return songs, nil
	}
	return s.searchSoso(ctx, cookieStr, keyword, limit)
}

func (s *server) searchMusicu(ctx context.Context, cookieStr, keyword string, limit int) ([]Song, error) {
	for attempt := 0; attempt < 2; attempt++ {
		songs, retry, err := s.searchMusicuOnce(ctx, cookieStr, keyword, limit)
		if err == nil && len(songs) > 0 {
			return songs, nil
		}
		if !retry || attempt == 1 {
			return songs, err
		}
		// QQ 网关对突发请求会回 2001/500003（限流），短暂退避后重试一次。
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return nil, errParse("qq search failed")
}

func (s *server) searchMusicuOnce(ctx context.Context, cookieStr, keyword string, limit int) ([]Song, bool, error) {
	payload := jsonBody(objOf(
		"comm", objOf("ct", 19, "cv", 1859, "uin", "0"),
		"req", objOf(
			"module", "music.search.SearchCgiService",
			"method", "DoSearchForQQMusicDesktop",
			"param", objOf(
				"num_per_page", limit, "page_num", 1,
				"query", keyword, "search_type", 0,
			),
		),
	))
	headers := map[string]string{
		"User-Agent":   uaIPhone,
		"Referer":      "http://y.qq.com",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return nil, false, err
	}
	res, ok := decodeObj(body)

	if !ok {
		return nil, false, errParse("qq search json parse error")
	}
	req := jobj(res.get("req"))
	if code := jint(req.get("code")); code != 0 {
		retry := code == 2001 || code == 500003
		return nil, retry, errParse("qq search gateway error: code=" + itoa64(code))
	}

	isVip, err := s.isVipAccount(ctx, cookieStr)
	if err != nil {
		return nil, false, err
	}

	songs := make([]Song, 0, limit)
	for _, it := range jarr(jobj(jobj(jobj(req.get("data")).get("body")).get("song")).get("list")) {
		item := jobj(it)
		if item == nil {
			continue
		}
		if !isVip && jloose1(jobj(item.get("pay")).get("payplay")) {
			continue
		}
		artistNames := make([]string, 0, 2)
		for _, sv := range jarr(item.get("singer")) {
			artistNames = append(artistNames, jstr(jobj(sv).get("name")))
		}
		album := jobj(item.get("album"))
		albumMid := jstr(album.get("mid"))
		cover := ""
		if albumMid != "" {
			cover = songCover(albumMid)
		}
		file := jobj(item.get("file"))
		size, bitrate := pickQuality(
			jint(file.get("size_flac")),
			jint(file.get("size_320mp3")),
			jint(file.get("size_128mp3")),
			jint(item.get("interval")),
		)
		song := newSong()
		song.ID = jstr(item.get("mid"))
		song.Name = jstr(item.get("name"))
		song.Artist = strings.Join(artistNames, "、")
		song.Album = jstr(album.get("name"))
		song.Duration = int(jint(item.get("interval")))
		song.Size = size
		song.Bitrate = bitrate
		song.Cover = cover
		song.CoverSmall = smallCover(cover)
		song.Link = "https://y.qq.com/n/ryqq/songDetail/" + song.ID
		song.Extra.o.set("songmid", song.ID)
		song.Extra.o.set("song_id", strOrZero(item.get("id")))
		songs = append(songs, song)
	}
	return songs, false, nil
}

func (s *server) searchSoso(ctx context.Context, cookieStr, keyword string, limit int) ([]Song, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 60 {
		limit = 60
	}
	apiURL := "http://c.y.qq.com/soso/fcgi-bin/search_for_qq_cp?" +
		urlEnc("w", keyword, "format", "json", "p", "1", "n", itoa(limit))
	headers := map[string]string{
		"User-Agent": uaIPhone,
		"Referer":    "http://m.y.qq.com",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq json parse error")
	}

	isVip, err := s.isVipAccount(ctx, cookieStr)
	if err != nil {
		return nil, err
	}

	songs := make([]Song, 0, limit)
	items := jarr(jobj(jobj(resp.get("data")).get("song")).get("list"))
	for _, it := range items {
		item := jobj(it)
		if item == nil {
			continue
		}
		if !isVip && jloose1(jobj(item.get("pay")).get("payplay")) {
			continue
		}
		artistNames := make([]string, 0, 2)
		for _, sv := range jarr(item.get("singer")) {
			artistNames = append(artistNames, jstr(jobj(sv).get("name")))
		}
		albumMid := jstr(item.get("albummid"))
		cover := ""
		if !jempty(item.get("albummid")) {
			cover = songCover(albumMid)
		}
		size, bitrate := pickQuality(
			jint(item.get("sizeflac")),
			jint(item.get("size320")),
			jint(item.get("size128")),
			jint(item.get("interval")),
		)
		song := newSong()
		song.ID = jstr(item.get("songmid"))
		song.Name = jstr(item.get("songname"))
		song.Artist = strings.Join(artistNames, "、")
		song.Album = jstr(item.get("albumname"))
		song.Duration = int(jint(item.get("interval")))
		song.Size = size
		song.Bitrate = bitrate
		song.Cover = cover
		song.CoverSmall = smallCover(cover)
		song.Link = "https://y.qq.com/n/ryqq/songDetail/" + jstr(item.get("songmid"))
		song.Extra.o.set("songmid", jstr(item.get("songmid")))
		song.Extra.o.set("song_id", jstr(item.get("songid")))
		songs = append(songs, song)
	}
	return songs, nil
}

func (s *server) hotkey(ctx context.Context, cookieStr string, num int) ([]*OObj, error) {
	if num < 1 {
		num = 1
	}
	if num > 30 {
		num = 30
	}
	payload := jsonBody(objOf(
		"comm", objOf("uin", 0, "format", "json", "ct", 24, "cv", 0),
		"req_0", objOf(
			"module", "music.musicsearch.HotkeyService",
			"method", "GetHotkeyAllBusinessForQQMusicMobile",
			"param", objOf("key", "", "num", num),
		),
	))
	headers := map[string]string{
		"User-Agent":   "QQMusic/20.7.5.8",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return nil, err
	}
	res, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq hotkey json parse error")
	}
	req0 := jobj(res.get("req_0"))
	if rawCode := req0.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
		return nil, errParse("qq hotkey gateway error: " + phpVarExport(rawCode))
	}
	vec := jarr(jobj(jobj(jobj(req0.get("data")).get("map_business_hotkey")).get("hotkey")).get("vec_hotkey"))
	items := make([]*OObj, 0, num)
	for _, vv := range vec {
		v := jobj(vv)
		if v == nil {
			continue
		}
		query := v.get("query")
		if !jisset(query) {
			query = v.get("title")
			if !jisset(query) {
				query = ""
			}
		}
		cover := ""
		if v.has("cover_pic_url") {
			cover = reCoverT002R.ReplaceAllString(jstr(v.get("cover_pic_url")), "T002R1500x1500")
		}
		items = append(items, objOf(
			"title", jstr(v.get("title")),
			"query", jstr(query),
			"score", jstr(v.get("score")),
			"order", jint(jobj(v.get("order_info")).get("order_num")),
			"cover", cover,
			"track_id", jstr(jobj(v.get("custom_param")).get("track_id")),
		))
		if len(items) >= num {
			break
		}
	}
	return items, nil
}

func (s *server) fetchSongDetail(ctx context.Context, cookieStr, songMID string) (Song, error) {
	apiURL := "https://c.y.qq.com/v8/fcg-bin/fcg_play_single_song.fcg?" +
		urlEnc("songmid", songMID, "format", "json")
	headers := map[string]string{
		"User-Agent": uaIPhone,
		"Referer":    "http://m.y.qq.com",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return Song{}, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return Song{}, errParse("qq detail json parse error")
	}
	data := jarr(resp.get("data"))
	if len(data) == 0 || jempty(resp.get("data")) {
		return Song{}, errParse("song detail not found")
	}
	return buildSongFromDetail(jobj(data[0])), nil
}

func buildSongFromDetail(item *OObj) Song {
	var artistNames []string
	for _, sv := range jarr(item.get("singer")) {
		artistNames = append(artistNames, jstr(jobj(sv).get("name")))
	}
	albumObj := jobj(item.get("album"))
	albumMid := jstr(albumObj.get("mid"))
	cover := ""
	if !jempty(albumObj.get("mid")) {
		cover = songCover(albumMid)
	}
	song := newSong()
	song.ID = jstr(item.get("mid"))
	song.Name = jstr(item.get("name"))
	song.Artist = strings.Join(artistNames, "、")
	song.Album = jstr(albumObj.get("name"))
	song.Duration = int(jint(item.get("interval")))
	song.Cover = cover
	song.CoverSmall = smallCover(cover)
	song.Link = "https://y.qq.com/n/ryqq/songDetail/" + jstr(item.get("mid"))
	mv := jobj(item.get("mv"))
	song.Extra.o.set("songmid", jstr(item.get("mid")))
	song.Extra.o.set("song_id", jstr(item.get("id")))
	// file.media_mid 是 legacy vkey filename 的正确输入，歌曲 mid 与它经常不相等。
	song.Extra.o.set("media_mid", jstr(jobj(item.get("file")).get("media_mid")))
	song.Extra.o.set("mv_vid", jstr(mv.get("vid")))
	song.Extra.o.set("mv_id", jint(mv.get("id")))
	return song
}

// qualityPrefixesFor resolves the download prefix chain for a requested tier.
// It always returns the full chain: QQ enforces membership at vkey time, and
// pre-filtering by a probe would hide lossless/320 whenever that probe is
// unavailable for the account.
func qualityPrefixesFor(quality string) []string {
	var requested []string
	if quality != "auto" {
		if _, ok := qualityLevels[quality]; ok {
			start := -1
			for i, q := range qualityOrder {
				if q == quality {
					start = i
					break
				}
			}
			for i := start; i >= 0 && i < len(qualityOrder); i++ {
				for _, p := range qualityLevels[qualityOrder[i]] {
					if !containsStr(requested, p) {
						requested = append(requested, p)
					}
				}
			}
		}
	}
	if len(requested) == 0 {
		return qualityMapKeys
	}
	full := make([]string, 0, len(requested)+len(qualityMapKeys))
	full = append(full, requested...)
	full = append(full, qualityMapKeys...)
	prefixes := make([]string, 0, len(full))
	for _, p := range full {
		if !containsStr(prefixes, p) {
			prefixes = append(prefixes, p)
		}
	}
	return prefixes
}

func (s *server) vkeyInfo(ctx context.Context, cookieStr string, mid string, prefixes []string) ([]string, []string, []int) {
	filenames := make([]string, 0, len(prefixes))
	songmids := make([]string, 0, len(prefixes))
	songtypes := make([]int, 0, len(prefixes))
	for _, prefix := range prefixes {
		ext := qualityExt[prefix]
		filenames = append(filenames, prefix+mid+mid+"."+ext)
		songmids = append(songmids, mid)
		songtypes = append(songtypes, 0)
	}
	return filenames, songmids, songtypes
}

func (s *server) getDownloadURL(ctx context.Context, cookieStr string, song Song, quality string) (string, error) {
	if song.Source != "qq" {
		return "", errParse("source mismatch")
	}
	songMID := song.ID
	if v := song.extraStr("songmid"); v != "" {
		songMID = v
	}
	guid := randomDigits()
	// legacy 通道（vkey.GetVkeyServer / CgiGetVkey + media_mid filename）能拿到
	// web 通道拿不到的真实地址：非无损请求优先走它，免费歌 128k/AAC 一次就成；
	// 无损请求仍先走原来的通道（绿钻票据可能在那边拿到 flac），失败再回退。
	q := strings.ToLower(strings.TrimSpace(quality))
	mediaMid := s.mediaMidFor(ctx, cookieStr, song, songMID)
	if q != "flac" && q != "lossless" && q != "sq" {
		if u := s.legacyDownloadURL(ctx, cookieStr, songMID, mediaMid, quality); u != "" {
			return u, nil
		}
	}
	// 不再按会员探测结果裁剪候选档位：QQ 只在取地址阶段拒绝无权限的档位，
	// 提前裁剪会因为探针歌曲误判而永远拿不到无损/320。
	prefixes := qualityPrefixesFor(quality)
	filenames, songmids, songtypes := s.vkeyInfo(ctx, cookieStr, songMID, prefixes)

	payload := jsonBody(vkeyBody{
		Comm: defaultVkeyComm(),
		Req1: vkeyReq{
			Module: "music.vkey.GetVkey",
			Method: "UrlGetVkey",
			Param: vkeyParam{
				Guid:      guid,
				Songmid:   songmids,
				Songtype:  songtypes,
				Uin:       "0",
				Loginflag: 1,
				Platform:  "20",
				Filename:  filenames,
			},
		},
	})
	headers := map[string]string{
		"User-Agent":   uaIPhone,
		"Referer":      "http://y.qq.com",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return "", err
	}

	result, ok := decodeObj(body)
	if !ok {
		return "", errParse("qq geturl json parse error")
	}

	infos := jarr(jobj(jobj(result.get("req_1")).get("data")).get("midurlinfo"))
	if u := s.pickPlayableURL(ctx, jobj(jobj(result.get("req_1")).get("data")), infos, prefixes); u != "" {
		return u, nil
	}
	if u := s.legacyDownloadURL(ctx, cookieStr, songMID, mediaMid, quality); u != "" {
		return u, nil
	}
	return "", errParse("no playable url for this account (vip or region restricted)")
}

// mediaMidFor 取歌曲的 file.media_mid：详情响应已带的直接用，没有则回查单曲接口并缓存。
func (s *server) mediaMidFor(ctx context.Context, cookieStr string, song Song, songMID string) string {
	if v := strings.TrimSpace(song.extraStr("media_mid")); v != "" {
		s.rememberMediaMid(songMID, v)
		return v
	}
	return s.resolveMediaMid(ctx, cookieStr, songMID)
}

// pickPlayableURL walks the quality chain and returns the first link that really
// answers a range probe: QQ hands out purl values that point at files which no
// longer exist (the "RS02…ogg" placeholder), so a strung prefix is not enough.
func (s *server) pickPlayableURL(ctx context.Context, data *OObj, infos []any, prefixes []string) string {
	host := cdnHost(data)
	tried := 0
	seen := map[string]bool{}
	for _, prefix := range prefixes {
		for _, iv := range infos {
			info := jobj(iv)
			if info == nil {
				continue
			}
			purl := jstr(info.get("purl"))
			if purl == "" || seen[purl] {
				continue
			}
			if !strings.HasPrefix(jstr(info.get("filename")), prefix) {
				continue
			}
			seen[purl] = true
			tried++
			u := host + purl
			if s.probeAudioURLWithin(ctx, u, 4*time.Second) {
				return u
			}
			if tried >= 3 {
				return ""
			}
		}
	}
	return ""
}

// cdnHost picks the streaming host advertised by QQ (sip), falling back to the
// classic one when the gateway omits the list.
func cdnHost(data *OObj) string {
	for _, iv := range jarr(data.get("sip")) {
		s := jstr(iv)
		if s == "" {
			continue
		}
		if !strings.HasSuffix(s, "/") {
			s += "/"
		}
		return s
	}
	return "https://ws.stream.qqmusic.qq.com/"
}

// pickPurlURL matches vkey results by quality prefix, not by exact filename:
// QQ now answers with a shortened name ("M500<mid>.mp3") while the request used
// "<prefix><mid><mid>.<ext>", so equality checks silently dropped every valid
// link and fell through to the dead "RS02" placeholder.
func pickPurlURL(data *OObj, infos []any, prefixes []string) string {
	host := cdnHost(data)
	for _, prefix := range prefixes {
		for _, iv := range infos {
			info := jobj(iv)
			if info == nil {
				continue
			}
			purl := jstr(info.get("purl"))
			if purl == "" {
				continue
			}
			if strings.HasPrefix(jstr(info.get("filename")), prefix) {
				return host + purl
			}
		}
	}
	return ""
}

func (s *server) getAllQualityURLs(ctx context.Context, cookieStr string, song Song) (map[string]string, error) {
	if song.Source != "qq" {
		return nil, errParse("source mismatch")
	}
	songMID := song.ID
	if v := song.extraStr("songmid"); v != "" {
		songMID = v
	}
	guid := randomDigits()
	// 全档位一次请求，由上游按账号权限返回 purl；无权限的档位自然为空。
	prefixes := qualityMapKeys
	filenames, songmids, songtypes := s.vkeyInfo(ctx, cookieStr, songMID, prefixes)
	payload := jsonBody(vkeyBody{
		Comm: defaultVkeyComm(),
		Req1: vkeyReq{
			Module: "music.vkey.GetVkey",
			Method: "UrlGetVkey",
			Param: vkeyParam{
				Guid:      guid,
				Songmid:   songmids,
				Songtype:  songtypes,
				Uin:       "0",
				Loginflag: 1,
				Platform:  "20",
				Filename:  filenames,
			},
		},
	})
	headers := map[string]string{
		"User-Agent":   uaIPhone,
		"Referer":      "http://y.qq.com",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return nil, err
	}
	result, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq geturl json parse error")
	}
	infos := jarr(jobj(jobj(result.get("req_1")).get("data")).get("midurlinfo"))
	data := jobj(jobj(result.get("req_1")).get("data"))
	urlMap := map[string]string{}
	for _, prefix := range prefixes {
		if u := pickPurlURL(data, infos, []string{prefix}); u != "" {
			urlMap[prefix] = u
		}
	}
	return urlMap, nil
}

// probeAudioURL mirrors QQMusic::probeAudioURL (range probe, 8s timeout).
func (s *server) probeAudioURL(ctx context.Context, url string) bool {
	return s.probeAudioURLWithin(ctx, url, 8*time.Second)
}

func (s *server) probeAudioURLWithin(ctx context.Context, url string, timeout time.Duration) bool {
	if url == "" {
		return false
	}
	resp, err := s.do(ctx, "GET", url, nil, map[string]string{
		"Range":      "bytes=0-1024",
		"Referer":    "https://y.qq.com/",
		"User-Agent": "Mozilla/5.0 (Linux; Android 15) Chrome/119 Mobile",
		// CDN 对伪造的 X-Forwarded-For / X-Real-IP 会返回非 200（表现为「全部音质不可用」），
		// 与 PHP probeAudioURL（裸 curl，不带假 IP 头）保持一致：探测走真实来源 IP。
	}, true, timeout, false)
	if err != nil {
		return false
	}
	// CDN 只认标准 Range 语法（bytes=0-1024）；缺 bytes= 前缀会回 416，看起来像「全部音质不可用」。
	return (resp.Status == 200 || resp.Status == 206) && len(resp.Body) > 0
}

type lyricComm struct {
	Ct          int    `json:"ct"`
	Cv          string `json:"cv"`
	V           string `json:"v"`
	OsVer       string `json:"os_ver"`
	Phonetype   string `json:"phonetype"`
	Rom         string `json:"rom"`
	TmeAppID    string `json:"tmeAppID"`
	Nettype     string `json:"nettype"`
	Udid        string `json:"udid"`
	Uid         string `json:"uid"`
	Sid         string `json:"sid"`
	LoginUin    string `json:"loginUin"`
	Platform    string `json:"platform"`
	NeedNewCode int    `json:"needNewCode"`
}

type lyricParam struct {
	AlbumName  string `json:"albumName"`
	Crypt      int    `json:"crypt"`
	Ct         int    `json:"ct"`
	Cv         int    `json:"cv"`
	Interval   int    `json:"interval"`
	LrcT       int    `json:"lrc_t"`
	Qrc        int    `json:"qrc"`
	QrcT       int    `json:"qrc_t"`
	Roma       int    `json:"roma"`
	RomaT      int    `json:"roma_t"`
	SingerName string `json:"singerName"`
	SongID     int64  `json:"songID"`
	SongName   string `json:"songName"`
	Trans      int    `json:"trans"`
	TransT     int    `json:"trans_t"`
	Type       int    `json:"type"`
}

type lyricReq struct {
	Method string     `json:"method"`
	Module string     `json:"module"`
	Param  lyricParam `json:"param"`
}

type lyricBody struct {
	Comm    lyricComm `json:"comm"`
	Request lyricReq  `json:"request"`
}

type qqLyricBundle struct {
	Original    string
	Translation string
	Roman       string
}

func (s *server) getLyrics(ctx context.Context, cookieStr string, song Song) (qqLyricBundle, error) {
	if song.Source != "qq" {
		return qqLyricBundle{}, errParse("source mismatch")
	}
	songMID := song.ID
	if v := song.extraStr("songmid"); v != "" {
		songMID = v
	}
	songID := jint(song.ID)
	if v := song.extraVal("song_id"); jstr(v) != "" {
		songID = jint(v)
	}
	if songID == 0 {
		if parsed, err := s.fetchSongDetail(ctx, cookieStr, songMID); err == nil {
			if v := parsed.extraVal("song_id"); jstr(v) != "" {
				songID = jint(v)
			}
			if song.Name == "" {
				song.Name = parsed.Name
			}
			if song.Artist == "" {
				song.Artist = parsed.Artist
			}
			if song.Album == "" {
				song.Album = parsed.Album
			}
			if song.Duration == 0 {
				song.Duration = parsed.Duration
			}
		}
	}
	if songID == 0 {
		return qqLyricBundle{}, errParse("qq song id not found")
	}

	payload := jsonBody(lyricBody{
		Comm: lyricComm{
			Ct: 11, Cv: "1003006", V: "1003006",
			OsVer: "15", Phonetype: "24122RKC7C",
			Rom:      "Redmi/miro/miro:15/AE3A.240806.005/OS2.0.105.0.VOMCNXM:user/release-keys",
			TmeAppID: "qqmusiclight", Nettype: "NETWORK_WIFI",
			Udid: "0", Uid: "0", Sid: "", LoginUin: "0",
			Platform: "yqq.json", NeedNewCode: 0,
		},
		Request: lyricReq{
			Method: "GetPlayLyricInfo",
			Module: "music.musichallSong.PlayLyricInfo",
			Param: lyricParam{
				AlbumName:  base64.StdEncoding.EncodeToString([]byte(song.Album)),
				Crypt:      1,
				Ct:         19,
				Cv:         2111,
				Interval:   song.Duration,
				LrcT:       0,
				Qrc:        1,
				QrcT:       0,
				Roma:       1,
				RomaT:      0,
				SingerName: base64.StdEncoding.EncodeToString([]byte(song.Artist)),
				SongID:     songID,
				SongName:   base64.StdEncoding.EncodeToString([]byte(song.Name)),
				Trans:      1,
				TransT:     0,
				Type:       0,
			},
		},
	})
	headers := map[string]string{
		"Referer":      "https://y.qq.com/portal/player.html",
		"User-Agent":   uaIPhone,
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return qqLyricBundle{}, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return qqLyricBundle{}, errParse("qq lyric json parse error")
	}
	reqNode := jobj(resp.get("request"))
	if jint(jissetDefault(resp.get("code"), -1)) != 0 || jint(jissetDefault(reqNode.get("code"), -1)) != 0 {
		return qqLyricBundle{}, errParse("qq lyric api error code: " + phpStrDefault(resp.get("code"), "?") + "/" + phpStrDefault(reqNode.get("code"), "?"))
	}
	dataNode := jobj(reqNode.get("data"))
	if jempty(dataNode.get("lyric")) {
		return qqLyricBundle{}, errParse("lyric is empty or not found")
	}

	tags := map[string]string{
		"ti": song.Name,
		"ar": song.Artist,
		"al": song.Album,
	}
	data := map[string][]lyricLine{}
	plainTranslation := ""
	items := []struct {
		key string
		raw any
	}{
		{"orig", dataNode.get("lyric")},
		{"ts", dataNode.get("trans")},
		{"roma", dataNode.get("roma")},
	}
	for _, item := range items {
		raw := jstr(item.raw)
		if strings.TrimSpace(raw) == "" {
			continue
		}
		decrypted, err := decryptQRC(raw)
		if err != nil {
			continue
		}
		qrcTags, qrcData := parseQRC(decrypted)
		if item.key == "orig" {
			for k, v := range qrcTags {
				if strings.TrimSpace(tags[k]) == "" {
					tags[k] = v
				}
			}
			data["orig"] = qrcData
			continue
		}
		// QQ 的翻译/罗马音字段存在两种形态：QRC（带逐字时间）和普通整句 LRC。
		// 翻译为普通 LRC 时 parseQRC 解析不出任何行，改走普通 LRC 解析；
		// 纯时间标记、没有文字的罗马音前奏行直接跳过。
		if item.key == "ts" && !linesHaveText(qrcData) {
			plainTranslation = parsePlainLrcTranslation(decrypted)
			continue
		}
		if linesHaveText(qrcData) {
			data[item.key] = qrcData
		}
	}
	if len(data["orig"]) == 0 {
		return qqLyricBundle{}, errParse("lyric is empty or qrc decrypt failed")
	}
	// 原词、翻译、罗马音分字段返回：旧客户端继续读 data 里的原词，
	// 新客户端按开关把翻译作为副行显示，不再把三种语言混成一份 LRC。
	bundle := qqLyricBundle{
		Original: convertVerbatimLRC(tags, data, []string{"orig"}),
	}
	if len(data["ts"]) > 0 {
		bundle.Translation = convertVerbatimLRC(tags, data, []string{"ts"})
	}
	if bundle.Translation == "" {
		bundle.Translation = plainTranslation
	}
	if len(data["roma"]) > 0 {
		bundle.Roman = convertVerbatimLRC(tags, data, []string{"roma"})
	}
	return bundle, nil
}

func (s *server) isVipAccount(ctx context.Context, cookieStr string) (bool, error) {
	if cookieStr == "" {
		return false, nil
	}
	// 会员状态变一次是分钟级的事，缓存 10 分钟，省掉每次搜索/取链接都打一次网关。
	cacheKey := "qq:vip2:" + shortHash(cookieStr)
	if s.d.KV != nil {
		if v, err := s.d.KV.Get(ctx, cacheKey); err == nil && v != "" {
			return v == "1", nil
		}
	}
	vip := s.detectVip(ctx, cookieStr)
	if s.d.KV != nil {
		_ = s.d.KV.Set(ctx, cacheKey, map[bool]string{true: "1", false: "0"}[vip], 10*time.Minute)
	}
	return vip, nil
}

func (s *server) detectVip(ctx context.Context, cookieStr string) bool {
	guid := randomDigits()
	// 用多首「确实有无损」的曲目做探针：单首探针一旦版权下架/无 FLAC，
	// 会员会被误判成非会员，搜索结果和高音质档位都会被一起裁掉。
	// 三首任意一首返回 purl 即视为会员；全部为空才判非会员。
	mids := []string{
		"0039MnYb0qxYhV", // 晴天
		"004Fs2FP1EvZYc", // 晴天（另一版本）
		"003aAYrm3GE0Ac", // 稻香
	}
	filenames := make([]string, 0, len(mids))
	for _, mid := range mids {
		filenames = append(filenames, "F000"+mid+mid+".flac")
	}
	payload := jsonBody(vkeyBody{
		Comm: defaultVkeyComm(),
		Req1: vkeyReq{
			Module: "music.vkey.GetVkey",
			Method: "UrlGetVkey",
			Param: vkeyParam{
				Guid:      guid,
				Songmid:   mids,
				Songtype:  make([]int, len(mids)),
				Uin:       "0",
				Loginflag: 1,
				Platform:  "20",
				Filename:  filenames,
			},
		},
	})
	headers := map[string]string{
		"User-Agent":   uaIPhone,
		"Referer":      "http://y.qq.com",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return false
	}
	result, ok := decodeObj(body)
	if !ok {
		return false
	}
	infos := jarr(jobj(jobj(result.get("req_1")).get("data")).get("midurlinfo"))
	for _, iv := range infos {
		if !jempty(jobj(iv).get("purl")) {
			return true
		}
	}
	return false
}

// shortHash gives a stable short key for cache namespacing.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
