package kg

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Playlist directory helpers (pure)
// ---------------------------------------------------------------------------

type kugouPlaylistCategory int

const (
	catCreated kugouPlaylistCategory = iota
	catCollected
	catUnknown
)

type kugouPlaylistRow struct {
	item     map[string]any
	category kugouPlaylistCategory
}

// extractKugouPlaylistRows mirrors extractKugouPlaylistRows (v7 catalog shape).
func extractKugouPlaylistRows(root map[string]any) ([]kugouPlaylistRow, error) {
	data := objAt(root, "data")
	if data == nil {
		data = root
	}
	direct, hasDirect := data["info"]
	var rows []kugouPlaylistRow
	foundList := false
	appendContainer := func(container map[string]any, key string, category kugouPlaylistCategory) error {
		if container == nil {
			return nil
		}
		value, ok := container[key]
		if !ok || value == nil {
			return nil
		}
		items, ok := value.([]any)
		if !ok {
			return errors.New("酷狗歌单目录格式异常，请刷新后重试")
		}
		foundList = true
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				return errors.New("酷狗歌单目录含有无法识别的条目")
			}
			rows = append(rows, kugouPlaylistRow{item: item, category: category})
		}
		return nil
	}
	if _, isArr := direct.([]any); isArr {
		if err := appendContainer(data, "info", catCreated); err != nil {
			return nil, err
		}
	} else {
		var info map[string]any
		if !hasDirect || direct == nil {
			info = data
		} else {
			obj, ok := direct.(map[string]any)
			if !ok {
				return nil, errors.New("酷狗歌单目录格式异常")
			}
			info = obj
		}
		if err := appendContainer(info, "collect", catCollected); err != nil {
			return nil, err
		}
		if err := appendContainer(info, "love", catCreated); err != nil {
			return nil, err
		}
		if err := appendContainer(info, "self", catCreated); err != nil {
			return nil, err
		}
		if err := appendContainer(info, "list", catUnknown); err != nil {
			return nil, err
		}
		if fmt.Sprintf("%p", info) != fmt.Sprintf("%p", data) {
			if err := appendContainer(data, "list", catUnknown); err != nil {
				return nil, err
			}
		}
		if legacy := objAt(objAt(root, "plist"), "list"); legacy != nil {
			if err := appendContainer(legacy, "info", catCollected); err != nil {
				return nil, err
			}
		}
	}
	if !foundList {
		return nil, errors.New("酷狗歌单目录响应缺少列表，请刷新后重试")
	}
	return rows, nil
}

func kugouDisplayOrder[T any](rows []T) []T {
	out := make([]T, len(rows))
	for i, r := range rows {
		out[len(rows)-1-i] = r
	}
	return out
}

// orderKugouPlaylists mirrors orderKugouPlaylists: 我喜欢, 默认收藏, others reversed.
func orderKugouPlaylists(rows []Playlist) []Playlist {
	var liked, defaultCollection, others []Playlist
	for _, p := range rows {
		t, _ := parseIntLoose(p.PlatformData["is_def"])
		switch t {
		case 2:
			liked = append(liked, p)
		case 1:
			defaultCollection = append(defaultCollection, p)
		default:
			others = append(others, p)
		}
	}
	others = kugouDisplayOrder(others)
	out := make([]Playlist, 0, len(rows))
	out = append(out, liked...)
	out = append(out, defaultCollection...)
	out = append(out, others...)
	return out
}

var kugouCollectionIDRegex = regexp.MustCompile(`collection_\d+_\d+_(\d+)_\d+`)

// parseKugouCloudListID mirrors parseKugouCloudListId.
func parseKugouCloudListID(value string) string {
	id := strings.TrimSpace(value)
	if id == "" {
		return ""
	}
	allDigits := true
	for _, r := range id {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return id
	}
	if m := kugouCollectionIDRegex.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	return ""
}

