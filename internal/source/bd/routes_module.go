package bd

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"ammusic/internal/httpx"
)

func (s *service) checkAdminToken(w http.ResponseWriter, r *http.Request) bool {
	admin := ""
	if s != nil && strings.TrimSpace(s.adminFile) != "" {
		if raw, err := os.ReadFile(s.adminFile); err == nil {
			admin = strings.TrimSpace(string(raw))
		}
	}
	if admin == "" {
		httpx.Fail(w, 500, msgAdminMissing)
		return false
	}
	supplied := strings.TrimSpace(r.Header.Get("X-BD-Token"))
	if supplied == "" || subtle.ConstantTimeCompare([]byte(supplied), []byte(admin)) != 1 {
		httpx.Fail(w, 403, "invalid admin token")
		return false
	}
	return true
}

func bdFail(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var ae *bdAPIError
	if errors.As(err, &ae) {
		if ae.SignedOut {
			httpx.FailStatus(w, http.StatusUnauthorized, 401, "波点音乐登录已失效，请重新扫码登录")
			return
		}
		httpx.FailStatus(w, 424, 502, ae.Error())
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		httpx.FailStatus(w, 424, 502, "请求超时，请稍后重试")
		return
	}
	httpx.FailStatus(w, 424, 502, err.Error())
}

func bdReadBodyMap(r *http.Request) (map[string]any, error) {
	if r == nil || r.Body == nil {
		return map[string]any{}, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, errors.New("请求体不是有效的 JSON 对象")
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func bdRequireMethod(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	switch len(methods) {
	case 1:
		httpx.Fail(w, 405, methods[0]+" only")
	case 2:
		httpx.Fail(w, 405, methods[0]+" or "+methods[1]+" only")
	default:
		httpx.Fail(w, 405, "不支持的请求方法")
	}
	return false
}

func bdQueryInt(r *http.Request, key string, def int) int {
	if r == nil {
		return def
	}
	v := strings.TrimSpace(r.URL.Query().Get(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// bdQueryPaging resolves offset/limit or page/size and returns:
// page (1-based), pn (0-based upstream page), offset, size.
func bdQueryPaging(r *http.Request, defSize, maxSize int) (page, pn, offset, size int) {
	if defSize <= 0 {
		defSize = 20
	}
	if maxSize <= 0 {
		maxSize = 50
	}
	size = defSize
	if v := bdQueryInt(r, "limit", 0); v > 0 {
		size = v
	}
	if v := bdQueryInt(r, "size", 0); v > 0 {
		size = v
	}
	if size > maxSize {
		size = maxSize
	}
	if size <= 0 {
		size = defSize
	}
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		if off, err := strconv.Atoi(raw); err == nil && off >= 0 {
			offset = off
			pn = offset / size
			page = pn + 1
			return page, pn, offset, size
		}
	}
	page = bdQueryInt(r, "page", 1)
	if page < 1 {
		page = 1
	}
	pn = page - 1
	offset = pn * size
	return page, pn, offset, size
}

// bdQueryOneBasedPaging resolves page/size or offset/limit for upstream 1-based pages.
func bdQueryOneBasedPaging(r *http.Request, defSize, maxSize int) (pn, size int) {
	page, _, _, size := bdQueryPaging(r, defSize, maxSize)
	return page, size
}

func bdScalarText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return strings.TrimSpace(x.String()), true
	case float64:
		return strconv.FormatInt(int64(x), 10), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	}
	return "", false
}

func bdTextValue(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if text, ok := bdScalarText(v); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

func bdBoolValue(m map[string]any, keys ...string) (*bool, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if b := optBool(v); b != nil {
				return b, true
			}
		}
	}
	return nil, false
}

func bdSplitIDList(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if text, ok := bdScalarText(it); ok && positiveDigits(strings.TrimSpace(text)) {
				out = append(out, strings.TrimSpace(text))
				continue
			}
			if sub, ok := it.(map[string]any); ok {
				if id := bdMusicIDFromMap(sub, true); id != "" {
					out = append(out, id)
				}
			}
		}
		return out
	case string:
		parts := strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\n' })
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); positiveDigits(p) {
				out = append(out, p)
			}
		}
		return out
	}
	return nil
}

