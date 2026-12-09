package qq

import (
	"context"
	"net/http"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

/* ---------- album entity shapes (field order = PHP array order) ---------- */

type albumItem struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	AlbumID     string `json:"album_id"`
	AlbumMid    string `json:"album_mid"`
	Creator     string `json:"creator"`
	PublishTime string `json:"publish_time"`
	Link        string `json:"link"`
}

type albumMeta struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Cover       string `json:"cover"`
	AlbumID     string `json:"album_id"`
	AlbumMid    string `json:"album_mid"`
	TrackCount  int    `json:"track_count"`
	Creator     string `json:"creator"`
	Description string `json:"description"`
	Company     string `json:"company"`
	PublishTime string `json:"publish_time"`
	Link        string `json:"link"`
}

// clampCoverSize mirrors QQAlbum::clampCoverSize: only 90/300/500/800/1500 are
// valid CDN sizes, anything else falls back to 1500.
func clampCoverSize(size int) int {
	switch size {
	case 90, 300, 500, 800, 1500:
		return size
	}
	return 1500
}

// strOrZero mirrors (string)($v ?? 0).
func strOrZero(v any) string {
	if !jisset(v) {
		return "0"
	}
	return jstr(v)
}

func (s *server) searchAlbum(ctx context.Context, cookieStr, keyword string, size int) ([]albumItem, error) {
	size = clampCoverSize(size)
	albums, err := s.searchAlbumMusicu(ctx, cookieStr, keyword, size)

	if err == nil && len(albums) > 0 {
		return albums, nil
	}
	return s.searchAlbumSoso(ctx, cookieStr, keyword, size)
}

func (s *server) searchAlbumMusicu(ctx context.Context, cookieStr, keyword string, size int) ([]albumItem, error) {
	payload := jsonBody(objOf(
		"comm", objOf("ct", 19, "cv", 1859, "uin", "0"),
		"req", objOf(
			"module", "music.search.SearchCgiService",
			"method", "DoSearchForQQMusicDesktop",
			"param", objOf(
				"num_per_page", 10, "page_num", 1,
				"query", keyword, "search_type", 2,
			),
		),
	))
	headers := map[string]string{
		"User-Agent":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
		"Referer":      "https://y.qq.com/portal/search.html",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)
	var req *OObj
	for attempt := 0; attempt < 2; attempt++ {
		body, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", payload, headers)
		if err != nil {
			return nil, err
		}

		resp, ok := decodeObj(body)
		if !ok {
			return nil, errParse("qq album json parse error")
		}
		req = jobj(resp.get("req"))
		code := jint(req.get("code"))
		if code == 0 {
			break
		}
		// 网关限流（2001/500003）时短暂退避重试一次。
		if (code == 2001 || code == 500003) && attempt == 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		return nil, errParse("qq album gateway error: code=" + itoa64(code))
	}
	albums := make([]albumItem, 0, 10)
	for _, iv := range jarr(jobj(jobj(jobj(req.get("data")).get("body")).get("album")).get("list")) {
		item := jobj(iv)
		albumMID := jstr(item.get("albumMID"))
		if albumMID == "" {
			continue
		}
		albums = append(albums, albumItem{
			Source:      "qq",
			ID:          albumMID,
			Name:        jstr(item.get("albumName")),
			Cover:       sizedCover(albumMID, size),
			AlbumID:     strOrZero(item.get("albumID")),
			AlbumMid:    albumMID,
			Creator:     jstr(item.get("singerName")),
			PublishTime: jstr(item.get("publicTime")),
			Link:        "https://y.qq.com/n/ryqq/albumDetail/" + albumMID,
		})
	}
	if len(albums) == 0 {
		return nil, errParse("no albums found")
	}
	return albums, nil
}