func rawPrimitive(item map[string]any, key string) string {
	if item == nil {
		return ""
	}
	s, ok := scalarText(item[key])
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func nonZeroPrimitive(item map[string]any, key string) string {
	v := rawPrimitive(item, key)
	if v == "" || v == "0" {
		return ""
	}
	return v
}

// kugouAccountListID mirrors kugouAccountListId.
func kugouAccountListID(item map[string]any, category kugouPlaylistCategory) string {
	if v := nonZeroPrimitive(item, "listid"); v != "" {
		return v
	}
	if v := nonZeroPrimitive(item, "list_id"); v != "" {
		return v
	}
	wireType, hasType := parseIntLoose(rawPrimitive(item, "type"))
	if !hasType {
		wireType, hasType = parseIntLoose(rawPrimitive(item, "list_type"))
	}
	created := (hasType && wireType == 0) || (!hasType && category == catCreated)
	if created {
		return nonZeroPrimitive(item, "list_create_listid")
	}
	return ""
}

// kugouCatalogRowIdentity mirrors kugouCatalogRowIdentity.
func kugouCatalogRowIdentity(item map[string]any, category kugouPlaylistCategory) string {
	if listID := kugouAccountListID(item, category); listID != "" {
		return "list:" + listID
	}
	globalID := rawPrimitive(item, "global_collection_id")
	if globalID == "" {
		globalID = rawPrimitive(item, "global_specialid")
	}
	if globalID != "" {
		return "global:" + globalID
	}
	src := rawPrimitive(item, "source")
	if src == "2" {
		if albumID := kugouCollectedAlbumID(item); albumID != "" {
			return "album:" + albumID
		}
	}
	specialID := rawPrimitive(item, "specialid")
	if specialID == "0" {
		specialID = ""
	}
	if specialID != "" {
		return "special:" + specialID
	}
	return "raw:" + src + ":" + rawPrimitive(item, "name") + ":" + rawPrimitive(item, "list_create_listid")
}

func isKugouDeletedCatalogItem(item map[string]any) bool {
	v := rawPrimitive(item, "is_del")
	w := rawPrimitive(item, "is_drop")
	return v == "1" || w == "1"
}

func isKugouAlbumCollection(item map[string]any) bool {
	return !isKugouDeletedCatalogItem(item) && rawPrimitive(item, "source") == "2"
}

func kugouCollectedAlbumID(item map[string]any) string {
	for _, key := range []string{"musiclib_id", "album_id", "albumid", "list_create_listid"} {
		candidate := rawPrimitive(item, key)
		if n, ok := parseLongLoose(candidate); ok && n > 0 {
			return candidate
		}
	}
	return ""
}

func isKugouMyFavoritePlaylist(item map[string]any) bool {
	t, ok := parseIntLoose(rawPrimitive(item, "is_def"))
	return ok && t == 2
}

func textFieldOf(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := scalarText(item[key]); ok {
			s = strings.TrimSpace(s)
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func longFieldOf(item map[string]any, keys ...string) (int64, bool) {
	for _, key := range keys {
		if s, ok := scalarText(item[key]); ok {
			s = strings.TrimSpace(s)
			if n, ok := parseLongLoose(s); ok {
				return n, true
			}
		}
	}
	return 0, false
}

// parseKugouPlaylistRow mirrors parseKugouPlaylistRow.
func parseKugouPlaylistRow(row kugouPlaylistRow, ownerUserID string) *Playlist {
	item := row.item
	if isKugouDeletedCatalogItem(item) || isKugouAlbumCollection(item) {
		return nil
	}
	globalCollectionID := textFieldOf(item, "global_collection_id")
	accountListID := kugouAccountListID(item, row.category)
	creatorListID := textFieldOf(item, "list_create_listid")
	if creatorListID == "0" {
		creatorListID = ""
	}
	specialID := textFieldOf(item, "specialid")
	if specialID == "0" {
		specialID = ""
	}
	if specialID == "" {
		specialID = textFieldOf(item, "global_specialid")
	}
	if specialID == "" {
		specialID = globalCollectionID
	}
	name := textFieldOf(item, "name", "specialname", "listname")
	if name == "" {
		return nil
	}
	favorite := isKugouMyFavoritePlaylist(item)
	wireType, hasWireType := longFieldOf(item, "type", "list_type")
	creatorRaw := textFieldOf(item, "list_create_userid", "create_userid", "creator_userid", "user_id", "userid", "uid")
	creatorID := digitsOnly(creatorRaw)
	hasNonZero := false
	for _, r := range creatorID {
		if r != '0' {
			hasNonZero = true
			break
		}
	}
	if !hasNonZero {
		creatorID = ""
	}
	owned := false
	switch {
	case favorite:
		owned = true
	case creatorID != "":
		owned = creatorID == ownerUserID
	case hasWireType:
		owned = wireType == 0
	case row.category == catCreated:
		owned = true
	case row.category == catCollected:
		owned = false
	default:
		owned = accountListID != "" && globalCollectionID == ""
	}
	writableListID := ""
	if owned && accountListID != "" {
		writableListID = accountListID
	}
	id := ""
	if writableListID != "" {
		id = kugouCloudPrefix + writableListID
	} else if specialID != "" {
		id = specialID
	} else if accountListID != "" {
		id = kugouCloudPrefix + accountListID
	} else {
		return nil
	}
	creator := textFieldOf(item, "list_create_username", "username", "nickname", "creator_name")
	var count int64
	if n, ok := longFieldOf(item, "count", "songcount", "song_count"); ok && n > 0 {
		count = n
	}
	platform := map[string]string{}
	if writableListID != "" {
		platform["listid"] = writableListID
	}
	if accountListID != "" {
		platform["account_listid"] = accountListID
	}
	if creatorListID != "" {
		platform["list_create_listid"] = creatorListID
	}
	if specialID != "" {
		platform["specialid"] = specialID
	}
	if globalCollectionID != "" {
		platform["global_collection_id"] = globalCollectionID
	}
	if v := textFieldOf(item, "is_def"); v != "" {
		platform["is_def"] = v
	}
	if owned {
		platform["category"] = "created"
	} else {
		platform["category"] = "collected"
	}
	cover := normalizeArtwork(textFieldOf(item, "pic", "imgurl"))
	return &Playlist{
		ID:           id,
		Name:         name,
		TrackCount:   int(count),
		ArtworkURL:   cover,
		Writable:     writableListID != "",
		Owned:        owned,
		Favorite:     owned && favorite,
		CreatorName:  creator,
		PlatformData: platform,
	}
}

// ---------------------------------------------------------------------------
// Account requests
// ---------------------------------------------------------------------------

func (s *service) currentAccount() (cookie string, auth KugouAuth, err error) {
	cookie = s.creds.Cookie()
	auth, err = kugouAuth(cookie)
	if err != nil {
		return "", KugouAuth{}, errors.New("请先登录酷狗音乐")
	}
	return cookie, auth, nil
}

func (s *service) loadKugouCatalogRoot(ctx context.Context, cookie string, page int) (map[string]any, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"userid":    auth.UserID,
		"token":     auth.Token,
		"total_ver": 979,
		"type":      2,
		"page":      page,
		"pagesize":  50,
	}
	root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v7/get_all_list", "cloudlist.service.kugou.com",
		body, cookie,
		map[string]string{"plat": "1", "page": strconv.Itoa(page), "pagesize": "50"},
		nil, "酷狗收藏目录加载失败", true)
	if err != nil {
		return nil, err
	}
	return root, nil
}

// loadAllKugouCatalogPages mirrors loadAllKugouCatalogPages.
func (s *service) loadAllKugouCatalogPages(ctx context.Context, cookie string, fetch func(page int) (map[string]any, error)) ([]kugouPlaylistRow, error) {
	const pageSize = 50
	const maxPages = 60
	var collected []kugouPlaylistRow
	seen := map[string]bool{}
	for page := 1; page <= maxPages; page++ {
		root, err := fetch(page)
		if err != nil {
			return nil, err
		}
		rows, err := extractKugouPlaylistRows(root)
		if err != nil {
			return nil, err
		}
		added := 0
		for _, row := range rows {
			identity := kugouCatalogRowIdentity(row.item, row.category)
			if !seen[identity] {
				seen[identity] = true
				collected = append(collected, row)
				added++
			}
		}
		if len(rows) == 0 || added == 0 {
			break
		}
		data := objAt(root, "data")
		total := 0
		for _, key := range []string{"total", "num", "list_count"} {
			if n, ok := parseIntLoose(rawPrimitive(data, key)); ok && n > 0 {
				total = n
				break
			}
		}
		hasMore := len(rows) >= pageSize
		if total > 0 {
			hasMore = page*pageSize < total
		}
		if !hasMore {
			break
		}
	}
	return collected, nil
}

// loadKugouPlaylists mirrors loadKugouPlaylists.
func (s *service) loadKugouPlaylists(ctx context.Context) ([]Playlist, error) {
	cookie, auth, err := s.currentAccount()
	if err != nil {
		return nil, err
	}
	allRows, err := s.loadAllKugouCatalogPages(ctx, cookie, func(page int) (map[string]any, error) {
		return s.loadKugouCatalogRoot(ctx, cookie, page)
	})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var playlists []Playlist
	for _, row := range allRows {
		p := parseKugouPlaylistRow(row, auth.UserID)
		if p == nil || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		playlists = append(playlists, *p)
	}
	accountAvatar := s.inspectSession(cookie).AvatarURL
	for i := range playlists {
		p := &playlists[i]
		def, _ := parseIntLoose(p.PlatformData["is_def"])
		if def == 1 || def == 2 {
			art := p.ArtworkURL
			if v, err := s.kugouSystemPlaylistArtwork(ctx, *p, cookie, accountAvatar); err == nil && v != "" {
				art = v
			} else if accountAvatar != "" {
				art = accountAvatar
			}
			p.ArtworkURL = art
		}
	}
	return orderKugouPlaylists(playlists), nil
}

// kugouSystemPlaylistArtwork mirrors kugouSystemPlaylistArtwork.
func (s *service) kugouSystemPlaylistArtwork(ctx context.Context, playlist Playlist, cookie, accountAvatar string) (string, error) {
	fallback := accountAvatar
	if fallback == "" {
		fallback = playlist.ArtworkURL
	}
	if playlist.TrackCount <= 0 {
		return fallback, nil
	}
	listID := firstNonEmpty(playlist.PlatformData["listid"], playlist.PlatformData["account_listid"])
	if listID == "" && strings.HasPrefix(playlist.ID, kugouCloudPrefix) {
		listID = strings.TrimPrefix(playlist.ID, kugouCloudPrefix)
	}
	if listID == "" {
		return fallback, nil
	}
	auth, err := kugouAuth(cookie)
	if err != nil {
		return fallback, err
	}
	const pageSize = 50
	page := func(pageNumber int) ([]any, int64, error) {
		body := map[string]any{
			"listid":            listID,
			"userid":            auth.UserID,
			"area_code":         1,
			"show_relate_goods": 0,
			"pagesize":          pageSize,
			"allplatform":       1,
			"show_cover":        1,
			"type":              0,
			"token":             auth.Token,
			"page":              pageNumber,
		}
		root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v4/get_list_all_file", "cloudlist.service.kugou.com",
			body, cookie, nil, nil, "酷狗系统歌单封面加载失败", true)
		if err != nil {
			return nil, 0, err
		}
		data := objAt(root, "data")
		total := int64(playlist.TrackCount)
		if n, ok := jFirstLong(data, "count", "total"); ok {
			total = n
		}
		return arrAt(data, "info"), total, nil
	}
	hintedLastPage := (playlist.TrackCount + pageSize - 1) / pageSize
	if hintedLastPage < 1 {
		hintedLastPage = 1
	}
	hintedRows, total, err := page(hintedLastPage)
	if err != nil {
		return fallback, err
	}
	actualLastPage := int((total + pageSize - 1) / pageSize)
	if actualLastPage < 1 {
		actualLastPage = 1
	}
	latestRows := hintedRows
	if actualLastPage != hintedLastPage {
		latestRows, _, err = page(actualLastPage)
		if err != nil {
			return fallback, err
		}
	}
	if len(latestRows) == 0 {
		return fallback, nil
	}
	latest, ok := latestRows[len(latestRows)-1].(map[string]any)
	if !ok {
		return fallback, nil
	}
	if art := kugouTrackArtwork(latest); art != "" {
		return art, nil
	}
	return fallback, nil
}

// ---------------------------------------------------------------------------
// Playlist songs
// ---------------------------------------------------------------------------

func kugouRawPageKeys(rows []any) []string {
	out := make([]string, 0, len(rows))
	for _, el := range rows {
		obj, ok := el.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"fileid", "file_id", "hash", "Hash", "mixsongid", "MixSongID", "audio_id", "filename", "name"} {
			if s, ok := scalarText(obj[key]); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
				break
			}
		}
	}
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// shouldContinueKugouSongPagination mirrors shouldContinueKugouSongPagination.
func shouldContinueKugouSongPagination(cursorEnd, pageNum, pageSize, pageRowsSize, total int, prevKeys, curKeys []string) bool {
	if pageNum <= 0 || pageSize <= 0 || pageNum >= kugouSongMaxPages || cursorEnd >= kugouSongMaxItems || pageRowsSize <= 0 {
		return false
	}
	if len(prevKeys) > 0 && equalStringSlices(prevKeys, curKeys) {
		return false
	}
	if total > 0 {
		return cursorEnd < total
	}
	return pageRowsSize >= pageSize
}

