package qq

import (
	"context"
	"net/http"
	"strings"

	"ammusic/internal/httpx"
)

/* ---------- playlist entity shapes (field order = PHP array order) ---------- */

type playlistItem struct {
	Source     string `json:"source"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Cover      string `json:"cover"`
	TrackCount int    `json:"track_count"`
	PlayCount  int64  `json:"play_count"`
	Creator    string `json:"creator"`
	Link       string `json:"link"`
}

type recPlaylistItem struct {
	Source     string `json:"source"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Cover      string `json:"cover"`
	PlayCount  int64  `json:"play_count"`
	TrackCount int    `json:"track_count"`
	Creator    string `json:"creator"`
	Link       string `json:"link"`
}

type categoryPlaylistItem struct {
	Source      string   `json:"source"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Cover       string   `json:"cover"`
	TrackCount  int      `json:"track_count"`
	PlayCount   int64    `json:"play_count"`
	Creator     string   `json:"creator"`
	Description string   `json:"description"`
	Link        string   `json:"link"`
	Extra       maybeArr `json:"extra"`
}

type categoryEntry struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Group  string `json:"group"`
	Extra  any    `json:"extra,omitempty"`
}

type playlistMeta struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	Creator     string `json:"creator"`
	Description string `json:"description"`
	PlayCount   int64  `json:"play_count"`
	TrackCount  int64  `json:"track_count"`
	Link        string `json:"link"`
}

func stripJSONP(body []byte, requireNonJSONStart bool) []byte {
	s := strings.TrimSpace(string(body))
	if s == "" {
		return []byte(s)
	}
	if requireNonJSONStart && (s[0] == '{' || s[0] == '[') {
		return []byte(s)
	}
	if s[0] == '{' || s[0] == '[' {
		return []byte(s)
	}
	i := strings.IndexByte(s, '(')
	j := strings.LastIndexByte(s, ')')
	if i >= 0 && j >= 0 && j > i {
		s = s[i+1 : j]
	}
	return []byte(s)
}

func (s *server) searchPlaylist(ctx context.Context, cookieStr, keyword string) ([]playlistItem, error) {
	apiURL := "http://c.y.qq.com/soso/fcgi-bin/client_music_search_songlist?" + urlEnc(
		"query", keyword, "page_no", "0", "num_per_page", "20",
		"format", "json", "remoteplace", "txt.yqq.playlist", "flag_qc", "0",
	)
	headers := map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36",
		"Referer":    "https://y.qq.com/portal/search.html",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(stripJSONP(body, false))
	if !ok {
		return nil, errParse("qq playlist json parse error")
	}
	playlists := make([]playlistItem, 0, 20)
	for _, iv := range jarr(jobj(resp.get("data")).get("list")) {
		item := jobj(iv)
		cover := jstr(item.get("imgurl"))
		if strings.HasPrefix(cover, "http://") {
			cover = "https://" + cover[7:]
		}
		cover = upgradeCover(cover)
		playlists = append(playlists, playlistItem{
			Source:     "qq",
			ID:         jstr(item.get("dissid")),
			Name:       jstr(item.get("dissname")),
			Cover:      cover,
			TrackCount: int(jint(item.get("song_count"))),
			PlayCount:  jint(item.get("listennum")),
			Creator:    jstr(jobj(item.get("creator")).get("name")),
			Link:       "https://y.qq.com/n/ryqq/playlist/" + jstr(item.get("dissid")),
		})
	}
	if len(playlists) == 0 {
		return nil, errParse("no playlists found")
	}
	return playlists, nil
}

func (s *server) recommendedPlaylists(ctx context.Context, cookieStr string) ([]recPlaylistItem, error) {
	payload := jsonBody(objOf(
		"comm", objOf("ct", 24),
		"recomPlaylist", objOf(
			"method", "get_hot_recommend",
			"module", "playlist.HotRecommendServer",
			"param", objOf("async", 1, "cmd", 2),
		),
	))
	headers := map[string]string{
		"User-Agent":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/119.0.0.0 Safari/537.36",
		"Referer":      "https://y.qq.com/",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq recommended playlist json parse error")
	}
	if code := jint(jissetDefault(resp.get("code"), -1)); code != 0 {
		return nil, errParse("qq api error code: " + phpStrDefault(resp.get("code"), "?"))
	}
	playlists := make([]recPlaylistItem, 0, 20)
	for _, iv := range jarr(jobj(jobj(resp.get("recomPlaylist")).get("data")).get("v_hot")) {
		item := jobj(iv)
		cover := jstr(item.get("cover"))
		if strings.HasPrefix(cover, "http://") {
			cover = "https://" + cover[7:]
		}
		cover = upgradeCover(cover)
		playlistID := jstr(item.get("content_id"))
		trackCount := int(jint(item.get("song_cnt")))
		if trackCount == 0 {
			trackCount = int(jint(item.get("song_count")))
		}
		playlists = append(playlists, recPlaylistItem{
			Source:     "qq",
			ID:         playlistID,
			Name:       jstr(item.get("title")),
			Cover:      cover,
			PlayCount:  jint(item.get("listen_num")),
			TrackCount: trackCount,
			Creator:    jstr(item.get("username")),
			Link:       "https://y.qq.com/n/ryqq/playlist/" + playlistID,
		})
	}
	if len(playlists) == 0 {
		return nil, errParse("no recommended playlists found")
	}
	return playlists, nil
}

func (s *server) playlistCategories(ctx context.Context, cookieStr string) ([]categoryEntry, error) {
	apiURL := "https://c.y.qq.com/splcloud/fcgi-bin/fcg_get_diss_tag_conf.fcg?" +
		urlEnc("format", "json", "inCharset", "utf8", "outCharset", "utf-8")
	headers := map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
		"Referer":    "https://y.qq.com/",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq playlist category json parse error")
	}
	if code := jint(jissetDefault(resp.get("code"), -1)); code != 0 {
		return nil, errParse("qq playlist category api error: " + phpStrDefault(resp.get("message"), "?"))
	}
	categories := []categoryEntry{{
		Source: "qq",
		ID:     "",
		Name:   "全部",
		Group:  "全部",
	}}
	for _, gv := range jarr(jobj(resp.get("data")).get("categories")) {
		group := jobj(gv)
		groupName := jtrim(group.get("categoryGroupName"))
		for _, iv := range jarr(group.get("items")) {
			item := jobj(iv)
			categoryID := jint(item.get("categoryId"))
			name := jtrim(item.get("categoryName"))
			if jint(item.get("usable")) == 0 || categoryID == 0 || categoryID == 10000000 {
				continue
			}
			if name == "" {
				continue
			}
			categories = append(categories, categoryEntry{
				Source: "qq",
				ID:     itoa64(categoryID),
				Name:   name,
				Group:  groupName,
				Extra:  maybeArr{o: objOf("category_id", itoa64(categoryID))},
			})
		}
	}
	return categories, nil
}

func (s *server) categoryPlaylists(ctx context.Context, cookieStr, categoryID string, page, limit int) ([]categoryPlaylistItem, error) {
	if categoryID == "" {
		categoryID = "10000000"
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 20
	}
	offset := (page - 1) * limit
	apiURL := "https://c.y.qq.com/splcloud/fcgi-bin/fcg_get_diss_by_tag.fcg?" + urlEnc(
		"picmid", "1", "rnd", "0.1", "g_tk", "5381", "loginUin", "0",
		"hostUin", "0", "format", "json", "inCharset", "utf8",
		"outCharset", "utf-8", "notice", "0", "platform", "yqq.json",
		"needNewCode", "0", "categoryId", categoryID, "sortId", "5",
		"sin", itoa(offset), "ein", itoa(offset+limit-1),
	)
	headers := map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
		"Referer":    "https://y.qq.com/",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq category playlist json parse error")
	}
	if code := jint(jissetDefault(resp.get("code"), -1)); code != 0 {
		return nil, errParse("qq category playlist api error: " + phpStrDefault(resp.get("message"), "?"))
	}
	playlists := make([]categoryPlaylistItem, 0, limit)
	for _, iv := range jarr(jobj(resp.get("data")).get("list")) {
		item := jobj(iv)
		playlistID := jtrim(item.get("dissid"))
		name := jtrim(item.get("dissname"))
		if playlistID == "" || name == "" {
			continue
		}
		cover := jstr(item.get("imgurl"))
		if strings.HasPrefix(cover, "http://") {
			cover = "https://" + cover[7:]
		}
		cover = upgradeCover(cover)
		trackCount := int(jint(item.get("song_count")))
		if trackCount == 0 {
			trackCount = int(jint(item.get("song_num")))
		}
		playlists = append(playlists, categoryPlaylistItem{
			Source:      "qq",
			ID:          playlistID,
			Name:        name,
			Cover:       cover,
			TrackCount:  trackCount,
			PlayCount:   jint(item.get("listennum")),
			Creator:     jstr(jobj(item.get("creator")).get("name")),
			Description: jstr(item.get("introduction")),
			Link:        "https://y.qq.com/n/ryqq/playlist/" + playlistID,
			Extra:       maybeArr{o: objOf("category_id", categoryID)},
		})
	}
	if len(playlists) == 0 {
		return nil, errParse("no category playlists found")
	}
	return playlists, nil
}

func (s *server) playlistDetail(ctx context.Context, cookieStr, id string) (playlistMeta, []Song, error) {
	params := urlEnc(
		"type", "1", "json", "1", "utf8", "1", "onlysong", "0",
		"disstid", id, "format", "json", "g_tk", "5381",
		"loginUin", "0", "hostUin", "0", "inCharset", "utf8",
		"outCharset", "utf-8", "notice", "0", "platform", "yqq",
		"needNewCode", "0",
	)
	endpoints := []string{
		"https://i.y.qq.com/qzone-music/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg",
		"http://c.y.qq.com/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg",
	}
	var resp *OObj
	var lastErr error
	for _, endpoint := range endpoints {
		body, err := s.get(ctx, endpoint+"?"+params, map[string]string{
			"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
			"Referer":    "https://y.qq.com/",
			"Cookie":     cookieStr,
		})
		if err != nil {
			lastErr = err
			continue
		}
		parsed, ok := decodeObj(stripJSONP(body, true))
		if !ok {
			lastErr = errParse("qq playlist detail json error")
			continue
		}
		resp = parsed
		if len(jarr(parsed.get("cdlist"))) > 0 && jint(jissetDefault(parsed.get("subcode"), -1)) == 0 {
			lastErr = nil
			break
		}
		lastErr = errParse("qq playlist detail api error: subcode=" + phpStrDefault(parsed.get("subcode"), "?"))
	}
	if resp == nil || len(jarr(resp.get("cdlist"))) == 0 {
		if lastErr != nil {
			return playlistMeta{}, nil, lastErr
		}
		return playlistMeta{}, nil, errParse("playlist not found (empty cdlist)")
	}

	info := jobj(jarr(resp.get("cdlist"))[0])
	meta := playlistMeta{
		Source:      "qq",
		ID:          id,
		Name:        jstr(info.get("dissname")),
		Cover:       upgradeCover(jstr(info.get("logo"))),
		Creator:     jstr(info.get("nickname")),
		Description: jstr(info.get("desc")),
		PlayCount:   jint(info.get("visitnum")),
		TrackCount:  jint(info.get("songnum")),
		Link:        "https://y.qq.com/n/ryqq/playlist/" + id,
	}
	songs := make([]Song, 0, 32)
	for _, iv := range jarr(info.get("songlist")) {
		item := jobj(iv)
		var artistNames []string
		for _, sv := range jarr(item.get("singer")) {
			artistNames = append(artistNames, jstr(jobj(sv).get("name")))
		}
		coverURL := ""
		if !jempty(item.get("albummid")) {
			coverURL = songCover(jstr(item.get("albummid")))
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
		song.Cover = coverURL
		song.CoverSmall = smallCover(coverURL)
		song.Link = "https://y.qq.com/n/ryqq/songDetail/" + jstr(item.get("songmid"))
		song.Extra.o.set("songmid", jstr(item.get("songmid")))
		songs = append(songs, song)
	}
	return meta, songs, nil
}

/* ---------- handlers ---------- */

func (s *server) handlePlaylistSearch(w http.ResponseWriter, r *http.Request) {
	kw := httpx.Q(r, "q")
	if kw == "" {
		httpx.Fail(w, 400, "缺少关键词 q")
		return
	}
	items, err := s.searchPlaylist(r.Context(), s.cookieText(r.Context()), kw)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handlePlaylistRecommend(w http.ResponseWriter, r *http.Request) {
	items, err := s.recommendedPlaylists(r.Context(), s.cookieText(r.Context()))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handlePlaylistCategories(w http.ResponseWriter, r *http.Request) {
	items, err := s.playlistCategories(r.Context(), s.cookieText(r.Context()))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handlePlaylistCategory(w http.ResponseWriter, r *http.Request) {
	items, err := s.categoryPlaylists(r.Context(), s.cookieText(r.Context()),
		httpx.Q(r, "category_id"),
		queryIntDefault(r, "page", 1),
		queryIntDefault(r, "limit", 20))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handlePlaylistDetail(w http.ResponseWriter, r *http.Request) {
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, 400, "缺少歌单 id")
		return
	}
	meta, songs, err := s.playlistDetail(r.Context(), s.cookieText(r.Context()), id)
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, objOf("meta", meta, "songs", songs))
}
