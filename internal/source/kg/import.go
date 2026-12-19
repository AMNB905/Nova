package kg

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 酷狗分享出来的歌单链接是 `gcid_...`（短链/分享卡片里也会带），
// 和公开歌单的数字 specialid 不是一套编号。`gcid_` 本身不能直接拿去
// 调收藏歌单接口，需要先从分享页的 `window.$output` 里拿到创建者 uid，
// 再从 gcid 的编码里还原 listid，拼成 `collection_3_<uid>_<listid>_0`。
var kugouImportIDRegex = regexp.MustCompile(`(?i)gcid_[0-9a-z]+`)

// normalizeKugouPlaylistImportID 兼容传 id 或整条分享链接：
// 支持 `gcid_...`、`collection_...` 和公开歌单的数字 specialid。
func normalizeKugouPlaylistImportID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if m := kugouImportIDRegex.FindString(s); m != "" {
		return strings.ToLower(m)
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "collection_") {
		return lower
	}
	if numeric := kugouPublicPlaylistID(s); numeric != "" {
		return numeric
	}
	return ""
}

// kugouGcidCollectionID 把 gcid 还原成收藏歌单的 global_collection_id。
//
// gcid 去掉前缀后按 `z` 分段：`3z16err5az3z0d6` → `["3","16err5a","3","0d6"]`，
// 第 3 段是 36 进制的 listid（`c` → 12，`g` → 16），第 1 段是收藏类型（常见为 3）。
func kugouGcidCollectionID(gcid, uid string) string {
	raw := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(gcid)), "gcid_")
	if raw == "" || raw == strings.ToLower(strings.TrimSpace(gcid)) {
		return ""
	}
	uidNum, ok := parseLongLoose(strings.TrimSpace(uid))
	if !ok || uidNum <= 0 {
		return ""
	}
	parts := strings.Split(raw, "z")
	if len(parts) < 3 || parts[2] == "" {
		return ""
	}
	kind := parts[0]
	if kind == "" {
		kind = "3"
	}
	listID, ok := parseKugouBase36(parts[2])
	if !ok || listID <= 0 {
		return ""
	}
	return fmt.Sprintf("collection_%s_%d_%d_0", kind, uidNum, listID)
}

func parseKugouBase36(s string) (int64, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, false
	}
	var n int64
	for _, r := range s {
		var d int64
		switch {
		case r >= '0' && r <= '9':
			d = int64(r - '0')
		case r >= 'a' && r <= 'z':
			d = int64(r - 'a' + 10)
		default:
			return 0, false
		}
		if n > (1<<62)/36 {
			return 0, false
		}
		n = n*36 + d
	}
	return n, true
}

// fetchKugouShareInfo 抓酷狗分享页里的歌单元信息与预览曲目（页面最多只给前 10 首）。
// 必须用移动端 UA 走 m.kugou.com：PC 页面已改成不内嵌 $output。
func (s *service) fetchKugouShareInfo(ctx context.Context, gcid string) (map[string]any, []any, error) {
	headers := map[string]string{
		"Referer":    "https://m.kugou.com/",
		"User-Agent": kugouWebUA,
	}
	rawURL := "https://m.kugou.com/songlist/" + gcid + "/?iszlist=1"
	status, _, raw, err := s.doHTTP(ctx, http.MethodGet, rawURL, headers, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("酷狗歌单请求失败（%s）", err.Error())
	}
	if status < 200 || status >= 300 {
		return nil, nil, fmt.Errorf("酷狗歌单 HTTP %d", status)
	}
	return parseKugouSharePayload(raw)
}

func parseKugouSharePayload(raw []byte) (map[string]any, []any, error) {
	payload := kugouGcidOutputRegex.FindSubmatch(raw)
	if len(payload) < 2 {
		return nil, nil, errors.New("酷狗歌单内容不可用")
	}
	root, ok := decodeJSONObject(payload[1])
	if !ok {
		return nil, nil, errors.New("酷狗歌单内容不可用")
	}
	info := objAt(root, "info")
	listInfo := objAt(info, "listinfo")
	if listInfo == nil {
		return nil, nil, errors.New("酷狗歌单内容不可用")
	}
	return listInfo, arrAt(info, "songs"), nil
}