// kugouSong mirrors PlatformAccountRepository.kugouSong.
func kugouSong(item map[string]any, fileIDListID string) *Song {
	if item == nil {
		return nil
	}
	catalog := parseKugouCatalogReferences(item)
	albumInfo := objAt(item, "albuminfo")
	hashes := kugouResourceData(item)
	hash := ""
	for _, k := range []string{"hash", "file_hash", "hq_hash", "sq_hash", "res_hash"} {
		if hashes[k] != "" {
			hash = hashes[k]
			break
		}
	}
	if hash == "" {
		return nil
	}
	filename := jFirstText(item, "name", "filename", "file_name", "songname", "song_name")
	var singerNames []string
	for _, raw := range arrAt(item, "singerinfo") {
		if obj, ok := raw.(map[string]any); ok {
			if s, ok := scalarText(obj["name"]); ok {
				singerNames = append(singerNames, s)
			}
		}
	}
	artist := strings.Join(singerNames, "/")
	if artist == "" {
		artist = jFirstText(item, "singername", "author_name")
	}
	title := jFirstText(item, "songname", "song_name")
	if title == "" {
		split := strings.SplitN(filename, " - ", 2)
		if len(split) == 2 {
			if artist == "" {
				artist = strings.TrimSpace(split[0])
			}
			title = strings.TrimSpace(split[1])
		} else {
			title = filename
		}
	}
	title = stripAudioFileExtension(title)
	albumID := jFirstText(item, "album_id", "AlbumID")
	if albumID == "" {
		albumID = jFirstText(albumInfo, "id")
	}
	albumAudioID := jFirstText(item, "mixsongid", "MixSongID", "AlbumAudioID", "album_audio_id", "audio_id", "Audioid", "EMixSongID")
	rawDuration, _ := longFieldOf(item, "timelen", "duration", "timeLength", "time_length", "time_len")
	durationMs := rawDuration * 1000
	if rawDuration > 10_000 {
		durationMs = rawDuration
	}
	artwork := kugouTrackArtwork(item)
	mediaPrivilege, hasMediaPrivilege := longFieldOf(item, "media_privilege", "MediaPrivilege", "privilege", "Privilege")
	fee, _ := longFieldOf(item, "fee", "Fee")
	explicitVipRaw := strings.ToLower(jFirstText(item, "vip_required", "vipRequired", "need_vip", "needVip", "only_vip_playable", "onlyVipPlayable"))
	explicitVip := explicitVipRaw == "1" || explicitVipRaw == "true" || explicitVipRaw == "yes" || explicitVipRaw == "vip" || explicitVipRaw == "svip"
	requiresVip := (hasMediaPrivilege && mediaPrivilege >= 8) || fee > 0 || explicitVip

	id := ""
	if n, ok := longFieldOf(item, "mixsongid", "MixSongID", "EMixSongID", "album_audio_id", "audio_id", "Audioid"); ok && n > 0 {
		id = strconv.FormatInt(n, 10)
	} else {
		id = stablePlatformID("KUGOU:" + hash)
	}
	song := &Song{
		ID:             id,
		Title:          title,
		Artist:         artist,
		DurationMs:     durationMs,
		Source:         "kugou",
		RemoteID:       hash,
		ArtworkURL:     artwork,
		CatalogArtists: catalog.Artists,
		CatalogAlbum:   catalog.Album,
		PlatformData:   map[string]string{},
	}
	if n, ok := parseLongLoose(albumID); ok && n > 0 {
		song.AlbumID = albumID
	} else if albumID != "" {
		song.AlbumID = stablePlatformID("KUGOU_ALBUM:" + albumID)
	}
	if albumName := jFirstText(item, "album_name", "AlbumName", "remark"); albumName != "" {
		song.Album = albumName
	} else if albumInfo != nil {
		song.Album = jText(albumInfo, "name")
	}
	song.ensurePlatform()
	for k, v := range hashes {
		song.PlatformData[k] = v
	}
	song.PlatformData["album_id"] = albumID
	song.PlatformData["album_audio_id"] = albumAudioID
	if fid := jFirstText(item, "fileid", "file_id"); fid != "" {
		song.PlatformData["fileid"] = fid
		if fileIDListID != "" {
			song.PlatformData["fileid_listid"] = fileIDListID
		}
	}
	if hasMediaPrivilege {
		song.PlatformData["media_privilege"] = strconv.FormatInt(mediaPrivilege, 10)
		song.PlatformData["privilege"] = strconv.FormatInt(mediaPrivilege, 10)
	}
	if requiresVip {
		song.PlatformData["requires_vip"] = "1"
	}
	return song
}

// kugouTrackArtwork mirrors kugouTrackArtwork.
func kugouTrackArtwork(item map[string]any) string {
	if item == nil {
		return ""
	}
	trans := objAt(item, "trans_param")
	albumInfo := objAt(item, "albuminfo")
	raw := jFirstText(item, "cover", "imgurl", "image", "album_img", "album_imgurl")
	if raw == "" {
		raw = jText(trans, "union_cover")
	}
	if strings.TrimSpace(raw) == "" && albumInfo != nil {
		raw = jFirstText(albumInfo, "pic", "cover", "imgurl")
	}
	return normalizeArtwork(raw)
}

type kugouFilePage struct {
	page   int
	rows   []any
	total  int64
	client bool
}

// loadKugouPlaylistSongs mirrors loadKugouPlaylistSongs. It returns a PlaylistDetail.
func (s *service) loadKugouPlaylistSongs(ctx context.Context, playlist Playlist) (*PlaylistDetail, error) {
	cookie, auth, err := s.currentAccount()
	if err != nil {
		return nil, err
	}
	var collectionRowCount *int
	var songs []Song

	if strings.HasPrefix(playlist.ID, kugouCloudPrefix) {
		listID := firstNonEmpty(playlist.PlatformData["listid"], strings.TrimPrefix(playlist.ID, kugouCloudPrefix))
		const pageSize = kugouSongPageSize
		page := func(pageNumber int) ([]any, int64, error) {
			body := map[string]any{
				"listid":            listID,
				"userid":            auth.UserID,
				"area_code":         1,
				"show_relate_goods": 1,
				"pagesize":          pageSize,
				"allplatform":       1,
				"show_cover":        1,
				"type":              0,
				"token":             auth.Token,
				"page":              pageNumber,
			}
			root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v4/get_list_all_file", "cloudlist.service.kugou.com",
				body, cookie, nil, nil, "酷狗歌单加载失败", true)
			if err != nil {
				return nil, 0, err
			}
			data := objAt(root, "data")
			total, _ := jFirstLong(data, "count", "total")
			return arrAt(data, "info"), total, nil
		}
		firstPage, total, err := page(1)
		if err != nil {
			return nil, err
		}
		allRows := append([]any{}, firstPage...)
		firstKeys := kugouRawPageKeys(firstPage)
		if shouldContinueKugouSongPagination(len(firstPage), 1, pageSize, len(firstPage), int(total), nil, firstKeys) {
			knownLastPage := 0
			if total > 0 {
				knownLastPage = clampInt(int((total+pageSize-1)/pageSize), 1, kugouSongMaxPages)
			}
			if knownLastPage > 1 {
				for p := 2; p <= knownLastPage; p++ {
					rows, _, err := page(p)
					if err != nil {
						return nil, err
					}
					allRows = append(allRows, rows...)
				}
			} else if knownLastPage == 0 {
				pageNumber := 2
				prevKeys := firstKeys
				for pageNumber <= kugouSongMaxPages {
					rows, _, err := page(pageNumber)
					if err != nil {
						return nil, err
					}
					pageKeys := kugouRawPageKeys(rows)
					if len(rows) == 0 || (len(prevKeys) > 0 && equalStringSlices(prevKeys, pageKeys)) {
						break
					}
					allRows = append(allRows, rows...)
					more := shouldContinueKugouSongPagination(pageNumber*pageSize, pageNumber, pageSize, len(rows), 0, prevKeys, pageKeys)
					prevKeys = pageKeys
					if !more {
						break
					}
					pageNumber++
				}
			}
		}
		rawListID := playlist.PlatformData["listid"]
		if rawListID == "" {
			rawListID = kugouListID(playlist.ID)
		}
		var mapped []Song
		for _, raw := range allRows {
			if obj, ok := raw.(map[string]any); ok {
				if song := kugouSong(obj, rawListID); song != nil {
					mapped = append(mapped, *song)
				}
			}
		}
		songs = kugouDisplayOrder(mapped)
	} else {
		specialID := firstNonEmpty(playlist.PlatformData["global_collection_id"], playlist.PlatformData["specialid"], playlist.ID)
		switch {
		case strings.HasPrefix(specialID, "collection_"):
			var rows []any
			const pageSize = kugouSongPageSize
			begin := 0
			pageNum := 0
			var prevKeys []string
			for {
				pageNum++
				now := strconv.FormatInt(time.Now().Unix(), 10)
				params := map[string]string{
					"dfid":                 auth.Dfid,
					"mid":                  auth.Mid,
					"uuid":                 "-",
					"appid":                auth.Edition.AppID,
					"clientver":            auth.Edition.ClientVersion,
					"clienttime":           now,
					"token":                auth.Token,
					"userid":               auth.UserID,
					"area_code":            "1",
					"begin_idx":            strconv.Itoa(begin),
					"plat":                 "1",
					"type":                 "1",
					"mode":                 "1",
					"personal_switch":      "1",
					"extend_fields":        "abtags,hot_cmt,popularization",
					"pagesize":             strconv.Itoa(pageSize),
					"global_collection_id": specialID,
				}
				params["signature"] = kugouAndroidSignature(params, "", auth.Edition.AndroidSalt)
				rawURL := buildURL("https://gateway.kugou.com/pubsongs/v2/get_other_list_file_nofilt", params)
				headers := map[string]string{
					"Cookie":     kugouRequestCookie(cookie),
					"User-Agent": kugouAndroidUA,
					"mid":        auth.Mid,
					"dfid":       auth.Dfid,
					"clienttime": now,
				}
				root, err := s.kugouCallJSON(ctx, http.MethodGet, rawURL, headers, nil, "酷狗收藏歌单加载失败")
				if err != nil {
					return nil, err
				}
				if err := checkKugouAPISuccess(root, "酷狗收藏歌单加载失败"); err != nil {
					return nil, err
				}
				data := objAt(root, "data")
				if data == nil {
					return nil, errors.New("酷狗收藏歌单返回格式无效")
				}
				pageRows, ok := data["songs"].([]any)
				if !ok {
					return nil, errors.New("酷狗收藏歌单返回格式无效")
				}
				pageKeys := kugouRawPageKeys(pageRows)
				if len(pageRows) == 0 || (len(prevKeys) > 0 && equalStringSlices(prevKeys, pageKeys)) {
					break
				}
				rows = append(rows, pageRows...)
				begin += len(pageRows)
				total, _ := jFirstLong(data, "count", "total")
				more := shouldContinueKugouSongPagination(begin, pageNum, pageSize, len(pageRows), int(total), prevKeys, pageKeys)
				prevKeys = pageKeys
				if !more {
					break
				}
			}
			count := len(rows)
			collectionRowCount = &count
			for _, raw := range rows {
				if obj, ok := raw.(map[string]any); ok {
					if song := kugouSong(obj, ""); song != nil {
						songs = append(songs, *song)
					}
				}
			}
		case strings.HasPrefix(specialID, "gcid_"):
			headers := map[string]string{
				"Cookie":     kugouRequestCookie(cookie),
				"Referer":    "https://www.kugou.com/",
				"User-Agent": kugouPCUA,
			}
			status, _, raw, err := s.doHTTP(ctx, http.MethodGet, "https://www.kugou.com/songlist/"+specialID+"/", headers, nil)
			if err != nil {
				return nil, fmt.Errorf("酷狗收藏歌单请求失败（%s）", err.Error())
			}
			if status < 200 || status >= 300 {
				return nil, fmt.Errorf("酷狗收藏歌单 HTTP %d", status)
			}
			payload := kugouGcidOutputRegex.FindSubmatch(raw)
			if len(payload) < 2 {
				return nil, errors.New("酷狗收藏歌单内容不可用")
			}
			root, ok := decodeJSONObject(payload[1])
			if !ok {
				return nil, errors.New("酷狗收藏歌单内容不可用")
			}
			for _, rawSong := range arrAt(objAt(root, "info"), "songs") {
				if obj, ok := rawSong.(map[string]any); ok {
					if song := kugouSong(obj, ""); song != nil {
						songs = append(songs, *song)
					}
				}
			}
		default:
			const pageSize = kugouSongPageSize
			var allRows []any
			var prevKeys []string
			effectivePageSize := pageSize
			for pageNumber := 1; pageNumber <= kugouSongMaxPages; pageNumber++ {
				params := map[string]string{
					"specialid": specialID,
					"page":      strconv.Itoa(pageNumber),
					"pagesize":  strconv.Itoa(pageSize),
					"version":   "9108",
					"area_code": "1",
				}
				rawURL := buildURL("https://gateway.kugou.com/api/v3/special/song", params)
				headers := map[string]string{
					"Cookie":     kugouRequestCookie(cookie),
					"Referer":    "https://www.kugou.com/",
					"x-router":   "mobilecdn.kugou.com",
					"User-Agent": kugouWebUA,
				}
				root, err := s.kugouCallJSON(ctx, http.MethodGet, rawURL, headers, nil, "酷狗收藏歌单加载失败")
				if err != nil {
					return nil, err
				}
				if st, ok := jLong(root, "status"); !ok || st != 1 {
					return nil, errors.New("酷狗收藏歌单暂时不可用，请重试")
				}
				data := objAt(root, "data")
				pageRows := arrAt(data, "info")
				pageKeys := kugouRawPageKeys(pageRows)
				if len(pageRows) == 0 || (len(prevKeys) > 0 && equalStringSlices(prevKeys, pageKeys)) {
					break
				}
				allRows = append(allRows, pageRows...)
				total, _ := jFirstLong(data, "total", "count")
				if pageNumber == 1 && total > int64(len(pageRows)) && len(pageRows) < effectivePageSize && len(pageRows) > 0 {
					effectivePageSize = len(pageRows)
				}
				more := shouldContinueKugouSongPagination(len(allRows), pageNumber, effectivePageSize, len(pageRows), int(total), prevKeys, pageKeys)
				prevKeys = pageKeys
				if !more {
					break
				}
			}
			for _, raw := range allRows {
				if obj, ok := raw.(map[string]any); ok {
					if song := kugouSong(obj, ""); song != nil {
						songs = append(songs, *song)
					}
				}
			}
		}
	}
	baseCount := len(songs)
	if collectionRowCount != nil {
		baseCount = *collectionRowCount
	}
	unavailable := baseCount - len(songs)
	if unavailable < 0 {
		unavailable = 0
	}
	detail := PlaylistDetail{Playlist: playlist, Songs: songs, Unavailable: unavailable}
	detail.TrackCount = baseCount
	detail.ensurePlatform()
	detail.PlatformData["unavailable_track_count"] = strconv.Itoa(unavailable)
	return &detail, nil
}