func bdMusicIDFromMap(m map[string]any, allowGenericID bool) string {
	if m == nil {
		return ""
	}
	if nested, ok := m["song"].(map[string]any); ok && nested != nil {
		if id := bdMusicIDFromMap(nested, true); id != "" {
			return id
		}
	}
	if nested, ok := m["track"].(map[string]any); ok && nested != nil {
		if id := bdMusicIDFromMap(nested, true); id != "" {
			return id
		}
	}
	if pd, ok := m["platformData"].(map[string]any); ok && pd != nil {
		if id, ok := bdScalarText(pd["bodian_id"]); ok && positiveDigits(id) {
			return strings.TrimSpace(id)
		}
	}
	for _, k := range []string{"musicId", "music_id", "musicID", "rid", "songId", "song_id", "trackId", "track_id"} {
		if v, ok := m[k]; ok && v != nil {
			if text, ok := bdScalarText(v); ok && positiveDigits(text) {
				return strings.TrimSpace(text)
			}
		}
	}
	if allowGenericID {
		for _, k := range []string{"id", "remoteId", "remote_id"} {
			if v, ok := m[k]; ok && v != nil {
				if text, ok := bdScalarText(v); ok && positiveDigits(text) {
					return strings.TrimSpace(text)
				}
			}
		}
	}
	return ""
}

func bdTrackIDsFromMap(m map[string]any) ([]string, []int64, error) {
	if m == nil {
		return nil, nil, errors.New("缺少歌曲 musicId")
	}
	raw := make([]string, 0, 4)
	for _, key := range []string{"musicIds", "trackIds", "track_ids", "musicIdList"} {
		if v, ok := m[key]; ok && v != nil {
			raw = append(raw, bdSplitIDList(v)...)
		}
	}
	if v, ok := m["musicId"]; ok && v != nil {
		if text, ok := bdScalarText(v); ok && positiveDigits(text) {
			raw = append(raw, strings.TrimSpace(text))
		} else if list := bdSplitIDList(v); len(list) > 0 {
			raw = append(raw, list...)
		}
	}
	for _, key := range []string{"songs", "tracks", "songList"} {
		if arr, ok := m[key].([]any); ok {
			raw = append(raw, bdSplitIDList(arr)...)
		}
	}
	if song, ok := m["song"].(map[string]any); ok && song != nil {
		if id := bdMusicIDFromMap(song, true); id != "" {
			raw = append(raw, id)
		}
	}
	if track, ok := m["track"].(map[string]any); ok && track != nil {
		if id := bdMusicIDFromMap(track, true); id != "" {
			raw = append(raw, id)
		}
	}
	seen := map[string]bool{}
	idsText := make([]string, 0, len(raw))
	idsInt := make([]int64, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		seen[id] = true
		idsText = append(idsText, id)
		idsInt = append(idsInt, n)
	}
	if len(idsInt) == 0 {
		return nil, nil, errors.New("缺少歌曲 musicId")
	}
	return idsText, idsInt, nil
}