// fetchKugouPublicCollection 匿名分页拉取公开收藏歌单（无需登录态）。
// 接口只认签名、不认 cookie，所以传 0/空 token 即可拿到完整曲目。
func (s *service) fetchKugouPublicCollection(ctx context.Context, collectionID string) ([]Song, map[string]any, int, error) {
	collectionID = strings.TrimSpace(collectionID)
	if !strings.HasPrefix(collectionID, "collection_") {
		return nil, nil, 0, errors.New("酷狗歌单编号无效")
	}
	const pageSize = 30
	const maxPages = 120
	begin := 0
	var rows []any
	var listInfo map[string]any
	total := 0
	var prevKeys []string
	for page := 0; page < maxPages; page++ {
		now := strconv.FormatInt(time.Now().Unix(), 10)
		params := map[string]string{
			"dfid":                 "0",
			"mid":                  "0",
			"uuid":                 "-",
			"appid":                Standard.AppID,
			"clientver":            Standard.ClientVersion,
			"clienttime":           now,
			"token":                "",
			"userid":               "0",
			"area_code":            "1",
			"begin_idx":            strconv.Itoa(begin),
			"plat":                 "1",
			"type":                 "1",
			"mode":                 "1",
			"personal_switch":      "1",
			"extend_fields":        "abtags,hot_cmt,popularization",
			"pagesize":             strconv.Itoa(pageSize),
			"global_collection_id": collectionID,
		}
		params["signature"] = kugouAndroidSignature(params, "", Standard.AndroidSalt)
		rawURL := buildURL("https://gateway.kugou.com/pubsongs/v2/get_other_list_file_nofilt", params)
		headers := map[string]string{
			"User-Agent": kugouAndroidUA,
			"mid":        "0",
			"dfid":       "0",
			"clienttime": now,
		}
		root, err := s.kugouCallJSON(ctx, http.MethodGet, rawURL, headers, nil, "酷狗歌单加载失败")
		if err != nil {
			return nil, nil, 0, err
		}
		if err := checkKugouAPISuccess(root, "酷狗歌单加载失败"); err != nil {
			return nil, nil, 0, err
		}
		data := objAt(root, "data")
		if data == nil {
			return nil, nil, 0, errors.New("酷狗歌单返回格式无效")
		}
		if listInfo == nil {
			listInfo = objAt(data, "list_info")
		}
		if n, ok := jFirstLong(data, "count", "total"); ok && n > 0 {
			total = int(n)
		}
		pageRows := arrAt(data, "songs")
		if len(pageRows) == 0 {
			break
		}
		pageKeys := kugouRawPageKeys(pageRows)
		if len(prevKeys) > 0 && equalStringSlices(prevKeys, pageKeys) {
			break
		}
		rows = append(rows, pageRows...)
		begin += len(pageRows)
		prevKeys = pageKeys
		if total > 0 && begin >= total {
			break
		}
		if total == 0 && len(pageRows) < pageSize {
			break
		}
	}
	songs := make([]Song, 0, len(rows))
	for _, raw := range rows {
		if obj, ok := raw.(map[string]any); ok {
			if song := kugouSong(obj, ""); song != nil {
				songs = append(songs, *song)
			}
		}
	}
	songs = dedupeSongs(songs)
	if total <= 0 {
		total = len(rows)
	}
	return songs, listInfo, total, nil
}

func kugouImportedPlaylist(id string, listInfo map[string]any, collectionID string) Playlist {
	name := kgClean(kgCatalogText(listInfo, "name", "listname", "title"))
	cover := kgArtwork(kgCatalogText(listInfo, "pic", "cover", "imgurl"))
	creator := kgClean(kgCatalogText(listInfo, "list_create_username", "username", "nickname", "creator"))
	description := kgClean(kgCatalogText(listInfo, "intro", "description"))
	count := 0
	if n, ok := kgCatalogInt(listInfo, "count", "songcount", "track_count"); ok && n > 0 {
		count = n
	}
	platform := map[string]string{kugouPlaylistPubKey: "true"}
	if collectionID != "" {
		platform["global_collection_id"] = collectionID
	}
	if strings.HasPrefix(id, "gcid_") {
		platform["gcid"] = id
	}
	return Playlist{
		ID:           id,
		Name:         name,
		ArtworkURL:   cover,
		TrackCount:   count,
		CreatorName:  creator,
		Description:  description,
		PlatformData: platform,
	}
}

func songsFromKugouRows(rows []any) []Song {
	songs := make([]Song, 0, len(rows))
	for _, raw := range rows {
		if obj, ok := raw.(map[string]any); ok {
			if song := kugouSong(obj, ""); song != nil {
				songs = append(songs, *song)
			}
		}
	}
	return dedupeSongs(songs)
}

// importKugouPlaylist 导入用：一次拿回歌单信息 + 全部曲目，不依赖登录态。
// 数字 specialid 走公开歌单接口；gcid/collection 走收藏歌单接口，前者先解析分享页。
func (s *service) importKugouPlaylist(ctx context.Context, rawID string) (PlaylistDetail, error) {
	id := normalizeKugouPlaylistImportID(rawID)
	if id == "" {
		return PlaylistDetail{}, errors.New("缺少有效的酷狗歌单编号")
	}
	if numeric := kugouPublicPlaylistID(id); numeric != "" {
		return s.publicPlaylist(ctx, numeric)
	}
	if strings.HasPrefix(id, "collection_") {
		songs, listInfo, total, err := s.fetchKugouPublicCollection(ctx, id)
		if err != nil {
			return PlaylistDetail{}, err
		}
		playlist := kugouImportedPlaylist(id, listInfo, id)
		if total <= 0 {
			total = len(songs)
		}
		playlist.TrackCount = total
		return PlaylistDetail{Playlist: playlist, Songs: songs}, nil
	}

	listInfo, previewRows, err := s.fetchKugouShareInfo(ctx, id)
	if err != nil {
		return PlaylistDetail{}, err
	}
	uid := kgCatalogText(listInfo, "list_create_userid", "userid", "user_id")
	collectionID := kugouGcidCollectionID(id, uid)
	var songs []Song
	total := 0
	if collectionID != "" {
		fullSongs, apiInfo, apiTotal, fetchErr := s.fetchKugouPublicCollection(ctx, collectionID)
		if fetchErr == nil && len(fullSongs) > 0 {
			songs = fullSongs
			total = apiTotal
			if listInfo == nil {
				listInfo = map[string]any{}
			}
			for key, value := range apiInfo {
				if value != nil && kgCatalogText(listInfo, key) == "" {
					listInfo[key] = value
				}
			}
		}
	}
	if len(songs) == 0 {
		// 收藏接口偶发拒绝或限流时，至少把分享页上的预览曲目带回去，
		// 配合歌单标称数量，App 会明确提示「上游只返回了一部分」。
		songs = songsFromKugouRows(previewRows)
	}
	playlist := kugouImportedPlaylist(id, listInfo, collectionID)
	if total <= 0 {
		if n, ok := kgCatalogInt(listInfo, "count", "songcount", "track_count"); ok && n > 0 {
			total = n
		}
	}
	if total <= 0 {
		total = len(songs)
	}
	playlist.TrackCount = total
	return PlaylistDetail{Playlist: playlist, Songs: songs}, nil
}