func (d *PlaylistDetail) ensurePlatform() {
	if d.PlatformData == nil {
		d.PlatformData = map[string]string{}
	}
}

var kugouGcidOutputRegex = regexp.MustCompile(`(?s)window\.\$output\s*=\s*(\{.*?})\s*;\s*</script>`)

func kugouListID(value string) string {
	raw := strings.TrimPrefix(value, kugouCloudPrefix)
	if parsed := parseKugouCloudListID(raw); parsed != "" {
		return parsed
	}
	return raw
}

// ---------------------------------------------------------------------------
// VIP state
// ---------------------------------------------------------------------------

func (s *service) kugouVipInfo(ctx context.Context, cookie string) map[string]any {
	auth, err := kugouAuth(cookie)
	if err == nil {
		now := strconv.FormatInt(time.Now().Unix(), 10)
		params := map[string]string{
			"dfid":       auth.Dfid,
			"mid":        auth.Mid,
			"uuid":       "-",
			"appid":      auth.Edition.AppID,
			"clientver":  auth.Edition.ClientVersion,
			"clienttime": now,
			"token":      auth.Token,
			"userid":     auth.UserID,
			"busi_type":  "concept",
		}
		params["signature"] = kugouAndroidSignature(params, "", auth.Edition.AndroidSalt)
		rawURL := buildURL("https://kugouvip.kugou.com/v1/get_union_vip", params)
		headers := map[string]string{
			"Cookie":     kugouRequestCookie(cookie),
			"User-Agent": kugouAndroidUA,
			"dfid":       auth.Dfid,
			"clienttime": now,
			"mid":        auth.Mid,
			"kg-rc":      "1",
			"kg-thash":   "5d816a0",
			"kg-rec":     "1",
			"kg-rf":      "B9EDA08A64250DEFFBCADDEE00F8F25F",
		}
		if root, err := s.kugouPublicRaw(ctx, rawURL, headers); err == nil && root != nil {
			if known, _ := kugouVipState(root, s.edition); known {
				return root
			}
		}
	}
	headers := map[string]string{
		"Cookie":     kugouRequestCookie(cookie),
		"Accept":     "*/*",
		"Referer":    "https://www.kugou.com/",
		"User-Agent": kugouPCUA,
	}
	if root, err := s.kugouPublicRaw(ctx, "https://vip.kugou.com/recharge/roleinfo", headers); err == nil && root != nil {
		return root
	}
	return nil
}

// kugouVipState mirrors kugouVipState: first = status verifiable, second = VIP.
func kugouVipState(root map[string]any, edition Edition) (bool, bool) {
	if root == nil {
		return false, false
	}
	errorCode, hasErrorCode := jFirstLong(root, "error_code")
	errno, hasErrno := jFirstLong(root, "errno")
	legacyKnown := hasErrno && errno == 0 && hasErrorCode && errorCode == 0
	status, hasStatus := jFirstLong(root, "status")
	mobileKnown := hasStatus && (status == 1 || status == 200) && (!hasErrorCode || errorCode == 0)
	if !legacyKnown && !mobileKnown {
		return false, false
	}
	vipRemains, _ := jFirstLong(root, "vipRemains")
	expiredMember, hasExpired := jFirstLong(root, "isExpiredMember")
	if !hasExpired {
		expiredMember = 1
	}
	role, _ := jFirstLong(root, "role")
	legacyVip := legacyKnown && vipRemains > 0 && expiredMember == 0 && role != 0
	if edition.StoredValue == Standard.StoredValue && mobileKnown {
		flag := jFirstText(objAt(root, "data"), "is_vip")
		if flag == "" {
			flag = jFirstText(root, "is_vip")
		}
		return flag != "", flag == "1" || flag == "true"
	}
	data := objAt(root, "data")
	if data != nil {
		if rawBusi, exists := data["busi_vip"]; exists && rawBusi != nil {
			if busiVip, ok := rawBusi.([]any); ok {
				anyActive := false
				for _, entry := range busiVip {
					obj, ok := entry.(map[string]any)
					if !ok {
						continue
					}
					if n, ok := jFirstLong(obj, "is_vip"); ok && n == 1 {
						anyActive = true
						break
					}
					if strings.EqualFold(jFirstText(obj, "is_vip"), "true") {
						anyActive = true
						break
					}
				}
				topIsVip := false
				if n, ok := jFirstLong(data, "is_vip"); ok && n == 1 {
					topIsVip = true
				}
				if n, ok := jFirstLong(root, "is_vip"); ok && n == 1 {
					topIsVip = true
				}
				return true, legacyVip || topIsVip || anyActive
			}
		}
	}
	mobileValue, _ := findMaxLongIn(root,
		"vip_type", "vipType", "viptype", "is_vip", "svip", "vip", "vip_level", "music_vip_level", "union_vip_type")
	mobileFlag := strings.ToLower(findTextIn(root, "isVip", "is_vip", "vipFlag", "vipflag"))
	return true, legacyVip || mobileValue > 0 || mobileFlag == "true" || mobileFlag == "yes"
}

// ---------------------------------------------------------------------------
// Playlist mutations
// ---------------------------------------------------------------------------

// createPlaylist mirrors kugouCreatePlaylist.
func (s *service) createPlaylist(ctx context.Context, name string) (*Playlist, error) {
	cookie, auth, err := s.currentAccount()
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("歌单名称不能为空")
	}
	body := map[string]any{
		"userid":          auth.UserID,
		"token":           auth.Token,
		"total_ver":       0,
		"name":            name,
		"type":            0,
		"source":          1,
		"is_pri":          0,
		"list_create_gid": "",
		"from_shupinmv":   0,
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	resp, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/cloudlist.service/v5/add_list", "",
		body, cookie, map[string]string{"last_time": now, "last_area": "gztx"}, nil, "酷狗歌单创建失败", false)
	if err != nil {
		return nil, err
	}
	listID, ok := findLongIn(resp, "listid", "list_id", "listId")
	if !ok || listID <= 0 {
		return nil, nil
	}
	resultName := findTextIn(resp, "name", "listname")
	if strings.TrimSpace(resultName) == "" {
		resultName = name
	}
	return &Playlist{
		ID:           kugouCloudPrefix + strconv.FormatInt(listID, 10),
		Name:         resultName,
		Writable:     true,
		Owned:        true,
		PlatformData: map[string]string{"listid": strconv.FormatInt(listID, 10)},
	}, nil
}

