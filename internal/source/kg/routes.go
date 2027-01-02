package kg

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"ammusic/internal/httpx"
)

func kgFail(w http.ResponseWriter, status int, err error) {
	msg := "请求失败"
	if err != nil {
		msg = err.Error()
	}
	if status == http.StatusBadGateway {
		// Cloudflare/tunnel replaces origin 502 responses with a generic plain
		// "error code: 502" page. Keep the JSON envelope code (502) while
		// replying HTTP 424 so clients still receive the real error message.
		httpx.FailStatus(w, http.StatusFailedDependency, status, msg)
		return
	}
	httpx.Fail(w, status, msg)
}

func (s *service) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	admin := ""
	if strings.TrimSpace(s.adminFile) != "" {
		if raw, err := os.ReadFile(s.adminFile); err == nil {
			admin = strings.TrimSpace(string(raw))
		}
	}
	if admin == "" {
		httpx.Fail(w, 500, "admin_token.txt 未配置")
		return false
	}
	if r.Header.Get("X-KG-Token") != admin {
		httpx.Fail(w, 403, "invalid admin token")
		return false
	}
	return true
}

// handleCredentials requires POST + X-KG-Token and replaces the stored cookie.
// Body may be {"cookie":"..."} (JSON) or raw cookie text.
func (s *service) handleCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.Fail(w, 405, "POST only")
		return
	}
	if !s.requireAdmin(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		kgFail(w, 400, err)
		return
	}
	raw := strings.TrimSpace(string(body))
	cookie := ""
	editionRaw := ""
	if m, ok := decodeJSONObject(body); ok {
		for _, key := range []string{"cookie", "Cookie", "raw", "value"} {
			if v, ok := scalarText(m[key]); ok && strings.TrimSpace(v) != "" {
				cookie = strings.TrimSpace(v)
				break
			}
		}
		for _, key := range []string{"edition", "Edition"} {
			if v, ok := scalarText(m[key]); ok && strings.TrimSpace(v) != "" {
				editionRaw = strings.TrimSpace(v)
				break
			}
		}
	} else {
		cookie = raw
	}
	if cookie == "" {
		httpx.Fail(w, 400, "需要 cookie 字段")
		return
	}
	edition := s.edition
	if editionRaw != "" {
		switch strings.ToLower(editionRaw) {
		case "concept":
			if edition.StoredValue != Concept.StoredValue {
				httpx.Fail(w, 400, "该接口仅支持酷狗音乐（standard），概念版请使用 /kg")
				return
			}
		case "standard":
			if edition.StoredValue != Standard.StoredValue {
				httpx.Fail(w, 400, "该接口仅支持酷狗概念版（concept），酷狗音乐请使用 /kugou")
				return
			}
		default:
			httpx.Fail(w, 400, "edition 仅支持 concept 或 standard")
			return
		}
	}
	cookie = setEditionCookie(cookie, edition)
	auth, err := kugouAuth(cookie)
	if err != nil {
		kgFail(w, 400, errors.New("酷狗登录 cookie 缺少 userid/token"))
		return
	}
	if err := s.creds.Save(cookie); err != nil {
		kgFail(w, 500, err)
		return
	}
	s.resetCheckInState()
	s.notifyCheckIn()
	sess := s.inspectSession(cookie)
	httpx.OK200(w, struct {
		Updated bool    `json:"updated"`
		UserID  string  `json:"userId"`
		Edition string  `json:"edition"`
		Session Session `json:"session"`
	}{true, auth.UserID, edition.StoredValue, sess})
}

// handleLogout requires POST + X-KG-Token and clears the stored cookie.
func (s *service) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.Fail(w, 405, "POST only")
		return
	}
	if !s.requireAdmin(w, r) {
		return
	}
	if err := s.creds.Clear(); err != nil {
		kgFail(w, 500, err)
		return
	}
	httpx.OK200(w, struct {
		LoggedOut bool `json:"loggedOut"`
	}{true})
}

func queryInt(r *http.Request, key string, def int) int {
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

func queryBool(r *http.Request, key string) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	return v == "1" || v == "true" || v == "yes"
}