func (s *server) searchAlbumSoso(ctx context.Context, cookieStr, keyword string, size int) ([]albumItem, error) {
	apiURL := "http://c.y.qq.com/soso/fcgi-bin/search_for_qq_cp?" + urlEnc(
		"format", "json", "p", "1", "n", "10", "w", keyword, "t", "8",
	)
	headers := map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
		"Referer":    "https://y.qq.com/portal/search.html",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return nil, err
	}
	resp, ok := decodeObj(body)
	if !ok {
		return nil, errParse("qq album json parse error")
	}
	albums := make([]albumItem, 0, 10)
	for _, iv := range jarr(jobj(jobj(resp.get("data")).get("album")).get("list")) {
		item := jobj(iv)
		if jempty(item.get("albumMID")) {
			continue
		}
		albumMID := jstr(item.get("albumMID"))
		albums = append(albums, albumItem{
			Source:      "qq",
			ID:          albumMID,
			Name:        jstr(item.get("albumName")),
			Cover:       sizedCover(albumMID, size),
			AlbumID:     strOrZero(item.get("albumID")),
			AlbumMid:    albumMID,
			Creator:     jstr(item.get("singerName")),
			PublishTime: jstr(item.get("publicTime")),
			Link:        "https://y.qq.com/n/ryqq/albumDetail/" + albumMID,
		})
	}
	if len(albums) == 0 {
		return nil, errParse("no albums found")
	}
	return albums, nil
}