type kugouPlaylistCiphertext struct {
	seed        string
	encodedBody string
}

func kugouPlaylistEncrypt(plainText string) (kugouPlaylistCiphertext, error) {
	seed := randomLowerAlpha(6)
	key, iv, err := pkcs5KeyIV(seed)
	if err != nil {
		return kugouPlaylistCiphertext{}, err
	}
	encrypted, err := aesCBCEncryptPKCS7(key, iv, []byte(plainText))
	if err != nil {
		return kugouPlaylistCiphertext{}, err
	}
	return kugouPlaylistCiphertext{seed: seed, encodedBody: base64.StdEncoding.EncodeToString(encrypted)}, nil
}

func requireKugouAlbumMutationAck(root map[string]any) error {
	containers := []map[string]any{root}
	if data := objAt(root, "data"); data != nil {
		containers = append(containers, data)
	}
	var statuses []int64
	var errorsList []int64
	for _, c := range containers {
		if c == nil {
			continue
		}
		if _, has := c["status"]; has {
			if n, ok := jFirstLong(c, "status"); ok {
				statuses = append(statuses, n)
			} else {
				statuses = append(statuses, -1<<62)
			}
		}
		for _, key := range []string{"error_code", "errcode", "errorCode"} {
			if v, exists := c[key]; exists && v != nil {
				if n, ok := jFirstLong(c, key); ok {
					errorsList = append(errorsList, n)
				} else {
					errorsList = append(errorsList, -1<<62)
				}
			}
		}
	}
	if len(statuses) == 0 {
		return errors.New("酷狗未明确确认专辑收藏操作，请先重新读取状态")
	}
	for _, s := range statuses {
		if s != 1 && s != 200 {
			return errors.New("酷狗未明确确认专辑收藏操作，请先重新读取状态")
		}
	}
	for _, e := range errorsList {
		if e != 0 {
			return errors.New("酷狗未明确确认专辑收藏操作，请先重新读取状态")
		}
	}
	return nil
}

// deletePlaylist mirrors kugouDeletePlaylist.
func (s *service) deletePlaylist(ctx context.Context, playlist Playlist) error {
	if !(playlist.Owned && playlist.Writable && !playlist.Favorite) {
		return errors.New("该酷狗音乐歌单不能删除")
	}
	cookie, _, err := s.currentAccount()
	if err != nil {
		return err
	}
	listRaw := playlist.PlatformData["listid"]
	if listRaw == "" && strings.HasPrefix(playlist.ID, kugouCloudPrefix) {
		listRaw = strings.TrimPrefix(playlist.ID, kugouCloudPrefix)
	}
	listID, ok := parseLongLoose(strings.TrimSpace(listRaw))
	if !ok || listID <= 0 {
		return errors.New("酷狗音乐歌单缺少可写 listid，请刷新后重试")
	}
	return s.deleteKugouCloudList(ctx, listID, cookie, false)
}

// deleteKugouCloudList mirrors deleteKugouCloudList (AES body + RSA "p").
func (s *service) deleteKugouCloudList(ctx context.Context, listID int64, cookie string, albumCollection bool) error {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return err
	}
	plainBody, err := marshalJSONNoEscape(map[string]any{"listid": listID, "total_ver": 0, "type": 1})
	if err != nil {
		return err
	}
	encrypted, err := kugouPlaylistEncrypt(string(plainBody))
	if err != nil {
		return err
	}
	rsaPayload, err := marshalJSONNoEscape(map[string]any{"aes": encrypted.seed, "uid": auth.UserID, "token": auth.Token})
	if err != nil {
		return err
	}
	pub, err := kugouLitePublicKey()
	if err != nil {
		return err
	}
	rsaBytes, err := rsaEncryptPKCS1(rsaPayload, pub)
	if err != nil {
		return err
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"dfid":       auth.Dfid,
		"mid":        auth.Mid,
		"uuid":       "-",
		"appid":      auth.Edition.AppID,
		"clientver":  auth.Edition.ClientVersion,
		"clienttime": now,
		"token":      auth.Token,
		"userid":     auth.UserID,
		"key":        md5HexText(auth.Edition.AppID + auth.Edition.AndroidSalt + auth.Edition.ClientVersion + now),
		"last_area":  "gztx",
		"last_time":  now,
		"p":          hexUpperString(rsaBytes),
	}
	params["signature"] = kugouAndroidSignature(params, encrypted.encodedBody, auth.Edition.AndroidSalt)
	rawURL := buildURL("https://gateway.kugou.com/v2/delete_list", params)
	headers := map[string]string{
		"Cookie":       kugouRequestCookie(cookie),
		"Content-Type": "application/x-www-form-urlencoded; charset=utf-8",
		"x-router":     "cloudlist.service.kugou.com",
		"User-Agent":   kugouAndroidUA,
		"dfid":         auth.Dfid,
		"clienttime":   now,
		"mid":          auth.Mid,
		"kg-rc":        "1",
		"kg-thash":     "5d816a0",
		"kg-rec":       "1",
		"kg-rf":        "B9EDA08A64250DEFFBCADDEE00F8F25F",
	}
	status, hdr, raw, err := s.doHTTP(ctx, http.MethodPost, rawURL, headers, []byte(encrypted.encodedBody))
	if err != nil {
		return fmt.Errorf("酷狗歌单删除失败：网络请求失败（%s）", err.Error())
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("酷狗歌单删除失败（HTTP %d）", status)
	}
	if strings.TrimSpace(hdr.Get("ssa-code")) != "" {
		return errors.New("酷狗歌单删除失败：酷狗要求安全验证，请重新登录酷狗后重试")
	}
	if len(raw) == 0 {
		return errors.New("酷狗歌单删除失败：酷狗未返回结果")
	}
	digest := md5HexText(encrypted.seed)
	key := digest[:16]
	iv := digest[16:32]
	decoded, err := aesCBCDecryptPKCS7([]byte(key), []byte(iv), raw)
	if err != nil {
		return errors.New("酷狗歌单删除失败：酷狗返回格式无效")
	}
	root, ok := decodeJSONObject(accountJSONText(decoded))
	if !ok {
		return errors.New("酷狗歌单删除失败：酷狗返回格式无效")
	}
	if albumCollection {
		return requireKugouAlbumMutationAck(root)
	}
	return checkKugouAPISuccess(root, "酷狗歌单删除失败")
}

// findFileID mirrors kugouFindFileId.
func (s *service) findFileID(ctx context.Context, listID, targetHash, cookie string) (string, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return "", err
	}
	rawListID := kugouListID(listID)
	for _, r := range rawListID {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("酷狗歌单 ID 无效：%s", rawListID)
		}
	}
	page := func(pageNumber int) ([]any, int64, error) {
		body := map[string]any{
			"listid":      rawListID,
			"userid":      auth.UserID,
			"area_code":   1,
			"pagesize":    50,
			"page":        pageNumber,
			"type":        0,
			"token":       auth.Token,
			"allplatform": 1,
			"show_cover":  1,
		}
		root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v4/get_list_all_file", "cloudlist.service.kugou.com",
			body, cookie, nil, nil, "酷狗歌单回读失败", false)
		if err != nil {
			return nil, 0, err
		}
		rows := findFirstArrayIn(objAt(root, "data"), "info", "songs", "file")
		if len(rows) == 0 {
			rows = findFirstArrayIn(root, "info", "songs", "file")
		}
		total, _ := jFirstLong(objAt(root, "data"), "count", "total")
		return rows, total, nil
	}
	firstRows, total, err := page(1)
	if err != nil {
		return "", err
	}
	if total < int64(len(firstRows)) {
		total = int64(len(firstRows))
	}
	lastPage := int((total + 49) / 50)
	if lastPage < 1 {
		lastPage = 1
	}
	for pageNumber := lastPage; pageNumber >= 1; pageNumber-- {
		rows := firstRows
		if pageNumber != 1 {
			rows, _, err = page(pageNumber)
			if err != nil {
				return "", err
			}
		}
		for _, raw := range rows {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			trans := objAt(item, "trans_param")
			hashes := []string{
				jText(item, "hash"), jText(item, "filehash"), jText(item, "FileHash"),
				jText(item, "SQFileHash"), jText(item, "HQFileHash"), jText(item, "ResFileHash"),
				jText(trans, "ogg_320_hash"), jText(trans, "ogg_128_hash"),
			}
			matched := false
			for _, h := range hashes {
				if strings.EqualFold(strings.TrimSpace(h), targetHash) && strings.TrimSpace(h) != "" {
					matched = true
					break
				}
			}
			if matched {
				if fid := jFirstText(item, "fileid", "file_id", "id"); fid != "" {
					return fid, nil
				}
			}
		}
	}
	return "", nil
}

func scopedFileID(song *Song, rawListID string) string {
	if song.PlatformData["fileid_listid"] == rawListID {
		return firstNonEmpty(song.PlatformData["fileid"])
	}
	return ""
}