func readBodyMap(r *http.Request) (map[string]any, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return map[string]any{}, nil
	}
	m, ok := decodeJSONObject(body)
	if !ok {
		return nil, errors.New("请求体不是有效的 JSON 对象")
	}
	return m, nil
}

func bodyBool(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		if v, ok := m[key]; ok {
			switch t := v.(type) {
			case bool:
				return t
			case string:
				v := strings.ToLower(strings.TrimSpace(t))
				return v == "1" || v == "true" || v == "yes"
			default:
				if s, ok := scalarText(v); ok {
					v := strings.ToLower(strings.TrimSpace(s))
					return v == "1" || v == "true" || v == "yes"
				}
			}
		}
	}
	return false
}

// songFromBodyMap builds a Song from a JSON object (the inverse of the API song shape).
func songFromBodyMap(m map[string]any) (Song, error) {
	if m == nil {
		return Song{}, errors.New("缺少歌曲信息")
	}
	if inner := objAt(m, "song"); inner != nil {
		m = inner
	}
	song := Song{
		ID:             jFirstText(m, "id"),
		Title:          jFirstText(m, "title", "name"),
		Artist:         jFirstText(m, "artist", "singer"),
		Album:          jFirstText(m, "album"),
		AlbumID:        jFirstText(m, "albumId", "album_id"),
		Source:         "kugou",
		RemoteID:       jFirstText(m, "remoteId", "remote_id", "hash"),
		ArtworkURL:     kugouHDArtwork(jFirstText(m, "artworkUrl", "artwork", "cover")),
		PlatformData:   map[string]string{},
		CatalogArtists: nil,
	}
	if pd := objAt(m, "platformData"); pd != nil {
		for k, v := range pd {
			if s, ok := scalarText(v); ok {
				song.PlatformData[k] = s
			}
		}
	}
	if song.RemoteID == "" {
		song.RemoteID = firstNonEmpty(song.PlatformData["hash"], song.PlatformData["file_hash"])
	}
	if song.DurationMs <= 0 {
		if n, ok := jFirstLong(m, "durationMs", "duration", "timelen"); ok && n > 0 {
			song.DurationMs = n
		}
	}
	if catalog := objAt(m, "catalog"); catalog != nil {
		refs := parseKugouCatalogReferences(catalog)
		song.CatalogArtists = refs.Artists
		song.CatalogAlbum = refs.Album
	}
	if arr := arrAt(m, "artists"); len(arr) > 0 && len(song.CatalogArtists) == 0 {
		for _, raw := range arr {
			if obj, ok := raw.(map[string]any); ok {
				song.CatalogArtists = append(song.CatalogArtists, ArtistRef{
					ID:   jText(obj, "id"),
					Name: firstNonEmpty(jText(obj, "name"), jText(obj, "artistName")),
				})
			}
		}
	}
	if song.PlatformData["hash"] == "" && song.RemoteID != "" {
		song.PlatformData["hash"] = song.RemoteID
	}
	if song.Title == "" && song.RemoteID == "" {
		return Song{}, errors.New("缺少歌曲 title 或 hash")
	}
	return song, nil
}

func (s *service) handleAPI(w http.ResponseWriter, r *http.Request, p string) {
	if s.cacheableResult(r, p) {
		s.serveCachedResult(w, r, p, func(out http.ResponseWriter, req *http.Request) {
			s.serveAPI(out, req, p)
		})
		return
	}
	s.serveAPI(w, r, p)
}