func (s *server) albumDetail(ctx context.Context, cookieStr, id string, size int) (albumMeta, []Song, error) {
	size = clampCoverSize(size)
	albumMID := strings.TrimSpace(id)
	if albumMID == "" {
		return albumMeta{}, nil, errParse("album id is empty")
	}

	headers := map[string]string{
		"User-Agent":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
		"Referer":      "https://y.qq.com/",
		"Content-Type": "application/json",
	}
	setCookieHeader(headers, cookieStr)

	// 1. album basic info
	detailPayload := jsonBody(objOf(
		"comm", objOf("ct", 24, "cv", 0),
		"album", objOf(
			"module", "music.musichallAlbum.AlbumInfoServer",
			"method", "GetAlbumDetail",
			"param", objOf("albumMid", albumMID),
		),
	))
	detailBody, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", detailPayload, headers)
	if err != nil {
		return albumMeta{}, nil, err
	}
	detailResp, ok := decodeObj(detailBody)
	if !ok {
		return albumMeta{}, nil, errParse("qq album detail json parse error")
	}
	detailAlbum := jobj(detailResp.get("album"))
	if rawCode := detailAlbum.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
		return albumMeta{}, nil, errParse("qq album detail api error code: " + phpStrDefault(rawCode, "?"))
	}

	data := jobj(detailAlbum.get("data"))
	basic := jobj(data.get("basicInfo"))
	infoAlbumID := strOrZero(basic.get("albumID"))
	infoAlbumName := jstr(basic.get("albumName"))
	infoPublishDate := jstr(basic.get("publishDate"))
	infoDesc := jstr(basic.get("desc"))
	if !jempty(basic.get("albumMid")) {
		albumMID = jstr(basic.get("albumMid"))
	}
	if jempty(infoAlbumName) {
		return albumMeta{}, nil, errParse("album not found")
	}

	artistNames := make([]string, 0, 4)
	for _, sv := range jarr(jobj(data.get("singer")).get("singerList")) {
		if name := jobj(sv).get("name"); !jempty(name) {
			artistNames = append(artistNames, jstr(name))
		}
	}
	company := jstr(jobj(data.get("company")).get("name"))

	// 2. paged song list
	const batchSize = 100
	songs := make([]Song, 0, 32)
	totalNum := 0
	for begin := 0; ; begin += batchSize {
		songPayload := jsonBody(objOf(
			"comm", objOf("ct", 24, "cv", 0),
			"album", objOf(
				"module", "music.musichallAlbum.AlbumSongList",
				"method", "GetAlbumSongList",
				"param", objOf("albumMid", albumMID, "begin", begin, "num", batchSize, "order", 2),
			),
		))
		songBody, err := s.post(ctx, "https://u.y.qq.com/cgi-bin/musicu.fcg", songPayload, headers)
		if err != nil {
			return albumMeta{}, nil, err
		}
		songResp, ok := decodeObj(songBody)
		if !ok {
			return albumMeta{}, nil, errParse("qq album songs json parse error")
		}
		songAlbum := jobj(songResp.get("album"))
		if rawCode := songAlbum.get("code"); jint(jissetDefault(rawCode, -1)) != 0 {
			return albumMeta{}, nil, errParse("qq album songs api error code: " + phpStrDefault(rawCode, "?"))
		}
		songData := jobj(songAlbum.get("data"))
		if totalNum == 0 {
			totalNum = int(jint(songData.get("totalNum")))
		}
		pageSongs := jarr(songData.get("songList"))
		if len(pageSongs) == 0 {
			break
		}

		for _, iv := range pageSongs {
			songInfo := jobj(jobj(iv).get("songInfo"))
			mid := jstr(songInfo.get("mid"))
			if mid == "" {
				continue
			}
			singerNames := make([]string, 0, 4)
			for _, sv := range jarr(songInfo.get("singer")) {
				if name := jobj(sv).get("name"); !jempty(name) {
					singerNames = append(singerNames, jstr(name))
				}
			}
			fileData := jobj(songInfo.get("file"))
			interval := jint(songInfo.get("interval"))
			fileSize, bitrate := pickQuality(
				jint(fileData.get("size_flac")),
				jint(fileData.get("size_320mp3")),
				jint(fileData.get("size_128mp3")),
				interval,
			)
			cover := ""
			songAlbumObj := jobj(songInfo.get("album"))
			if !jempty(songAlbumObj.get("mid")) {
				cover = sizedCover(jstr(songAlbumObj.get("mid")), size)
			}
			song := newSong()
			song.ID = mid
			song.Name = jstr(songInfo.get("name"))
			song.Artist = strings.Join(singerNames, "、")
			song.Album = jstr(songAlbumObj.get("name"))
			song.AlbumID = jstr(songAlbumObj.get("mid"))
			song.Duration = int(interval)
			song.Size = fileSize
			song.Bitrate = bitrate
			song.Cover = cover
			song.Link = "https://y.qq.com/n/ryqq/songDetail/" + mid
			song.Extra.o.set("songmid", mid)
			song.Extra.o.set("album_mid", jstr(songAlbumObj.get("mid")))
			song.Extra.o.set("album_id", strOrZero(songAlbumObj.get("id")))
			songs = append(songs, song)
		}
		if len(pageSongs) < batchSize {
			break
		}
		if totalNum > 0 && begin+len(pageSongs) >= totalNum {
			break
		}
	}

	trackCount := totalNum
	if trackCount <= 0 {
		trackCount = len(songs)
	}
	meta := albumMeta{
		Source:      "qq",
		ID:          albumMID,
		Name:        infoAlbumName,
		Cover:       sizedCover(albumMID, size),
		AlbumID:     infoAlbumID,
		AlbumMid:    albumMID,
		TrackCount:  trackCount,
		Creator:     strings.Join(artistNames, "、"),
		Description: infoDesc,
		Company:     company,
		PublishTime: infoPublishDate,
		Link:        "https://y.qq.com/n/ryqq/albumDetail/" + albumMID,
	}
	return meta, songs, nil
}

/* ---------- handlers ---------- */

func (s *server) handleAlbumSearch(w http.ResponseWriter, r *http.Request) {
	kw := httpx.Q(r, "q")
	if kw == "" {
		httpx.Fail(w, 400, "缺少关键词 q")
		return
	}
	items, err := s.searchAlbum(r.Context(), s.cookieText(r.Context()), kw, queryIntDefault(r, "size", 1500))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, items)
}

func (s *server) handleAlbumDetail(w http.ResponseWriter, r *http.Request) {
	id := httpx.Q(r, "id")
	if id == "" {
		httpx.Fail(w, 400, "缺少专辑 id")
		return
	}
	meta, songs, err := s.albumDetail(r.Context(), s.cookieText(r.Context()), id, queryIntDefault(r, "size", 1500))
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, objOf("meta", meta, "songs", songs))
}