func kugouAdd(ctx context.Context, s *service, listID string, song Song, cookie string) (string, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return "", err
	}
	rawListID := strings.TrimSpace(listID)
	if rawListID == "" {
		return "", errors.New("酷狗歌单缺少当前账号的可写 listid，未执行添加")
	}
	for _, r := range rawListID {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("酷狗歌单 ID 无效：%s", rawListID)
		}
	}
	writeHash := firstNonEmpty(song.PlatformData["hash"], song.PlatformData["file_hash"], song.RemoteID)
	if len(writeHash) != 32 {
		return "", errors.New("酷狗歌曲缺少有效 Hash，未执行添加")
	}
	albumID, _ := parseLongLoose(strings.TrimSpace(song.PlatformData["album_id"]))
	mixSongID, _ := parseLongLoose(strings.TrimSpace(song.PlatformData["album_audio_id"]))
	resource := map[string]any{
		"number":    1,
		"name":      song.Title,
		"hash":      strings.ToLower(writeHash),
		"size":      0,
		"sort":      0,
		"timelen":   song.DurationMs,
		"bitrate":   0,
		"album_id":  albumID,
		"mixsongid": mixSongID,
	}
	body := map[string]any{
		"userid":      auth.UserID,
		"token":       auth.Token,
		"listid":      rawListID,
		"list_ver":    0,
		"type":        0,
		"slow_upload": 1,
		"scene":       "false;null",
		"data":        []any{resource},
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	resp, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/cloudlist.service/v6/add_song", "",
		body, cookie, map[string]string{"last_time": now, "last_area": "gztx"}, nil, "酷狗歌单添加失败", false)
	if err != nil {
		return "", err
	}
	return kugouResponseSummary(resp), nil
}

func kugouRemove(ctx context.Context, s *service, listID, playlistID string, song Song, cookie string) (string, string, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return "", "", err
	}
	rawListID := strings.TrimSpace(listID)
	if rawListID == "" {
		return "", "", errors.New("酷狗歌单缺少当前账号的可写 listid，未执行删除")
	}
	for _, r := range rawListID {
		if r < '0' || r > '9' {
			return "", "", fmt.Errorf("酷狗歌单 ID 无效：%s", rawListID)
		}
	}
	fileID := scopedFileID(&song, rawListID)
	if fileID == "" {
		found, err := s.findFileID(ctx, playlistID, song.RemoteID, cookie)
		if err != nil {
			return "", "", err
		}
		if found == "" {
			return "", "", errors.New("酷狗歌单中未找到该歌曲，未执行删除")
		}
		fileID = found
	}
	numericFileID, ok := parseLongLoose(fileID)
	if !ok {
		return "", "", fmt.Errorf("酷狗歌曲文件 ID 无效：%s", fileID)
	}
	body := map[string]any{
		"listid":   rawListID,
		"userid":   auth.UserID,
		"token":    auth.Token,
		"type":     0,
		"list_ver": 0,
		"data":     []any{map[string]any{"fileid": numericFileID}},
	}
	resp, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v4/delete_songs", "cloudlist.service.kugou.com",
		body, cookie, nil, nil, "酷狗歌单删除失败", false)
	if err != nil {
		return "", "", err
	}
	return fileID, kugouResponseSummary(resp), nil
}

// setLiked mirrors kugouSetLiked (adds to / removes from the is_def=2 favorite list).
func (s *service) setLiked(ctx context.Context, song Song, liked bool, cookie string) (string, error) {
	playlists, err := s.loadKugouPlaylists(ctx)
	if err != nil {
		return "", err
	}
	var favorite *Playlist
	for i := range playlists {
		if playlists[i].Favorite {
			favorite = &playlists[i]
			break
		}
	}
	if favorite == nil {
		return "", errors.New("未找到酷狗“我喜欢”歌单（is_def=2）")
	}
	if liked {
		return kugouAdd(ctx, s, favorite.PlatformData["listid"], song, cookie)
	}
	auth, err := kugouAuth(cookie)
	if err != nil {
		return "", err
	}
	rawListID := strings.TrimSpace(favorite.PlatformData["listid"])
	if rawListID == "" {
		return "", errors.New("酷狗我喜欢缺少当前账号的可写 listid，未执行删除")
	}
	for _, r := range rawListID {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("酷狗“我喜欢”歌单 ID 无效：%s", rawListID)
		}
	}
	fileID := scopedFileID(&song, rawListID)
	if fileID == "" {
		found, err := s.findFileID(ctx, favorite.ID, song.RemoteID, cookie)
		if err != nil {
			return "", err
		}
		if found == "" {
			return "", errors.New("酷狗收藏歌单中未找到该歌曲，未执行删除")
		}
		fileID = found
	}
	numericFileID, ok := parseLongLoose(fileID)
	if !ok {
		return "", fmt.Errorf("酷狗歌曲文件 ID 无效：%s", fileID)
	}
	body := map[string]any{
		"listid":   rawListID,
		"userid":   auth.UserID,
		"token":    auth.Token,
		"type":     0,
		"list_ver": 0,
		"data":     []any{map[string]any{"fileid": numericFileID}},
	}
	resp, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v4/delete_songs", "cloudlist.service.kugou.com",
		body, cookie, nil, nil, "酷狗取消喜欢失败", false)
	if err != nil {
		return "", err
	}
	return kugouResponseSummary(resp), nil
}

// ---------------------------------------------------------------------------
// Daily recommendation & concept check-in
// ---------------------------------------------------------------------------

// loadDailySongs mirrors loadKugouDailySongs.
func (s *service) loadDailySongs(ctx context.Context) ([]Song, error) {
	cookie, auth, err := s.currentAccount()
	if err != nil {
		return nil, err
	}
	body := map[string]any{"platform": "android", "userid": auth.UserID}
	root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/everyday_song_recommend", "everydayrec.service.kugou.com",
		body, cookie, nil, nil, "酷狗每日推荐加载失败", false)
	if err != nil {
		return nil, err
	}
	rows := findFirstArrayIn(root, "song_list", "songlist", "songs", "tracks", "info", "list")
	seen := map[string]bool{}
	var songs []Song
	for _, raw := range rows {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		embedded := objAt(item, "audio_info")
		if embedded == nil {
			embedded = objAt(item, "song_info")
		}
		if embedded == nil {
			embedded = objAt(item, "track_info")
		}
		songItem := item
		if embedded != nil {
			merged := make(map[string]any, len(item)+len(embedded))
			for k, v := range item {
				merged[k] = v
			}
			for k, v := range embedded {
				merged[k] = v
			}
			songItem = merged
		}
		song := kugouSong(songItem, "")
		if song == nil || strings.TrimSpace(song.Title) == "" {
			continue
		}
		key := songStableKey(song)
		if seen[key] {
			continue
		}
		seen[key] = true
		songs = append(songs, *song)
	}
	return songs, nil
}

// CheckInResult is the outcome of the daily concept benefit claim.
type CheckInResult struct {
	Confirmed bool   `json:"confirmed"`
	Already   bool   `json:"already"`
	Day       string `json:"day"`
	Message   string `json:"message"`
}

func classifyKugouDailyCheckInResponse(httpOK bool, root map[string]any) bool {
	if !httpOK || root == nil {
		return false
	}
	status, hasStatus := jFirstLong(root, "status")
	code, hasCode := jFirstLong(root, "error_code", "errcode", "err_code", "errorCode")
	if !hasCode {
		code = 0
	}
	if code == 131001 {
		return true
	}
	return hasStatus && (status == 1 || status == 200) && (code == 0 || code == 200)
}

// claimConceptBenefit mirrors claimKugouConceptBenefitIfDue for the stored Concept cookie.
func (s *service) claimConceptBenefit(ctx context.Context) (CheckInResult, error) {
	cookie := s.creds.Cookie()
	edition := s.edition
	auth, err := kugouAuth(cookie)
	if err != nil {
		return CheckInResult{}, errors.New("请先登录酷狗概念版")
	}
	day := time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
	result := CheckInResult{Day: day}
	userHash := md5HexText(auth.UserID)
	marker := userHash + ":" + day

	select {
	case s.checkInMu <- struct{}{}:
		defer func() { <-s.checkInMu }()
	case <-ctx.Done():
		return result, errors.New("酷狗每日福利领取排队超时，请稍后重试")
	}
	if s.checkInDone[marker] || s.checkInConfirmedOnDisk(day, userHash) {
		s.checkInDone[marker] = true
		result.Confirmed = true
		result.Already = true
		result.Message = "今日酷狗概念版听歌福利已领取"
		return result, nil
	}
	nowMs := time.Now().UnixMilli()
	if until, ok := s.checkInRetry[marker]; ok && until.UnixMilli() > nowMs {
		result.Message = "酷狗每日福利领取失败，请稍后重试"
		return result, errors.New(result.Message)
	}
	if edition.StoredValue != Concept.StoredValue {
		// The benefit endpoint is scoped to the Concept edition app id; fall back
		// to the concept protocol params only when the active edition is Concept.
		result.Message = "酷狗每日听歌福利仅支持概念版账号领取"
		return result, errors.New(result.Message)
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"dfid":        auth.Dfid,
		"mid":         auth.Mid,
		"uuid":        "-",
		"appid":       edition.AppID,
		"clientver":   edition.ClientVersion,
		"clienttime":  now,
		"token":       auth.Token,
		"userid":      auth.UserID,
		"source_id":   "90139",
		"receive_day": day,
	}
	params["signature"] = kugouAndroidSignature(params, "", edition.AndroidSalt)
	rawURL := buildURL("https://gateway.kugou.com/youth/v1/recharge/receive_vip_listen_song", params)
	headers := map[string]string{
		"Cookie":       kugouRequestCookie(cookie),
		"User-Agent":   kugouAndroidUA,
		"dfid":         auth.Dfid,
		"mid":          auth.Mid,
		"clienttime":   now,
		"kg-rc":        "1",
		"kg-thash":     "5d816a0",
		"kg-rec":       "1",
		"kg-rf":        "B9EDA08A64250DEFFBCADDEE00F8F25F",
		"Content-Type": "application/x-www-form-urlencoded",
	}
	status, hdr, raw, err := s.doHTTP(ctx, http.MethodPost, rawURL, headers, []byte{})
	confirmed := false
	if err == nil && status >= 200 && status < 300 && strings.TrimSpace(hdr.Get("ssa-code")) == "" {
		root, ok := decodeJSONObject(accountJSONText(raw))
		confirmed = ok && classifyKugouDailyCheckInResponse(true, root)
	}
	if confirmed {
		delete(s.checkInRetry, marker)
		s.checkInDone[marker] = true
		s.markCheckInConfirmed(day, userHash)
		result.Confirmed = true
		result.Message = "今日酷狗概念版听歌福利领取成功"
		return result, nil
	}
	s.checkInRetry[marker] = time.Now().Add(3 * time.Minute)
	result.Message = "酷狗每日福利领取失败，请稍后重试"
	return result, errors.New(result.Message)
}

