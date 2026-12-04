package qq

import (
	"context"
	"math/rand"
	"net/http"
	"strings"

	"ammusic/internal/httpx"
)

const profileUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36"

/* ---------- profile entity shapes (field order = PHP array order) ---------- */

type createdPlaylistItem struct {
	Source     string `json:"source"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Cover      string `json:"cover"`
	TrackCount int    `json:"track_count"`
	PlayCount  int64  `json:"play_count"`
	Link       string `json:"link"`
	Extra      *OObj  `json:"extra"`
}

type profileInfo struct {
	Source               string                `json:"source"`
	Uin                  string                `json:"uin"`
	EncryptUin           string                `json:"encrypt_uin"`
	Nick                 string                `json:"nick"`
	Avatar               string                `json:"avatar"`
	Fans                 int64                 `json:"fans"`
	Follows              int64                 `json:"follows"`
	IsHost               int64                 `json:"is_host"`
	CreatedPlaylistCount int64                 `json:"created_playlist_count"`
	LikePlaylistTid      string                `json:"like_playlist_tid"`
	FavSongCount         int64                 `json:"fav_song_count"`
	FavAlbumCount        int64                 `json:"fav_album_count"`
	FavPlaylistCount     int64                 `json:"fav_playlist_count"`
	CreatedPlaylists     []createdPlaylistItem `json:"created_playlists"`
}

type userPlaylistItem struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	TrackCount  int64  `json:"track_count"`
	PlayCount   int64  `json:"play_count"`
	Creator     string `json:"creator"`
	Description string `json:"description"`
	Link        string `json:"link"`
	IsLike      bool   `json:"is_like"`
	Extra       *OObj  `json:"extra"`
}

type favPlaylistItem struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	TrackCount  int64  `json:"track_count"`
	PlayCount   int64  `json:"play_count"`
	Creator     string `json:"creator"`
	Description string `json:"description"`
	Link        string `json:"link"`
	Extra       *OObj  `json:"extra"`
}

type favAlbumItem struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	TrackCount  int64  `json:"track_count"`
	PlayCount   int64  `json:"play_count"`
	Artist      string `json:"artist"`
	Creator     string `json:"creator"`
	Description string `json:"description"`
	Link        string `json:"link"`
	Extra       *OObj  `json:"extra"`
}

type favMvItem struct {
	Source    string `json:"source"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Cover     string `json:"cover"`
	Duration  int64  `json:"duration"`
	PlayCount int64  `json:"play_count"`
	Singer    string `json:"singer"`
	Link      string `json:"link"`
	Extra     *OObj  `json:"extra"`
}

/* ---------- uin helpers ---------- */