func (s *service) serveAPI(w http.ResponseWriter, r *http.Request, p string) {
	ctx := r.Context()
	q := r.URL.Query()
	cookie := s.creds.Cookie()

	switch p {
	case "/api/climax":
		s.handleClimax(w, r)
		return
	case "/api/encyclopedia":
		s.handleEncyclopedia(w, r)
		return
	case "/api/session":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		httpx.OK200(w, s.refreshSession(ctx))
		return

	case "/api/search":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		keyword := strings.TrimSpace(firstNonEmpty(q.Get("keyword"), q.Get("q"), q.Get("query")))
		if keyword == "" {
			httpx.Fail(w, 400, "缺少 keyword 参数")
			return
		}
		size := clampInt(queryInt(r, "size", queryInt(r, "limit", 20)), 1, 50)
		offset := queryInt(r, "offset", -1)
		if offset < 0 {
			page := clampInt(queryInt(r, "page", 1), 1, 1000)
			offset = (page - 1) * size
		}
		res, err := s.searchKugouSongs(ctx, keyword, offset, size, cookie)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/search/album":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		keyword := strings.TrimSpace(firstNonEmpty(q.Get("keyword"), q.Get("q"), q.Get("query")))
		if keyword == "" {
			httpx.Fail(w, 400, "缺少 keyword 参数")
			return
		}
		size := clampInt(queryInt(r, "size", queryInt(r, "limit", 20)), 1, 50)
		offset := clampInt(queryInt(r, "offset", 0), 0, 100000)
		res, err := s.searchAlbums(ctx, keyword, offset, size, cookie)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/artist/search":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		keyword := strings.TrimSpace(firstNonEmpty(q.Get("keyword"), q.Get("q"), q.Get("query")))
		if keyword == "" {
			httpx.Fail(w, 400, "缺少 keyword 参数")
			return
		}
		offset := clampInt(queryInt(r, "offset", 0), 0, 100000)
		limit := clampInt(queryInt(r, "limit", 20), 1, 50)
		res, err := s.searchArtists(ctx, keyword, offset, limit)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/artist":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("singerId"), q.Get("singerid")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		res, err := s.getArtist(ctx, id)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/artist/songs":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("singerId"), q.Get("singerid")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		offset := clampInt(queryInt(r, "offset", 0), 0, 100000)
		limit := clampInt(queryInt(r, "limit", 30), 1, 100)
		res, err := s.getArtistSongs(ctx, id, offset, limit)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/artist/albums":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("singerId"), q.Get("singerid")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		offset := clampInt(queryInt(r, "offset", 0), 0, 100000)
		limit := clampInt(queryInt(r, "limit", 30), 1, 100)
		res, err := s.getArtistAlbums(ctx, id, offset, limit)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/album":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("albumId"), q.Get("albumid")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		res, err := s.getAlbum(ctx, id)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/album/songs":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("albumId"), q.Get("albumid")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		offset := clampInt(queryInt(r, "offset", 0), 0, 100000)
		limit := clampInt(queryInt(r, "limit", 50), 1, 100)
		res, err := s.getAlbumSongs(ctx, id, offset, limit)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/playlist/search":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		keyword := strings.TrimSpace(firstNonEmpty(q.Get("keyword"), q.Get("q"), q.Get("query")))
		if keyword == "" {
			httpx.Fail(w, 400, "缺少 keyword 参数")
			return
		}
		offset := clampInt(queryInt(r, "offset", 0), 0, 100000)
		limit := clampInt(queryInt(r, "limit", 20), 1, 50)
		res, err := s.searchPlaylists(ctx, keyword, offset, limit)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/playlist/public":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("specialid"), q.Get("specialId")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		res, err := s.publicPlaylist(ctx, id)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/playlist/import":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		id := strings.TrimSpace(firstNonEmpty(q.Get("id"), q.Get("url"), q.Get("link")))
		if id == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		res, err := s.importKugouPlaylist(ctx, id)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/link":
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			httpx.Fail(w, 405, "GET or POST only")
			return
		}
		song := buildSongFromParams(q.Get)
		if song.RemoteID == "" {
			if r.Method == http.MethodPost {
				if m, err := readBodyMap(r); err == nil {
					if built, err := songFromBodyMap(m); err == nil {
						song = built
					}
				}
			}
		}
		if strings.TrimSpace(song.RemoteID) == "" {
			httpx.Fail(w, 400, "缺少 hash 参数")
			return
		}
		requested, _ := parseRequestedQuality(firstNonEmpty(q.Get("quality"), q.Get("level"), song.PlatformData["quality"]))
		strict := queryBool(r, "strict")
		track, err := s.resolveKugou(ctx, song, requested, cookie, strict)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, track)
		return

	case "/api/lyrics":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		song := buildSongFromParams(q.Get)
		if strings.TrimSpace(song.RemoteID) == "" {
			httpx.Fail(w, 400, "缺少 hash 参数")
			return
		}
		lyrics := s.fetchKugouLyrics(ctx, &song)
		if lyrics == nil {
			httpx.Fail(w, 404, "未找到可用的酷狗歌词")
			return
		}
		httpx.OK200(w, lyrics)
		return

	case "/api/comments":
		if r.Method == http.MethodPost {
			s.handlePostComment(w, r)
			return
		}
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET or POST only")
			return
		}
		page := clampInt(queryInt(r, "page", 1), 1, 1000)
		mixID := strings.TrimSpace(firstNonEmpty(q.Get("mixId"), q.Get("mixid"), q.Get("mix_id")))
		var song Song
		if mixID == "" {
			song = buildSongFromParams(q.Get)
			if strings.TrimSpace(song.RemoteID) == "" {
				httpx.Fail(w, 400, "缺少 hash 或 mixId 参数")
				return
			}
			mixID = s.resolveCommentAlbumAudioID(ctx, &song)
		}
		if mixID == "" {
			httpx.Fail(w, 400, "无法确定歌曲的 mixId")
			return
		}
		res, err := s.loadCommentsPage(ctx, mixID, page)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/comments/replies":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		mixID := strings.TrimSpace(firstNonEmpty(q.Get("mixId"), q.Get("mixid"), q.Get("mix_id")))
		childrenID := strings.TrimSpace(firstNonEmpty(q.Get("childrenId"), q.Get("childrenid"), q.Get("children_id")))
		tid := strings.TrimSpace(firstNonEmpty(q.Get("tid"), q.Get("threadId")))
		if mixID == "" || childrenID == "" || tid == "" {
			httpx.Fail(w, 400, "缺少 mixId、childrenId 或 tid 参数")
			return
		}
		page := clampInt(queryInt(r, "page", 1), 1, 1000)
		res, err := s.loadCommentFloor(ctx, mixID, childrenID, tid, page)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/playlists":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		res, err := s.loadKugouPlaylists(ctx)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"playlists": res})
		return

	case "/api/playlist/songs":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		playlist := playlistFromQuery(q)
		if playlist.ID == "" {
			httpx.Fail(w, 400, "缺少 id 参数")
			return
		}
		res, err := s.loadKugouPlaylistSongs(ctx, playlist)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/playlist/create":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		name := ""
		for _, key := range []string{"name", "listname", "title"} {
			if v, ok := scalarText(m[key]); ok {
				name = v
				break
			}
		}
		created, err := s.createPlaylist(ctx, name)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		if created == nil {
			kgFail(w, 502, errors.New("酷狗歌单创建失败：未返回歌单编号"))
			return
		}
		httpx.OK200(w, created)
		return

	case "/api/playlist/delete":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		var playlist *Playlist
		if obj := objAt(m, "playlist"); obj != nil {
			p := playlistFromMap(obj)
			playlist = &p
		} else {
			id := firstNonEmpty(jText(m, "id"), jText(m, "playlistId"), jText(m, "listid"), jText(m, "listId"))
			if id != "" && !strings.HasPrefix(id, kugouCloudPrefix) && jText(m, "id") == "" && jText(m, "playlistId") == "" {
				id = kugouCloudPrefix + id
			}
			if id == "" {
				httpx.Fail(w, 400, "缺少 id 参数")
				return
			}
			all, err := s.loadKugouPlaylists(ctx)
			if err != nil {
				kgFail(w, 502, err)
				return
			}
			for i := range all {
				if all[i].ID == id || (all[i].PlatformData["listid"] != "" && all[i].PlatformData["listid"] == strings.TrimPrefix(id, kugouCloudPrefix)) {
					p := all[i]
					playlist = &p
					break
				}
			}
			if playlist == nil {
				httpx.Fail(w, 404, "未找到酷狗歌单")
				return
			}
		}
		if err := s.deletePlaylist(ctx, *playlist); err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"deleted": true, "id": playlist.ID})
		return

	case "/api/playlist/add":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		listID := playlistListIDFromMap(m)
		if listID == "" {
			httpx.Fail(w, 400, "缺少歌单 listid 参数")
			return
		}
		song, err := songFromBodyMap(m)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		summary, err := kugouAdd(ctx, s, listID, song, cookie)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"added": true, "summary": summary})
		return

	case "/api/playlist/remove":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		listID := playlistListIDFromMap(m)
		playlistID := firstNonEmpty(jText(m, "playlistId"), jText(m, "playlist_id"), jText(m, "id"))
		if playlistID == "" && listID != "" {
			playlistID = kugouCloudPrefix + listID
		}
		if listID == "" {
			httpx.Fail(w, 400, "缺少歌单 listid 参数")
			return
		}
		song, err := songFromBodyMap(m)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		fileID, summary, err := kugouRemove(ctx, s, listID, playlistID, song, cookie)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"removed": true, "fileId": fileID, "summary": summary})
		return

	case "/api/like":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		song, err := songFromBodyMap(m)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		liked := bodyBool(m, "liked", "like", "desired")
		summary, err := s.setLiked(ctx, song, liked, cookie)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"liked": liked, "summary": summary})
		return

	case "/api/daily":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		songs, err := s.loadDailySongs(ctx)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"songs": songs})
		return

	case "/api/feed":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		payload, err := s.handleFeed(ctx, cookie, r)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, payload)
		return

	case "/api/theme":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		if !isKugouThemeTag(httpx.Q(r, "tag")) {
			httpx.Fail(w, 400, "缺少或无效的 tag 参数")
			return
		}
		payload, err := s.handleTheme(ctx, cookie, r)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, payload)
		return

	case "/api/checkin/status":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		httpx.OK200(w, s.checkInStatusSnapshot())
		return

	case "/api/checkin":
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			httpx.Fail(w, 405, "GET or POST only")
			return
		}
		res, err := s.claimConceptBenefit(ctx)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return

	case "/api/albums/collected":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		albums, err := s.loadCollectedAlbums(ctx)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"albums": albums})
		return

	case "/api/album/collect":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		albumID := firstNonEmpty(jText(m, "albumId"), jText(m, "album_id"), jText(m, "id"))
		if albumID == "" {
			httpx.Fail(w, 400, "缺少 albumId 参数")
			return
		}
		desired := bodyBool(m, "collected", "collect", "desired", "favorite")
		if err := s.setAlbumCollected(ctx, albumID, desired, cookie); err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"albumId": albumID, "collected": desired})
		return

	case "/api/artists/followed":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		artists, err := s.loadFollowedArtists(ctx)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"artists": artists})
		return

	case "/api/artist/follow":
		if r.Method != http.MethodPost {
			httpx.Fail(w, 405, "POST only")
			return
		}
		m, err := readBodyMap(r)
		if err != nil {
			kgFail(w, 400, err)
			return
		}
		singerID := firstNonEmpty(jText(m, "singerId"), jText(m, "singerid"), jText(m, "artistId"), jText(m, "artist_id"), jText(m, "id"))
		if singerID == "" {
			httpx.Fail(w, 400, "缺少 singerId 参数")
			return
		}
		desired := bodyBool(m, "following", "follow", "desired")
		if err := s.setArtistFollowed(ctx, singerID, desired, cookie); err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, map[string]any{"singerId": singerID, "following": desired})
		return

	case "/api/qr/create":
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			httpx.Fail(w, 405, "GET or POST only")
			return
		}
		if !s.requireAdmin(w, r) {
			return
		}
		editionParam := firstNonEmpty(q.Get("edition"), q.Get("mode"))
		edition := s.edition
		if editionParam != "" {
			switch strings.ToLower(editionParam) {
			case "concept":
				if edition.StoredValue != Concept.StoredValue {
					httpx.Fail(w, 400, "该接口仅支持酷狗音乐（standard），概念版请使用 /kg")
					return
				}
			case "standard":
				if edition.StoredValue != Standard.StoredValue {
					httpx.Fail(w, 400, "该接口仅支持酷狗概念版（concept），酷狗音乐请使用 /kugou")
					return
				}
			default:
				httpx.Fail(w, 400, "edition 仅支持 concept 或 standard")
				return
			}
		}
		ticket, err := s.createKugouQR(ctx, edition)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, ticket)
		return

	case "/api/qr/check":
		if r.Method != http.MethodGet {
			httpx.Fail(w, 405, "GET only")
			return
		}
		if !s.requireAdmin(w, r) {
			return
		}
		ticket := strings.TrimSpace(firstNonEmpty(q.Get("ticket"), q.Get("id"), q.Get("key")))
		if ticket == "" {
			httpx.Fail(w, 400, "缺少 ticket 参数")
			return
		}
		res, err := s.checkKugouQR(ctx, ticket)
		if err != nil {
			kgFail(w, 502, err)
			return
		}
		httpx.OK200(w, res)
		return
	}
	if s.handleRankRoute(w, r, p, cookie) {
		return
	}
	if s.handleRecommendRoute(w, r, p, cookie) {
		return
	}
	if s.handleRecognizeRoute(w, r, p, cookie) {
		return
	}
	httpx.Fail(w, 404, "unknown kugou endpoint: "+p)
}