// routePublic handles admin/QR and session/checkin endpoints before the
// credential gate.
func (s *service) routePublic(w http.ResponseWriter, r *http.Request, p string) bool {
	ctx := r.Context()
	switch p {
	case "/api/qr/create":
		if !s.checkAdminToken(w, r) {
			return true
		}
		if !bdRequireMethod(w, r, http.MethodGet, http.MethodPost) {
			return true
		}
		ticket, err := s.createBodianQR(ctx)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, ticket)
		return true
	case "/api/qr/check":
		if !s.checkAdminToken(w, r) {
			return true
		}
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		ticketID := strings.TrimSpace(r.URL.Query().Get("ticket"))
		if ticketID == "" {
			httpx.Fail(w, 400, "缺少 ticket 参数")
			return true
		}
		res, err := s.checkBodianQR(ctx, ticketID)
		if err != nil {
			if errors.Is(err, ErrQRNotFound) {
				httpx.OK200(w, &QRLoginStatus{Status: "expired", Message: err.Error()})
				return true
			}
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true
	case "/api/qr/image":
		if !s.checkAdminToken(w, r) {
			return true
		}
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		ticketID := strings.TrimSpace(r.URL.Query().Get("ticket"))
		if ticketID == "" {
			httpx.Fail(w, 400, "缺少 ticket 参数")
			return true
		}
		png, err := s.qrPNG(ticketID)
		if err != nil {
			if errors.Is(err, ErrQRNotFound) {
				httpx.Fail(w, 404, err.Error())
				return true
			}
			bdFail(w, err)
			return true
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(png)
		return true
	case "/api/session":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		creds := s.creds.Creds()
		httpx.OK200(w, s.sessionFor(ctx, creds, true))
		return true
	case "/api/checkin/status":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		httpx.OK200(w, s.checkInStatusSnapshot())
		return true
	case "/api/checkin":
		if !bdRequireMethod(w, r, http.MethodGet, http.MethodPost) {
			return true
		}
		if s.creds.Creds() == nil {
			httpx.Fail(w, 503, msgCredMissing)
			return true
		}
		res, err := s.claimBodianBenefit(ctx)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true
	}
	return false
}

// routeModule dispatches the full Bodian business API. It returns false when
// the path belongs to the legacy /api/search, /api/artist, /api/album or
// per-song routes.
func (s *service) routeModule(w http.ResponseWriter, r *http.Request, p string, creds *Credentials) bool {
	ctx := r.Context()
	q := r.URL.Query()

	switch p {
	case "/api/session":
		// handled by routePublic; kept for direct calls/backwards compatibility
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		httpx.OK200(w, s.sessionFor(ctx, creds, true))
		return true

	case "/api/stream":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		musicID := firstNonEmpty(strings.TrimSpace(q.Get("musicId")), strings.TrimSpace(q.Get("id")))
		if musicID == "" {
			httpx.Fail(w, 400, "缺少 musicId")
			return true
		}
		if !positiveDigits(musicID) {
			httpx.Fail(w, 400, "musicId 格式不正确")
			return true
		}
		quality, ok := parseRequestedQuality(q.Get("quality"))
		if !ok {
			httpx.Fail(w, 400, "不支持的音质档位")
			return true
		}
		st := strings.ToLower(strings.TrimSpace(firstNonEmpty(q.Get("strict"), q.Get("exact"))))
		strict := st == "1" || st == "true" || st == "yes"
		known, _ := s.getSongWin(ctx, creds, musicID)
		if known == nil {
			known = &Song{
				ID:           musicID,
				Title:        firstNonEmpty(strings.TrimSpace(q.Get("title")), "波点歌曲"),
				Artist:       firstNonEmpty(strings.TrimSpace(q.Get("artist")), "未知歌手"),
				Source:       bdSourceName,
				RemoteID:     musicID,
				PlatformData: map[string]string{"bodian_id": musicID},
			}
		}
		track, err := s.resolveBodianStream(ctx, creds, musicID, quality, strict, known)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, track)
		return true

	case "/api/song/info":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		musicID := firstNonEmpty(strings.TrimSpace(q.Get("musicId")), strings.TrimSpace(q.Get("id")))
		if musicID == "" {
			httpx.Fail(w, 400, "缺少 musicId")
			return true
		}
		if !positiveDigits(musicID) {
			httpx.Fail(w, 400, "musicId 格式不正确")
			return true
		}
		song, err := s.getSongWin(ctx, creds, musicID)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, song)
		return true

	case "/api/encyclopedia":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		musicID := strings.TrimSpace(firstNonEmpty(q.Get("musicId"), q.Get("id")))
		if musicID == "" {
			httpx.Fail(w, 400, "缺少 musicId")
			return true
		}
		if !positiveDigits(musicID) {
			httpx.Fail(w, 400, "musicId 格式不正确")
			return true
		}
		out, err := s.encyclopedia(ctx, creds, musicID)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, out)
		return true

	case "/api/climax":
		s.handleClimax(w, r, creds)
		return true

	case "/api/rank/list":
		s.handleRankList(w, r, creds)
		return true

	case "/api/rank/songs":
		s.handleRankSongs(w, r, creds)
		return true

	case "/api/search/songs":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		kw := firstNonEmpty(strings.TrimSpace(q.Get("keyword")), strings.TrimSpace(q.Get("kw")))
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return true
		}
		_, pn, offset, size := bdQueryPaging(r, 20, 50)
		items, total, err := s.searchSongsWin(ctx, creds, kw, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, offset, size, total))
		return true

	case "/api/artist/search":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		kw := firstNonEmpty(strings.TrimSpace(q.Get("keyword")), strings.TrimSpace(q.Get("kw")))
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return true
		}
		_, pn, offset, size := bdQueryPaging(r, 10, 50)
		items, total, err := s.searchArtistsWin(ctx, creds, kw, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, offset, size, total))
		return true

	case "/api/album/search":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		kw := firstNonEmpty(strings.TrimSpace(q.Get("keyword")), strings.TrimSpace(q.Get("kw")))
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return true
		}
		_, pn, offset, size := bdQueryPaging(r, 10, 50)
		items, total, err := s.searchAlbumsWin(ctx, creds, kw, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, offset, size, total))
		return true

	case "/api/playlist/search":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		kw := firstNonEmpty(strings.TrimSpace(q.Get("keyword")), strings.TrimSpace(q.Get("kw")))
		if kw == "" {
			httpx.Fail(w, 400, "缺少 keyword")
			return true
		}
		_, pn, offset, size := bdQueryPaging(r, 20, 50)
		items, total, err := s.searchPlaylistsWin(ctx, creds, kw, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, offset, size, total))
		return true

	case "/api/artist/detail":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("artistId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if !positiveDigits(id) {
			httpx.Fail(w, 400, "id 格式不正确")
			return true
		}
		res, err := s.getArtistWin(ctx, creds, id)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true

	case "/api/artist/songs":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("artistId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if !positiveDigits(id) {
			httpx.Fail(w, 400, "id 格式不正确")
			return true
		}
		pn, size := bdQueryOneBasedPaging(r, 30, 50)
		items, total, err := s.getArtistSongsWin(ctx, creds, id, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, (pn-1)*size, size, total))
		return true

	case "/api/artist/albums":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("artistId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if !positiveDigits(id) {
			httpx.Fail(w, 400, "id 格式不正确")
			return true
		}
		pn, size := bdQueryOneBasedPaging(r, 20, 50)
		items, total, err := s.getArtistAlbumsWin(ctx, creds, id, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, (pn-1)*size, size, total))
		return true

	case "/api/album/detail":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("albumId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if !positiveDigits(id) {
			httpx.Fail(w, 400, "id 格式不正确")
			return true
		}
		album, intro, err := s.getAlbumWin(ctx, creds, id)
		if err != nil {
			bdFail(w, err)
			return true
		}
		size := bdQueryInt(r, "size", 50)
		if v := bdQueryInt(r, "limit", 0); v > 0 {
			size = v
		}
		if size <= 0 || size > 100 {
			size = 50
		}
		songs, total, err := s.getAlbumSongsWin(ctx, creds, id, 1, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, AlbumDetail{Album: *album, Songs: makeSearchResult(songs, 0, size, total), Intro: intro})
		return true

	case "/api/album/songs":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("albumId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if !positiveDigits(id) {
			httpx.Fail(w, 400, "id 格式不正确")
			return true
		}
		pn, size := bdQueryOneBasedPaging(r, 30, 100)
		items, total, err := s.getAlbumSongsWin(ctx, creds, id, pn, size)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, makeSearchResult(items, (pn-1)*size, size, total))
		return true

	case "/api/playlist/public":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("playlistId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		res, err := s.loadPublicPlaylist(ctx, creds, id, bdQueryInt(r, "source", 0))
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true

	case "/api/playlists":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		res, err := s.loadPlaylists(ctx, creds)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"playlists": res})
		return true

	case "/api/playlist/songs":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("playlistId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		res, err := s.loadAccountPlaylistSongs(ctx, creds, id, bdQueryInt(r, "source", 0))
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true

	case "/api/playlist/create":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		name := bdTextValue(m, "name", "listname", "title")
		if name == "" {
			httpx.Fail(w, 400, "歌单名称不能为空")
			return true
		}
		res, err := s.createPlaylist(ctx, creds, name)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true

	case "/api/playlist/edit":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		id := bdTextValue(m, "id", "playlistId", "playlist_id")
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if _, _, ok := parsePlaylistID(id); !ok {
			httpx.Fail(w, 400, "波点歌单编号格式不正确")
			return true
		}
		name := bdTextValue(m, "name", "title")
		if name == "" {
			httpx.Fail(w, 400, "歌单名称不能为空")
			return true
		}
		var desc *string
		for _, k := range []string{"description", "desc"} {
			if v, ok := m[k]; ok && v != nil {
				if text, ok := bdScalarText(v); ok {
					val := strings.TrimSpace(text)
					desc = &val
				}
				break
			}
		}
		res, err := s.editPlaylist(ctx, creds, id, name, desc)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true

	case "/api/playlist/delete":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		id := bdTextValue(m, "id", "playlistId", "playlist_id")
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if _, _, ok := parsePlaylistID(id); !ok {
			httpx.Fail(w, 400, "波点歌单编号格式不正确")
			return true
		}
		if err := s.deletePlaylist(ctx, creds, id); err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"deleted": true, "id": id})
		return true

	case "/api/playlist/add", "/api/playlist/remove":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		id := bdTextValue(m, "id", "playlistId", "playlist_id", "listId", "listid")
		if id == "" {
			httpx.Fail(w, 400, "缺少歌单 id 参数")
			return true
		}
		if _, _, ok := parsePlaylistID(id); !ok {
			httpx.Fail(w, 400, "波点歌单编号格式不正确")
			return true
		}
		idsText, idsInt, err := bdTrackIDsFromMap(m)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		add := p == "/api/playlist/add"
		if err := s.mutatePlaylistSongs(ctx, creds, id, idsInt, add); err != nil {
			bdFail(w, err)
			return true
		}
		if add {
			httpx.OK200(w, map[string]any{"added": true, "id": id, "musicIds": idsText, "count": len(idsText)})
		} else {
			httpx.OK200(w, map[string]any{"removed": true, "id": id, "musicIds": idsText, "count": len(idsText)})
		}
		return true

	case "/api/like":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		musicID := bdMusicIDFromMap(m, true)
		if musicID == "" {
			httpx.Fail(w, 400, "缺少歌曲 musicId")
			return true
		}
		likedPtr, ok := bdBoolValue(m, "liked", "like", "state")
		if !ok || likedPtr == nil {
			httpx.Fail(w, 400, "缺少 liked 参数")
			return true
		}
		fondID, err := s.likeSong(ctx, creds, musicID, *likedPtr)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{
			"liked": *likedPtr, "musicId": musicID,
			"fondPlaylistId": playlistID(BDPlaylistOwn, fondID),
		})
		return true

	case "/api/like/state":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		musicID := strings.TrimSpace(firstNonEmpty(q.Get("musicId"), q.Get("id")))
		if musicID == "" {
			httpx.Fail(w, 400, "缺少 musicId")
			return true
		}
		if !positiveDigits(musicID) {
			httpx.Fail(w, 400, "musicId 格式不正确")
			return true
		}
		liked, err := s.likeState(ctx, creds, musicID)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"liked": liked, "musicId": musicID})
		return true

	case "/api/daily":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		res, err := s.loadDailySongs(ctx, creds)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, res)
		return true

	case "/api/comments":
		if r.Method == http.MethodGet {
			musicID := strings.TrimSpace(firstNonEmpty(q.Get("musicId"), q.Get("id")))
			if musicID == "" {
				httpx.Fail(w, 400, "缺少 musicId")
				return true
			}
			if !positiveDigits(musicID) {
				httpx.Fail(w, 400, "musicId 格式不正确")
				return true
			}
			page := bdQueryInt(r, "page", 1)
			size := bdQueryInt(r, "size", 30)
			if v := bdQueryInt(r, "limit", 0); v > 0 {
				size = v
			}
			if page < 1 {
				page = 1
			}
			if size <= 0 {
				size = 30
			}
			if size > 50 {
				size = 50
			}
			res, err := s.loadComments(ctx, creds, musicID, page, size)
			if err != nil {
				bdFail(w, err)
				return true
			}
			httpx.OK200(w, res)
			return true
		}
		if r.Method == http.MethodPost {
			m, err := bdReadBodyMap(r)
			if err != nil {
				httpx.Fail(w, 400, err.Error())
				return true
			}
			musicID := bdMusicIDFromMap(m, false)
			if musicID == "" {
				httpx.Fail(w, 400, "缺少 musicId")
				return true
			}
			content := bdTextValue(m, "content", "text", "message")
			if content == "" {
				httpx.Fail(w, 400, "评论内容不能为空")
				return true
			}
			comment, err := s.publishComment(ctx, creds, musicID, content)
			if err != nil {
				bdFail(w, err)
				return true
			}
			httpx.OK200(w, map[string]any{"comment": comment})
			return true
		}
		httpx.Fail(w, 405, "GET or POST only")
		return true

	case "/api/comments/like":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		musicID := bdMusicIDFromMap(m, false)
		if musicID == "" {
			httpx.Fail(w, 400, "缺少 musicId")
			return true
		}
		commentID := bdTextValue(m, "commentId", "comment_id", "cid")
		if commentID == "" {
			httpx.Fail(w, 400, "缺少 commentId")
			return true
		}
		likedPtr, ok := bdBoolValue(m, "liked", "like", "state")
		if !ok || likedPtr == nil {
			httpx.Fail(w, 400, "缺少 liked 参数")
			return true
		}
		if err := s.likeComment(ctx, creds, musicID, commentID, *likedPtr); err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"liked": *likedPtr, "commentId": commentID})
		return true

	case "/api/albums/collected":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		albums, err := s.loadCollectedAlbums(ctx, creds)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"albums": albums})
		return true

	case "/api/album/collect":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		albumID := bdTextValue(m, "albumId", "album_id", "id")
		if albumID == "" {
			httpx.Fail(w, 400, "缺少 albumId")
			return true
		}
		if !positiveDigits(albumID) {
			httpx.Fail(w, 400, "albumId 格式不正确")
			return true
		}
		collectedPtr, ok := bdBoolValue(m, "collected", "collect", "state")
		if !ok || collectedPtr == nil {
			httpx.Fail(w, 400, "缺少 collected 参数")
			return true
		}
		if err := s.collectWrite(ctx, creds, BDPlaylistAlbum, albumID, *collectedPtr); err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"collected": *collectedPtr, "albumId": albumID})
		return true

	case "/api/artists/followed":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		artists, err := s.loadFollowedArtists(ctx, creds)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"artists": artists})
		return true

	case "/api/artist/follow":
		if !bdRequireMethod(w, r, http.MethodPost) {
			return true
		}
		m, err := bdReadBodyMap(r)
		if err != nil {
			httpx.Fail(w, 400, err.Error())
			return true
		}
		artistID := bdTextValue(m, "artistId", "artist_id", "id")
		if artistID == "" {
			httpx.Fail(w, 400, "缺少 artistId")
			return true
		}
		if !positiveDigits(artistID) {
			httpx.Fail(w, 400, "artistId 格式不正确")
			return true
		}
		followPtr, ok := bdBoolValue(m, "following", "followed", "follow", "state")
		if !ok || followPtr == nil {
			httpx.Fail(w, 400, "缺少 following 参数")
			return true
		}
		if err := s.collectWrite(ctx, creds, BDPlaylistArtist, artistID, *followPtr); err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"following": *followPtr, "artistId": artistID})
		return true

	case "/api/collect/state":
		if !bdRequireMethod(w, r, http.MethodGet) {
			return true
		}
		source := bdQueryInt(r, "source", 0)
		if source <= 0 {
			httpx.Fail(w, 400, "缺少 source 参数")
			return true
		}
		rawID := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("sourceId"), q.Get("source_id")))
		if rawID == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return true
		}
		if !positiveDigits(rawID) {
			httpx.Fail(w, 400, "id 格式不正确")
			return true
		}
		collected, err := s.collectState(ctx, creds, source, rawID)
		if err != nil {
			bdFail(w, err)
			return true
		}
		httpx.OK200(w, map[string]any{"source": source, "id": rawID, "collected": collected})
		return true
	}
	return false
}