// cookieValue mirrors QQProfilePlaylist::cookieValue.
func cookieValue(cookieStr, key string) string {
	for _, part := range strings.Split(cookieStr, ";") {
		part = strings.TrimSpace(part)
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == key {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// normalizeQQUIN mirrors QQProfilePlaylist::normalizeQQUIN.
func normalizeQQUIN(cookieStr string) string {
	var uin string
	for _, key := range []string{
		"wxuin", "uin", "ptui_loginuin", "luin", "pt2gguin",
		"superuin", "p_uin", "musicid", "userid",
	} {
		if v := cookieValue(cookieStr, key); strings.TrimSpace(v) != "" {
			uin = v
			break
		}
	}
	uin = strings.ReplaceAll(uin, "o", "")
	return strings.TrimLeft(strings.TrimSpace(uin), "0")
}

func (s *server) requireUin(cookieStr string) (string, error) {
	uin := normalizeQQUIN(cookieStr)
	if uin == "" || uin == "0" {
		return "", errParse("qq profile require uin cookie (uin=o1958832195)")
	}
	return uin, nil
}

// musicu mirrors QQProfilePlaylist::musicu (POST JSON gateway with req_1).
func (s *server) musicu(ctx context.Context, cookieStr, loginUin, method, module string, param *OObj) (*OObj, error) {
	payload := jsonBody(objOf(
		"comm", objOf(
			"ct", 24, "cv", 0, "uin", int(phpLeadingInt(loginUin)),
			"format", "json", "inCharset", "utf-8", "outCharset", "utf-8",
		),
		"req_1", objOf("module", module, "method", method, "param", param),
	))
	headers := map[string]string{
		"User-Agent":   profileUA,
		"Referer":      "https://y.qq.com/n/ryqq_v2/profile",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq profile gateway parse error")
	}
	sub := jobj(resp.get("req_1"))
	if sub == nil {
		return nil, errParse("qq profile " + method + " error: code=missing")
	}
	if rawCode := sub.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
		return nil, errParse("qq profile " + method + " error: code=" + phpStrDefault(rawCode, "-1"))
	}
	return jobj(sub.get("data")), nil
}

func (s *server) getUserInfo(ctx context.Context, cookieStr, uin string) (profileInfo, error) {
	params := urlEnc(
		"cid", "205360838", "ct", "24", "userid", uin,
		"reqfrom", "1", "reqtype", "0", "hostUin", "0",
		"loginUin", uin, "needNewCode", "0",
	)
	headers := map[string]string{
		"User-Agent": profileUA,
		"Referer":    "https://y.qq.com/n/ryqq_v2/profile",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, "https://c.y.qq.com/rsc/fcgi-bin/fcg_get_profile_homepage.fcg?"+params, headers)
	if err != nil {
		return profileInfo{}, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return profileInfo{}, errParse("qq profile homepage error: code=parse")
	}
	if rawCode := resp.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
		return profileInfo{}, errParse("qq profile homepage error: code=" + phpStrDefault(rawCode, "-1"))
	}
	data := jobj(resp.get("data"))
	creator := jobj(data.get("creator"))
	nums := jobj(creator.get("nums"))
	var like *OObj
	for _, iv := range jarr(data.get("mymusic")) {
		item := jobj(iv)
		if jint(item.get("type")) == 1 {
			like = item
			break
		}
	}
	mydiss := jobj(data.get("mydiss"))
	creatorUin := jstr(creator.get("uin"))
	outUin := uin
	if creatorUin != "" && creatorUin != "0" {
		outUin = creatorUin
	}
	info := profileInfo{
		Source:               "qq",
		Uin:                  outUin,
		EncryptUin:           jstr(creator.get("encrypt_uin")),
		Nick:                 strings.TrimSpace(jstr(creator.get("nick"))),
		Avatar:               jstr(creator.get("headpic")),
		Fans:                 jint(nums.get("fansnum")),
		Follows:              jint(nums.get("follownum")),
		IsHost:               jint(creator.get("ishost")),
		CreatedPlaylistCount: jint(mydiss.get("num")),
		LikePlaylistTid:      jstr(like.get("id")),
		FavSongCount:         jint(like.get("num0")),
		FavAlbumCount:        jint(like.get("num1")),
		FavPlaylistCount:     jint(like.get("num2")),
		CreatedPlaylists:     make([]createdPlaylistItem, 0, 8),
	}
	for _, iv := range jarr(mydiss.get("list")) {
		item := jobj(iv)
		info.CreatedPlaylists = append(info.CreatedPlaylists, createdPlaylistItem{
			Source:     "qq",
			ID:         jstr(item.get("dissid")),
			Name:       jstr(item.get("title")),
			Cover:      normalizeCover(jstr(item.get("picurl"))),
			TrackCount: extractTrackCount(jstr(item.get("subtitle"))),
			PlayCount:  jint(item.get("listennum")),
			Link:       "https://y.qq.com/n/ryqq/playlist/" + jstr(item.get("dissid")),
			Extra:      objOf("uin", uin, "dirid", jstr(item.get("dirid"))),
		})
	}
	return info, nil
}

func (s *server) getUserPlaylists(ctx context.Context, cookieStr string, page, limit int) ([]userPlaylistItem, error) {
	uin, err := s.requireUin(cookieStr)
	if err != nil {
		return nil, err
	}
	if page < 1 {
		page = 1
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	data, err := s.musicu(ctx, cookieStr, uin, "GetPlaylistByUin",
		"music.musicasset.PlaylistBaseRead",
		objOf("uin", uin, "bWithoutStatus", false))
	if err != nil {
		return nil, err
	}
	out := make([]userPlaylistItem, 0, 16)
	for _, iv := range jarr(data.get("v_playlist")) {
		item := jobj(iv)
		tid := jstr(item.get("tid"))
		dirID := jstr(item.get("dirId"))
		name := strings.TrimSpace(jstr(item.get("dirName")))
		if tid == "" && dirID == "" {
			continue
		}
		creator := uin
		if v := item.get("uin"); jisset(v) {
			creator = jstr(v)
		}
		id := tid
		link := ""
		if tid != "" {
			link = "https://y.qq.com/n/ryqq/playlist/" + tid
		} else {
			id = "profile:dir:" + dirID
		}
		out = append(out, userPlaylistItem{
			Source:      "qq",
			ID:          id,
			Name:        name,
			Cover:       normalizeCover(jstr(item.get("picUrl"))),
			TrackCount:  jint(item.get("songNum")),
			PlayCount:   jint(item.get("play_cnt")),
			Creator:     creator,
			Description: jstr(item.get("desc")),
			Link:        link,
			IsLike:      name == "我喜欢",
			Extra:       objOf("uin", uin, "dirid", dirID, "tid", tid),
		})
	}
	return out, nil
}

func (s *server) findLikeTid(ctx context.Context, cookieStr, uin string) string {
	if data, err := s.musicu(ctx, cookieStr, uin, "GetPlaylistByUin",
		"music.musicasset.PlaylistBaseRead",
		objOf("uin", uin, "bWithoutStatus", false)); err == nil {
		for _, iv := range jarr(data.get("v_playlist")) {
			item := jobj(iv)
			if strings.TrimSpace(jstr(item.get("dirName"))) == "我喜欢" {
				if tid := jstr(item.get("tid")); tid != "" {
					return tid
				}
			}
		}
	}
	if loginUin, err := s.requireUin(cookieStr); err == nil {
		if info, err := s.getUserInfo(ctx, cookieStr, loginUin); err == nil {
			tid := info.LikePlaylistTid
			if tid != "" && tid != "0" {
				return tid
			}
		}
	}
	return ""
}

func (s *server) getFavoriteSongs(ctx context.Context, cookieStr string, page, limit int, uin string) ([]Song, error) {
	if uin == "" {
		resolved, err := s.requireUin(cookieStr)
		if err != nil {
			return nil, err
		}
		uin = resolved
	} else {
		uin = strings.TrimSpace(uin)
		if uin == "" || uin == "0" {
			return nil, errParse("qq favorite songs require uin")
		}
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	tid := s.findLikeTid(ctx, cookieStr, uin)
	if tid == "" {
		return []Song{}, nil
	}
	songBegin := (page - 1) * limit
	data, err := s.musicu(ctx, cookieStr, uin, "uniform_get_Dissinfo",
		"music.srfDissInfo.aiDissInfo",
		objOf(
			"song_begin", songBegin,
			"song_num", limit,
			"disstid", int(phpLeadingInt(tid)),
			"ctx", 1,
		))
	if err != nil {
		return nil, err
	}
	songs := make([]Song, 0, limit)
	for _, iv := range jarr(data.get("songlist")) {
		songs = append(songs, profileToSong(jobj(iv)))
	}
	return songs, nil
}

// profileToSong mirrors QQProfilePlaylist::toSong.
func profileToSong(songInfo *OObj) Song {
	artists := make([]string, 0, 4)
	for _, sv := range jarr(songInfo.get("singer")) {
		if name := strings.TrimSpace(jstr(jobj(sv).get("name"))); name != "" {
			artists = append(artists, name)
		}
	}
	album := jobj(songInfo.get("album"))
	albumMid := jstr(album.get("mid"))
	file := jobj(songInfo.get("file"))
	sizeFlac := jint(file.get("size_flac"))
	size320 := jint(file.get("size_320mp3"))
	size128 := jint(file.get("size_128mp3"))
	sizeAac := jint(file.get("size_96aac"))
	var size int64
	var bitrate int
	switch {
	case sizeFlac > 0:
		size, bitrate = sizeFlac, 1411
	case size320 > 0:
		size, bitrate = size320, 320
	case size128 > 0:
		size, bitrate = size128, 128
	default:
		size, bitrate = sizeAac, 96
	}

	songMid := jstr(songInfo.get("mid"))
	song := newSong()
	song.ID = songMid
	song.Name = jstr(songInfo.get("name"))
	song.Artist = strings.Join(artists, "、")
	song.Album = jstr(album.get("name"))
	song.AlbumID = jstr(album.get("id"))
	song.Duration = int(jint(songInfo.get("interval")))
	song.Size = size
	song.Bitrate = bitrate
	if albumMid != "" {
		song.Cover = sizedCover(albumMid, 1500)
		song.CoverSmall = sizedCover(albumMid, 300)
	}
	if songMid != "" {
		song.Link = "https://y.qq.com/n/ryqq/songDetail/" + songMid
	}
	song.Extra.o.set("songmid", songMid)
	song.Extra.o.set("song_id", jstr(songInfo.get("id")))
	song.Extra.o.set("media_mid", jstr(file.get("media_mid")))
	if mv := jobj(songInfo.get("mv")); !jempty(mv.get("vid")) {
		song.Extra.o.set("mv_vid", jstr(mv.get("vid")))
	}
	song.IsVIP = jloose1(jobj(songInfo.get("pay")).get("pay_play"))
	return song
}

func (s *server) orderAsset(ctx context.Context, cookieStr, uin, reqtype string, page, limit int) (*OObj, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	offset := (page - 1) * limit
	params := urlEnc(
		"ct", "20", "cid", "205360956", "userid", uin, "reqtype", reqtype,
		"sin", itoa(offset), "ein", itoa(offset+limit-1),
		"format", "json", "inCharset", "utf8", "outCharset", "utf-8",
		"platform", "yqq.json", "needNewCode", "0", "loginUin", uin,
		"hostUin", "0", "notice", "0", "g_tk", "5381",
	)
	headers := map[string]string{
		"User-Agent": profileUA,
		"Referer":    "https://y.qq.com/n/ryqq_v2/profile",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, "https://c.y.qq.com/fav/fcgi-bin/fcg_get_profile_order_asset.fcg?"+params, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq profile order asset error: code=parse")
	}
	if rawCode := resp.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
		return nil, errParse("qq profile order asset error: code=" + phpStrDefault(rawCode, "-1"))
	}
	return jobj(resp.get("data")), nil
}

func (s *server) getFavoritePlaylists(ctx context.Context, cookieStr string, page, limit int) ([]favPlaylistItem, error) {
	uin, err := s.requireUin(cookieStr)
	if err != nil {
		return nil, err
	}
	data, err := s.orderAsset(ctx, cookieStr, uin, "3", page, limit)
	if err != nil {
		return nil, err
	}
	out := make([]favPlaylistItem, 0, 16)
	for _, iv := range jarr(data.get("cdlist")) {
		item := jobj(iv)
		dissID := jstr(item.get("dissid"))
		name := strings.TrimSpace(jstr(item.get("dissname")))
		if dissID == "" || name == "" {
			continue
		}
		creator := uin
		if v := item.get("nickname"); jisset(v) {
			creator = jstr(v)
		}
		out = append(out, favPlaylistItem{
			Source:      "qq",
			ID:          dissID,
			Name:        name,
			Cover:       normalizeCover(jstr(item.get("logo"))),
			TrackCount:  jint(item.get("songnum")),
			PlayCount:   jint(item.get("listennum")),
			Creator:     creator,
			Description: jstr(item.get("desc")),
			Link:        "https://y.qq.com/n/ryqq/playlist/" + dissID,
			Extra:       objOf("uin", uin, "collected", "true"),
		})
	}
	return out, nil
}

func (s *server) getFavoriteAlbums(ctx context.Context, cookieStr string, page, limit int) ([]favAlbumItem, error) {
	uin, err := s.requireUin(cookieStr)
	if err != nil {
		return nil, err
	}
	data, err := s.orderAsset(ctx, cookieStr, uin, "2", page, limit)
	if err != nil {
		return nil, err
	}
	out := make([]favAlbumItem, 0, 16)
	for _, iv := range jarr(data.get("albumlist")) {
		item := jobj(iv)
		albumMid := jstr(item.get("albummid"))
		name := strings.TrimSpace(jstr(item.get("albumname")))
		if albumMid == "" || name == "" {
			continue
		}
		link := ""
		if albumMid != "" {
			link = "https://y.qq.com/n/ryqq/albumDetail/" + albumMid
		}
		out = append(out, favAlbumItem{
			Source:      "qq",
			ID:          albumMid,
			Name:        name,
			Cover:       normalizeCover(jstr(item.get("album_pic"))),
			TrackCount:  jint(item.get("songnum")),
			PlayCount:   jint(item.get("listennum")),
			Artist:      jstr(item.get("singer_name")),
			Creator:     jstr(item.get("nickname")),
			Description: jstr(item.get("desc")),
			Link:        link,
			Extra:       objOf("uin", uin, "albummid", albumMid, "collected", "true"),
		})
	}
	return out, nil
}

func (s *server) getFavoriteMvs(ctx context.Context, cookieStr string, page, limit int) ([]favMvItem, error) {
	uin, err := s.requireUin(cookieStr)
	if err != nil {
		return nil, err
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	start := (page - 1) * limit
	apiURL := "https://c.y.qq.com/mv/fcgi-bin/fcg_get_myfav_mv.fcg" +
		"?reqtype=1&support=1&cid=205361447" +
		"&qq=" + uin + "&rnd=" + itoa(100000+rand.Intn(900000)) +
		"&num=" + itoa(start) + "&pagesize=" + itoa(limit)
	headers := map[string]string{
		"User-Agent": profileUA,
		"Referer":    "https://y.qq.com/n/ryqq_v2/profile/like/mv",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq profile mv error: code=parse")
	}
	if rawCode := resp.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
		return nil, errParse("qq profile mv error: code=" + phpStrDefault(rawCode, "-1"))
	}
	out := make([]favMvItem, 0, limit)
	for _, iv := range jarr(jobj(resp.get("data")).get("mvlist")) {
		item := jobj(iv)
		vid := jstr(item.get("vid"))
		if vid == "" {
			continue
		}
		out = append(out, favMvItem{
			Source:    "qq",
			ID:        vid,
			Name:      jstr(item.get("name")),
			Cover:     normalizeCover(jstr(item.get("pic"))),
			Duration:  jint(item.get("duration")),
			PlayCount: jint(item.get("playcnt")),
			Singer:    jstr(item.get("singername")),
			Link:      "https://y.qq.com/n/ryqq/mv/" + vid,
			Extra:     objOf("vid", vid),
		})
	}
	return out, nil
}

/* ---------- handlers ---------- */

func (s *server) handleProfileInfo(w http.ResponseWriter, r *http.Request) {
	cookieStr := s.cookieText(r.Context())
	uin, err := s.requireUin(cookieStr)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	info, err := s.getUserInfo(r.Context(), cookieStr, uin)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, info)
}

func (s *server) handleProfilePlaylists(w http.ResponseWriter, r *http.Request) {
	items, err := s.getUserPlaylists(r.Context(), s.cookieText(r.Context()),
		queryIntDefault(r, "page", 1), queryIntDefault(r, "limit", 30))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handleProfileFavorites(w http.ResponseWriter, r *http.Request) {
	items, err := s.getFavoriteSongs(r.Context(), s.cookieText(r.Context()),
		queryIntDefault(r, "page", 1), queryIntDefault(r, "limit", 50), httpx.Q(r, "uin"))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handleProfileFavPlaylists(w http.ResponseWriter, r *http.Request) {
	items, err := s.getFavoritePlaylists(r.Context(), s.cookieText(r.Context()),
		queryIntDefault(r, "page", 1), queryIntDefault(r, "limit", 50))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handleProfileFavAlbums(w http.ResponseWriter, r *http.Request) {
	items, err := s.getFavoriteAlbums(r.Context(), s.cookieText(r.Context()),
		queryIntDefault(r, "page", 1), queryIntDefault(r, "limit", 50))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handleProfileFavMvs(w http.ResponseWriter, r *http.Request) {
	items, err := s.getFavoriteMvs(r.Context(), s.cookieText(r.Context()),
		queryIntDefault(r, "page", 1), queryIntDefault(r, "limit", 50))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}