// handleQRImage serves the QR code as a PNG. It requires the KG admin token
// because the ticket is part of the global login flow.
func (s *service) handleQRImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, 405, "GET only")
		return
	}
	if !s.requireAdmin(w, r) {
		return
	}
	ticket := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("ticket"), r.URL.Query().Get("id")))
	if ticket == "" {
		httpx.Fail(w, 400, "缺少 ticket 参数")
		return
	}
	raw, err := s.QRPNG(ticket)
	if err != nil {
		kgFail(w, 404, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *service) handlePostComment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m, err := readBodyMap(r)
	if err != nil {
		kgFail(w, 400, err)
		return
	}
	content := strings.TrimSpace(firstNonEmpty(jText(m, "content"), jText(m, "text"), jText(m, "message")))
	if content == "" {
		httpx.Fail(w, 400, "评论内容不能为空")
		return
	}
	mixID := strings.TrimSpace(firstNonEmpty(jText(m, "mixId"), jText(m, "mixid"), jText(m, "mix_id")))
	childrenID := strings.TrimSpace(firstNonEmpty(jText(m, "childrenId"), jText(m, "childrenid"), jText(m, "children_id")))
	isOwnerReply := bodyBool(m, "isOwnerReply", "ownerReply", "owner")
	if mixID == "" {
		// Allow posting from a song object by resolving its mixId.
		song, err := songFromBodyMap(m)
		if err == nil && strings.TrimSpace(song.RemoteID) != "" {
			mixID = s.resolveCommentAlbumAudioID(ctx, &song)
		}
	}
	if mixID == "" {
		httpx.Fail(w, 400, "缺少 mixId 参数")
		return
	}
	if childrenID == "" {
		childrenID = mixID
	}
	var nestedID int64
	if rawID := firstNonEmpty(jText(m, "nestedReplyId"), jText(m, "nestedReplyID")); rawID != "" {
		if n, ok := parseLongLoose(rawID); ok {
			nestedID = n
		}
	}
	if nestedID == 0 {
		if n := jIntOrZero(m, "nestedReplyId", "nestedReplyID"); n > 0 {
			nestedID = int64(n)
		}
	}
	isOwnerReply = isOwnerReply || nestedID > 0 || jText(m, "ownerThreadId") != "" || jText(m, "ownerThreadID") != ""
	req := CommentPostRequest{
		MixID:               mixID,
		ChildrenID:          childrenID,
		ChildrenName:        firstNonEmpty(jText(m, "ownerChildrenName"), jText(m, "childrenName"), jText(m, "children_name")),
		Content:             content,
		IsOwnerReply:        isOwnerReply,
		OwnerThreadID:       firstNonEmpty(jText(m, "ownerThreadId"), jText(m, "ownerThreadID"), jText(m, "threadId"), jText(m, "tid")),
		NestedReplyID:       nestedID,
		NestedReplyNickname: firstNonEmpty(jText(m, "nestedReplyNickname"), jText(m, "nestedNickname")),
		NestedReplyContent:  firstNonEmpty(jText(m, "nestedReplyContent"), jText(m, "nestedContent")),
		ExpectedUserID:      firstNonEmpty(jText(m, "expectedUserId"), jText(m, "userId")),
	}
	if req.OwnerThreadID == "" && isOwnerReply {
		req.OwnerThreadID = firstNonEmpty(jText(m, "tid"), jText(m, "threadId"))
	}
	if err := s.postComment(ctx, req); err != nil {
		kgFail(w, 502, err)
		return
	}
	httpx.OK200(w, map[string]any{"posted": true})
}