// ---------------------------------------------------------------------------
// Collected albums
// ---------------------------------------------------------------------------

func collectionArtwork(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(v, "http://"):
		v = "https://" + strings.TrimPrefix(v, "http://")
	case strings.HasPrefix(v, "//"):
		v = "https:" + v
	}
	return strings.ReplaceAll(v, "{size}", "480")
}

func parseKugouCollectedAlbumsFromRows(rows []kugouPlaylistRow) []AlbumRef {
	var albums []AlbumRef
	for _, row := range rows {
		if !isKugouAlbumCollection(row.item) {
			continue
		}
		item := row.item
		id := kugouCollectedAlbumID(item)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(textFieldOf(item, "name", "album_name", "listname"))
		if name == "" {
			continue
		}
		var artists []ArtistRef
		for _, raw := range arrAt(item, "authors") {
			author, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			aid := strings.TrimSpace(jText(author, "author_id"))
			if n, ok := parseLongLoose(aid); !ok || n <= 0 {
				continue
			}
			artists = append(artists, ArtistRef{ID: aid, Name: jText(author, "author_name")})
		}
		names := make([]string, 0, len(artists))
		for _, a := range artists {
			names = append(names, a.Name)
		}
		artistText := strings.Join(names, " / ")
		if artistText == "" {
			artistText = strings.TrimSpace(textFieldOf(item, "list_create_username", "author_name", "singername"))
		}
		var songCount *int
		if n, ok := parseIntLoose(textFieldOf(item, "count", "songcount", "song_count")); ok && n >= 0 {
			v := n
			songCount = &v
		}
		albums = append(albums, AlbumRef{
			ID:         id,
			Name:       name,
			ArtistName: artistText,
			ArtworkURL: collectionArtwork(textFieldOf(item, "pic", "imgurl")),
			SongCount:  songCount,
			Artists:    artists,
		})
	}
	return dedupeAlbums(albums)
}

func (s *service) requireKugouAlbumCatalogShape(root map[string]any) error {
	data := objAt(root, "data")
	if data == nil {
		data = root
	}
	info := objAt(data, "info")
	if info == nil {
		info = data
	}
	containers := []map[string]any{info, data}
	recognised := false
	for _, c := range containers {
		for _, key := range []string{"info", "collect", "love", "self", "list"} {
			if _, ok := c[key].([]any); ok {
				recognised = true
			}
		}
	}
	if !recognised {
		return errors.New("酷狗专辑目录响应不完整，暂时无法确认收藏状态")
	}
	for _, c := range containers {
		for _, key := range []string{"info", "collect", "love", "self", "list"} {
			if arr, ok := c[key].([]any); ok {
				for _, entry := range arr {
					if _, ok := entry.(map[string]any); !ok {
						return errors.New("酷狗专辑目录存在无法识别的条目，暂时无法确认收藏状态")
					}
				}
			}
		}
	}
	if _, err := extractKugouPlaylistRows(root); err != nil {
		return err
	}
	return nil
}

// loadCollectedAlbums mirrors the KUGOU collected-albums listing.
func (s *service) loadCollectedAlbums(ctx context.Context) ([]AlbumRef, error) {
	cookie, _, err := s.currentAccount()
	if err != nil {
		return nil, err
	}
	allRows, err := s.loadAllKugouCatalogPages(ctx, cookie, func(page int) (map[string]any, error) {
		root, err := s.loadKugouCatalogRoot(ctx, cookie, page)
		if err != nil {
			return nil, err
		}
		if err := s.requireKugouAlbumCatalogShape(root); err != nil {
			return nil, err
		}
		return root, nil
	})
	if err != nil {
		return nil, err
	}
	return kugouDisplayOrder(parseKugouCollectedAlbumsFromRows(allRows)), nil
}

// setAlbumCollected mirrors the KUGOU branch of setAlbumCollected.
func (s *service) setAlbumCollected(ctx context.Context, albumID string, desired bool, cookie string) error {
	validID := kgNumericID(albumID)
	if validID == "" {
		return errors.New("酷狗专辑标识无效")
	}
	auth, err := kugouAuth(cookie)
	if err != nil {
		return err
	}
	if desired {
		body := map[string]any{
			"data":   []any{map[string]any{"album_id": validID}},
			"is_buy": 0,
			"fields": "album_id,album_name,authors,author_name",
		}
		metadata, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/kmr/v2/albums", "openapi.kugou.com",
			body, cookie, nil, map[string]string{"kg-tid": "255"}, "酷狗专辑资料读取失败", false)
		if err != nil {
			return err
		}
		rawData := metadata["data"]
		var candidates []map[string]any
		if arr, ok := rawData.([]any); ok {
			for _, raw := range arr {
				if obj, ok := raw.(map[string]any); ok {
					candidates = append(candidates, obj)
				}
			}
		} else if data, ok := rawData.(map[string]any); ok {
			rows := arrAt(data, "albums")
			if rows == nil {
				rows = arrAt(data, "list")
			}
			if rows == nil {
				rows = arrAt(data, "info")
			}
			if rows != nil {
				for _, raw := range rows {
					if obj, ok := raw.(map[string]any); ok {
						candidates = append(candidates, obj)
					}
				}
			} else if albumObj := objAt(data, "album"); albumObj != nil {
				candidates = append(candidates, albumObj)
			} else {
				candidates = append(candidates, data)
			}
		}
		var target map[string]any
		for _, c := range candidates {
			if jFirstText(c, "album_id", "AlbumID", "albumId") == validID {
				if target != nil {
					target = nil
					break
				}
				target = c
			}
		}
		if target == nil {
			return errors.New("酷狗未返回匹配的专辑资料，未提交收藏")
		}
		var firstAuthor map[string]any
		if authors := arrAt(target, "authors"); len(authors) > 0 {
			if obj, ok := authors[0].(map[string]any); ok {
				if base := objAt(obj, "base"); base != nil {
					firstAuthor = base
				} else {
					firstAuthor = obj
				}
			}
		}
		creator := int64(0)
		if raw := jFirstText(target, "list_create_userid", "create_userid", "author_id", "authorId", "userid"); raw != "" {
			if n, ok := parseLongLoose(raw); ok && n > 0 {
				creator = n
			}
		}
		if creator == 0 && firstAuthor != nil {
			if raw := jFirstText(firstAuthor, "author_id", "authorId", "id"); raw != "" {
				if n, ok := parseLongLoose(raw); ok && n > 0 {
					creator = n
				}
			}
		}
		if creator == 0 {
			return errors.New("酷狗专辑缺少平台收藏所需的作者标识，未提交收藏")
		}
		name := jFirstText(target, "name", "album_name", "AlbumName")
		if name == "" {
			return errors.New("酷狗专辑资料不完整，未提交收藏")
		}
		addBody := map[string]any{
			"userid":             auth.UserID,
			"token":              auth.Token,
			"total_ver":          0,
			"name":               name,
			"type":               1,
			"source":             2,
			"is_pri":             0,
			"list_create_userid": strconv.FormatInt(creator, 10),
			"list_create_listid": validID,
			"list_create_gid":    "",
			"from_shupinmv":      0,
		}
		response, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/cloudlist.service/v5/add_list", "",
			addBody, cookie, nil, nil, "酷狗专辑收藏未确认", false)
		if err != nil {
			return err
		}
		if err := requireKugouAlbumMutationAck(response); err != nil {
			return err
		}
		if n, ok := findLongIn(response, "listid", "list_id", "listId"); !ok || n <= 0 {
			return errors.New("酷狗未返回明确的专辑收藏确认，请先重新读取状态")
		}
		return nil
	}
	allRows, err := s.loadAllKugouCatalogPages(ctx, cookie, func(page int) (map[string]any, error) {
		root, err := s.loadKugouCatalogRoot(ctx, cookie, page)
		if err != nil {
			return nil, err
		}
		if err := s.requireKugouAlbumCatalogShape(root); err != nil {
			return nil, err
		}
		return root, nil
	})
	if err != nil {
		return err
	}
	var found []map[string]any
	for _, row := range allRows {
		if isKugouAlbumCollection(row.item) && kugouCollectedAlbumID(row.item) == validID {
			found = append(found, row.item)
		}
	}
	if len(found) > 1 {
		return errors.New("酷狗目录返回重复专辑，请先重新读取状态")
	}
	if len(found) == 1 {
		listID, ok := jFirstLong(found[0], "listid", "list_id")
		if !ok || listID <= 0 {
			return errors.New("酷狗专辑收藏缺少云端目录标识，未提交取消")
		}
		return s.deleteKugouCloudList(ctx, listID, cookie, true)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Followed artists
// ---------------------------------------------------------------------------

// loadFollowedArtists mirrors the KUGOU artists branch of loadAccountCollection.
func (s *service) loadFollowedArtists(ctx context.Context) ([]ArtistRef, error) {
	cookie, auth, err := s.currentAccount()
	if err != nil {
		return nil, err
	}
	pub, err := editionDevicePublicKey(auth.Edition)
	if err != nil {
		return nil, err
	}
	plain, err := marshalJSONNoEscape(map[string]any{"clienttime": time.Now().Unix(), "token": auth.Token})
	if err != nil {
		return nil, err
	}
	encrypted, err := rsaEncryptNoPaddingHex(plain, pub)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"merge":          2,
		"need_iden_type": 1,
		"ext_params":     "k_pic,jumptype,singerid,score",
		"userid":         auth.UserID,
		"type":           0,
		"id_type":        0,
		"p":              encrypted,
	}
	root, err := s.kugouAndroidPost(ctx, "https://gateway.kugou.com/v4/follow_list", "relationuser.kugou.com",
		body, cookie, map[string]string{"plat": "1"}, nil, "酷狗关注歌手读取失败", true)
	if err != nil {
		return nil, err
	}
	return parseKugouFollowedArtists(root)
}

