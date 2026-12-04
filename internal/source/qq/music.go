package qq

import (
	"context"
	"encoding/base64"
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
var qualityMapKeys = []string{
	"AI00", "Q001", "Q000", "F000", "A000",
	"RS03", "RS02", "RS01", "O801", "O600",
	"M800", "C600", "C400", "M500", "C320", "C200",
}

var qualityExt = map[string]string{
	"AI00": "flac", "Q001": "flac", "Q000": "flac", "F000": "flac", "A000": "flac",
	"RS03": "ogg", "RS02": "ogg", "RS01": "ogg", "O801": "ogg", "O600": "ogg",
	"M800": "mp3", "C600": "m4a", "C400": "m4a", "M500": "mp3", "C320": "m4a", "C200": "m4a",
}

var nonVipPrefixes = []string{"M800", "M500", "RS02", "RS01", "RS03"}

var qualityLevels = map[string][]string{
	"flac": {"AI00", "Q001", "Q000", "F000", "A000"},
	"320":  {"M800"},
	"128":  {"M500"},
	"aac":  {"C400", "C320", "C200"},
}

var qualityOrder = []string{"flac", "320", "128", "aac"}

func (s *server) search(ctx context.Context, cookieStr, keyword string, limit int) ([]Song, error) {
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
	song.Extra.o.set("mv_vid", jstr(mv.get("vid")))
	song.Extra.o.set("mv_id", jint(mv.get("id")))
	return song
}

// qualityPrefixesFor resolves the download prefix chain for a requested tier.
func qualityPrefixesFor(quality string, isVip bool) []string {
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
	if len(requested) > 0 {
		base := nonVipPrefixes
		if isVip {
			base = qualityMapKeys
		}
		full := make([]string, 0, len(requested)+len(base))
		full = append(full, requested...)
		full = append(full, base...)
		prefixes := make([]string, 0, len(full))
		for _, p := range full {
			if isVip || containsStr(nonVipPrefixes, p) {
				if !containsStr(prefixes, p) {
					prefixes = append(prefixes, p)
				}
			}
		}
		if len(prefixes) == 0 {
			prefixes = base
		}
		return prefixes
	}
	if isVip {
		return qualityMapKeys
	}
	out := make([]string, 0, len(nonVipPrefixes))
	for _, p := range qualityMapKeys {
		if containsStr(nonVipPrefixes, p) {
			out = append(out, p)
		}
	}
	return out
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
	isVip, err := s.isVipAccount(ctx, cookieStr)
	if err != nil {
		return "", err
	}
	prefixes := qualityPrefixesFor(quality, isVip)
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
	for _, expected := range filenames {
		for _, iv := range infos {
			info := jobj(iv)
			if info == nil {
				continue
			}
			if jstr(info.get("filename")) == expected && !jempty(info.get("purl")) {
				return "https://ws.stream.qqmusic.qq.com/" + jstr(info.get("purl")), nil
			}
		}
	}
	return "", errParse("no valid download url found or vip required")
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
	isVip, err := s.isVipAccount(ctx, cookieStr)
	if err != nil {
		return nil, err
	}
	var prefixes []string
	if isVip {
		prefixes = qualityMapKeys
	} else {
		for _, p := range qualityMapKeys {
			if containsStr(nonVipPrefixes, p) {
				prefixes = append(prefixes, p)
			}
		}
	}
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
	urlMap := map[string]string{}
	for i, prefix := range prefixes {
		for _, iv := range infos {
			info := jobj(iv)
			if info == nil {
				continue
			}
			if jstr(info.get("filename")) == filenames[i] && !jempty(info.get("purl")) {
				urlMap[prefix] = "https://ws.stream.qqmusic.qq.com/" + jstr(info.get("purl"))
				break
			}
		}
	}
	return urlMap, nil
}

// probeAudioURL mirrors QQMusic::probeAudioURL (range probe, 8s timeout).
func (s *server) probeAudioURL(ctx context.Context, url string) bool {
	if url == "" {
		return false
	}
	resp, err := s.do(ctx, "GET", url, nil, map[string]string{
		"Range":      "bytes=0-1024",
		"Referer":    "https://y.qq.com/",
		"User-Agent": "Mozilla/5.0 (Linux; Android 15) Chrome/119 Mobile",
		// CDN 对伪造的 X-Forwarded-For / X-Real-IP 会返回非 200（表现为「全部音质不可用」），
		// 与 PHP probeAudioURL（裸 curl，不带假 IP 头）保持一致：探测走真实来源 IP。
	}, true, 8*time.Second, false)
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

func (s *server) getLyrics(ctx context.Context, cookieStr string, song Song) (string, error) {
	if song.Source != "qq" {
		return "", errParse("source mismatch")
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
		return "", errParse("qq song id not found")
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
		return "", err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return "", errParse("qq lyric json parse error")
	}
	reqNode := jobj(resp.get("request"))
	if jint(jissetDefault(resp.get("code"), -1)) != 0 || jint(jissetDefault(reqNode.get("code"), -1)) != 0 {
		return "", errParse("qq lyric api error code: " + phpStrDefault(resp.get("code"), "?") + "/" + phpStrDefault(reqNode.get("code"), "?"))
	}
	dataNode := jobj(reqNode.get("data"))
	if jempty(dataNode.get("lyric")) {
		return "", errParse("lyric is empty or not found")
	}

	tags := map[string]string{
		"ti": song.Name,
		"ar": song.Artist,
		"al": song.Album,
	}
	data := map[string][]lyricLine{}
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
		}
		data[item.key] = qrcData
	}
	if len(data["orig"]) == 0 {
		return "", errParse("lyric is empty or qrc decrypt failed")
	}
	return convertVerbatimLRC(tags, data, defaultDisplayOrder()), nil
}

func (s *server) isVipAccount(ctx context.Context, cookieStr string) (bool, error) {
	if cookieStr == "" {
		return false, nil
	}
	guid := randomDigits()
	const songMID = "004YZbkL2MNHoY"
	filename := "M500" + songMID + songMID + ".mp3"
	payload := jsonBody(vkeyBody{
		Comm: defaultVkeyComm(),
		Req1: vkeyReq{
			Module: "music.vkey.GetVkey",
			Method: "UrlGetVkey",
			Param: vkeyParam{
				Guid:      guid,
				Songmid:   []string{songMID},
				Songtype:  []int{0},
				Uin:       "0",
				Loginflag: 1,
				Platform:  "20",
				Filename:  []string{filename},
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
		return false, err
	}
	result, ok := decodeObj(body)
	if !ok {
		return false, errParse("qq vip check json parse error")
	}
	req1 := jobj(result.get("req_1"))
	infos := jarr(jobj(req1.get("data")).get("midurlinfo"))
	if len(infos) > 0 {
		if !jempty(jobj(infos[0]).get("purl")) {
			return true, nil
		}
	}
	if code := jint(req1.get("code")); code != 0 {
		return false, errParse("api returned error code: " + itoa64(code))
	}
	return false, nil
}