func playlistFromQuery(q map[string][]string) Playlist {
	get := func(key string) string {
		if v, ok := q[key]; ok && len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	m := map[string]any{}
	for _, key := range []string{"id", "listid", "specialid", "global_collection_id", "name", "pic"} {
		if v := get(key); v != "" {
			m[key] = v
		}
	}
	m["platformData"] = map[string]any{
		"listid":               get("listid"),
		"specialid":            get("specialid"),
		"global_collection_id": get("global_collection_id"),
	}
	return playlistFromMap(m)
}

func playlistFromMap(m map[string]any) Playlist {
	p := Playlist{
		ID:           firstNonEmpty(jText(m, "id"), jText(m, "playlistId"), jText(m, "playlist_id")),
		Name:         firstNonEmpty(jText(m, "name"), jText(m, "title")),
		ArtworkURL:   kugouHDArtwork(firstNonEmpty(jText(m, "artworkUrl"), jText(m, "artwork"), jText(m, "pic"))),
		TrackCount:   clampInt(int(jFirstLongOrZero(m, "trackCount", "count")), 0, 1<<30),
		CreatorName:  firstNonEmpty(jText(m, "creatorName"), jText(m, "creator")),
		PlatformData: map[string]string{},
	}
	p.Writable = bodyBool(m, "writable", "Writable")
	p.Owned = bodyBool(m, "owned", "Owned")
	p.Favorite = bodyBool(m, "favorite", "Favorite")
	if pd := objAt(m, "platformData"); pd != nil {
		for k, v := range pd {
			if s, ok := scalarText(v); ok && s != "" {
				p.PlatformData[k] = s
			}
		}
	}
	for _, key := range []string{"listid", "specialid", "global_collection_id", "account_listid"} {
		if v := strings.TrimSpace(jText(m, key)); v != "" && p.PlatformData[key] == "" {
			p.PlatformData[key] = v
		}
	}
	if p.ID == "" {
		if v := p.PlatformData["listid"]; v != "" {
			p.ID = kugouCloudPrefix + v
		} else if v := firstNonEmpty(p.PlatformData["specialid"], p.PlatformData["global_collection_id"]); v != "" {
			p.ID = v
		}
	}
	return p
}

func playlistListIDFromMap(m map[string]any) string {
	for _, key := range []string{"listid", "listId", "list_id"} {
		if v := strings.TrimSpace(jText(m, key)); v != "" {
			return v
		}
	}
	if pd := objAt(m, "platformData"); pd != nil {
		for _, key := range []string{"listid", "account_listid"} {
			if v := strings.TrimSpace(jText(pd, key)); v != "" {
				return v
			}
		}
	}
	if pl := objAt(m, "playlist"); pl != nil {
		return playlistListIDFromMap(pl)
	}
	id := firstNonEmpty(jText(m, "playlistId"), jText(m, "playlist_id"), jText(m, "id"))
	if strings.HasPrefix(id, kugouCloudPrefix) {
		return strings.TrimPrefix(id, kugouCloudPrefix)
	}
	if pd := objAt(m, "platformData"); pd != nil && strings.HasPrefix(jText(pd, "listid"), kugouCloudPrefix) {
		return strings.TrimPrefix(jText(pd, "listid"), kugouCloudPrefix)
	}
	return ""
}