// parseKugouFollowedArtists mirrors parseKugouFollowedArtists.
func parseKugouFollowedArtists(root map[string]any) ([]ArtistRef, error) {
	var rows []map[string]any
	if arr, ok := root["data"].([]any); ok {
		for _, raw := range arr {
			if obj, ok := raw.(map[string]any); ok {
				rows = append(rows, obj)
			}
		}
	} else if data := objAt(root, "data"); data != nil {
		hasArray := false
		for _, key := range []string{"lists", "list", "info"} {
			if _, ok := data[key].([]any); ok {
				hasArray = true
				break
			}
		}
		if !hasArray {
			return nil, errors.New("酷狗关注目录响应不完整")
		}
		for _, key := range []string{"lists", "list", "info"} {
			for _, raw := range arrAt(data, key) {
				if obj, ok := raw.(map[string]any); ok {
					rows = append(rows, obj)
				}
			}
		}
	} else {
		return nil, errors.New("酷狗关注目录响应不完整")
	}
	var artists []ArtistRef
	for _, row := range rows {
		extra := objAt(row, "ext_params")
		if extra == nil {
			extra = objAt(row, "ext")
		}
		if extra == nil {
			extra = row
		}
		id := jText(row, "singerid")
		if strings.TrimSpace(id) == "" {
			id = jText(row, "singer_id")
		}
		if strings.TrimSpace(id) == "" {
			id = firstNonEmpty(jText(extra, "singerid"), jText(extra, "singer_id"))
		}
		id = strings.TrimSpace(id)
		if n, ok := parseLongLoose(id); !ok || n <= 0 {
			continue
		}
		name := jText(row, "singername")
		if strings.TrimSpace(name) == "" {
			name = jText(row, "nickname")
		}
		if strings.TrimSpace(name) == "" {
			name = jText(row, "name")
		}
		pic := firstNonEmpty(jText(row, "pic"), jText(row, "imgurl"), jText(row, "avatar"), jText(row, "k_pic"))
		if strings.TrimSpace(pic) == "" {
			pic = jText(extra, "k_pic")
		}
		pic = strings.TrimSpace(strings.ReplaceAll(pic, "{size}", "480"))
		if pic != "" {
			pic = upgradeHTTPS(pic)
		}
		artists = append(artists, ArtistRef{ID: id, Name: name, ArtworkURL: pic})
	}
	return dedupeArtists(artists), nil
}

// setArtistFollowed mirrors the KUGOU branch of setArtistCollected.
func (s *service) setArtistFollowed(ctx context.Context, singerID string, desired bool, cookie string) error {
	singerNum, ok := parseLongLoose(strings.TrimSpace(singerID))
	if !ok || singerNum <= 0 {
		return errors.New("酷狗歌手标识无效")
	}
	singerIDStr := strconv.FormatInt(singerNum, 10)
	auth, err := kugouAuth(cookie)
	if err != nil {
		return err
	}
	userIDNum, ok := parseLongLoose(auth.UserID)
	if !ok || userIDNum <= 0 {
		return errors.New("酷狗账号标识无效")
	}
	nowSec := time.Now().Unix()
	tempKey := randomFromAlphabet("0123456789abcdef", 16)
	aesKeyStr := md5HexText(tempKey)
	ivStr := aesKeyStr[16:32]
	encryptedPlain, err := marshalJSONNoEscape(map[string]any{"singerid": singerIDStr, "token": auth.Token})
	if err != nil {
		return err
	}
	paramsCipher, err := aesCBCEncryptPKCS7([]byte(aesKeyStr), []byte(ivStr), encryptedPlain)
	if err != nil {
		return err
	}
	paramsHex := hexLower(paramsCipher)
	rsaPlain, err := marshalJSONNoEscape(map[string]any{"clienttime": nowSec, "key": tempKey})
	if err != nil {
		return err
	}
	pub, err := editionDevicePublicKey(auth.Edition)
	if err != nil {
		return err
	}
	pBytes, err := rsaEncryptPKCS1(rsaPlain, pub)
	if err != nil {
		return err
	}
	body := map[string]any{
		"plat":     0,
		"userid":   userIDNum,
		"singerid": singerNum,
		"source":   7,
		"p":        hexLower(pBytes),
		"params":   paramsHex,
	}
	endpoint := "https://gateway.kugou.com/followservice/v3/unfollow_singer"
	extraParams := map[string]string{}
	if desired {
		endpoint = "https://gateway.kugou.com/followservice/v3/follow_singer"
		extraParams["clienttime"] = strconv.FormatInt(nowSec, 10)
	}
	response, err := s.kugouAndroidPost(ctx, endpoint, "", body, cookie, extraParams, nil, "酷狗歌手关注操作未确认", false)
	if err != nil {
		return err
	}
	return requireKugouAlbumMutationAck(response)
}

// refreshSession mirrors refreshKugouSession + inspectSession.
func (s *service) refreshSession(ctx context.Context) Session {
	cookie := s.creds.Cookie()
	sess := s.inspectSession(cookie)
	if !sess.LoggedIn {
		return sess
	}
	root := s.kugouVipInfo(ctx, cookie)
	known, isVip := kugouVipState(root, s.edition)
	if isVip {
		sess.VIPType = 1
	} else {
		sess.VIPType = 0
	}
	sess.VIPKnown = known
	return sess
}

// inspectSession mirrors inspectSession(KUGOU).
func (s *service) inspectSession(cookie string) Session {
	edition := s.edition
	mapValues := cookieMap(cookie)
	auth, err := kugouIdentity(mapValues, true)
	if err != nil {
		return Session{LoggedIn: false, Edition: edition.StoredValue, Message: err.Error()}
	}
	nickname := ""
	for _, key := range []string{"nickname", "username", "nick", "user_name"} {
		if v := mapValues[key]; strings.TrimSpace(v) != "" {
			nickname = decodeKugouCookieValue(v)
			break
		}
	}
	avatar := ""
	for _, key := range []string{"pic", "avatar", "avatarUrl", "headpic", "user_pic"} {
		if v := mapValues[key]; strings.TrimSpace(v) != "" {
			avatar = normalizeArtwork(decodeKugouCookieValue(v))
			break
		}
	}
	vipType := 0
	vipKnown := false
	for _, key := range []string{"vip_type", "vipType", "viptype", "role"} {
		if v := mapValues[key]; strings.TrimSpace(v) != "" {
			if n, ok := parseIntLoose(v); ok {
				vipType = n
				vipKnown = true
				break
			}
		}
	}
	return Session{
		LoggedIn:  true,
		UserID:    auth.UserID,
		Nickname:  nickname,
		AvatarURL: avatar,
		Edition:   edition.StoredValue,
		VIPType:   vipType,
		VIPKnown:  vipKnown,
	}
}

var _ = url.QueryEscape
var _ = hex.EncodeToString

// searchKugouCatalogAlbums mirrors searchKugouCatalogAlbums (requires login).
func (s *service) searchKugouCatalogAlbums(ctx context.Context, keyword string, offset, limit int, cookie string) (map[string]any, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, errors.New("请先登录酷狗音乐后搜索专辑")
	}
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, errors.New("搜索关键词不能为空")
	}
	size := clampInt(limit, 1, 100)
	if size <= 0 {
		size = 20
	}
	page := offset/size + 1
	now := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"dfid":         auth.Dfid,
		"mid":          auth.Mid,
		"uuid":         "-",
		"appid":        auth.Edition.AppID,
		"clientver":    auth.Edition.ClientVersion,
		"clienttime":   now,
		"token":        auth.Token,
		"userid":       auth.UserID,
		"keyword":      keyword,
		"page":         strconv.Itoa(page),
		"pagesize":     strconv.Itoa(size),
		"platform":     "AndroidFilter",
		"iscorrection": "1",
		"category":     "1",
		"sorttype":     "0",
		"searchsong":   "0",
	}
	params["signature"] = kugouAndroidSignature(params, "", auth.Edition.AndroidSalt)
	rawURL := buildURL("https://gateway.kugou.com/v1/search/album", params)
	headers := map[string]string{
		"Cookie":     kugouRequestCookie(cookie),
		"User-Agent": kugouAndroidUA,
		"x-router":   "complexsearch.kugou.com",
		"dfid":       auth.Dfid,
		"mid":        auth.Mid,
		"clienttime": now,
		"kg-rc":      "1",
	}
	root, err := s.kugouCallJSON(ctx, http.MethodGet, rawURL, headers, nil, "酷狗专辑搜索暂不可用，请确认登录状态后重试")
	if err != nil {
		return nil, err
	}
	if err := checkKugouAPISuccess(root, "酷狗专辑搜索暂不可用，请确认登录状态后重试"); err != nil {
		return nil, err
	}
	return root, nil
}
