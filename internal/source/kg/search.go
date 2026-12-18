package kg

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

const kugouSongSearchURL = "https://songsearch.kugou.com/song_search_v2"

// requestSearchSong mirrors requestSearchSong(song_search_v2) params.
func (s *service) searchKugouSongs(ctx context.Context, keyword string, offset, pageSize int, cookie string) (SearchResult[Song], error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return SearchResult[Song]{}, errors.New("搜索关键词不能为空")
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	if offset < 0 {
		offset = 0
	}
	fields := cookieMap(cookie)
	userID := firstNonEmpty(fields["userid"], fields["UserId"], "-1")
	token := fields["token"]
	mid := firstNonEmpty(fields["kg_mid"], fields["KUGOU_API_MID"], fields["mid"])
	page := offset/pageSize + 1
	params := map[string]string{
		"keyword":          keyword,
		"page":             strconv.Itoa(page),
		"pagesize":         strconv.Itoa(pageSize),
		"userid":           userID,
		"clientver":        "2000",
		"platform":         "WebFilter",
		"tag":              "em",
		"filter":           "2",
		"iscorrection":     "1",
		"privilege_filter": "0",
		"filter_ver":       "2",
		"appid":            kugouWebAppID,
		"token":            token,
		"mid":              mid,
	}
	headers := map[string]string{
		"Referer":    "https://www.kugou.com/",
		"User-Agent": kugouWebUA,
	}
	root, err := s.kugouPublicJSON(ctx, buildURL(kugouSongSearchURL, params), headers, "酷狗音乐搜索失败")
	if err != nil {
		return SearchResult[Song]{}, err
	}
	return parseKugouSongSearchPage(root, offset, pageSize)
}

func parseKugouSongSearchPage(root map[string]any, offset, limit int) (SearchResult[Song], error) {
	data := objAt(root, "data")
	if data == nil {
		return SearchResult[Song]{}, errors.New("酷狗音乐搜索失败（data 缺失）")
	}
	listValue := data["lists"]
	rows, ok := listValue.([]any)
	if !ok {
		return SearchResult[Song]{}, errors.New("酷狗音乐搜索失败：数据格式异常")
	}
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	skip := offset % limit
	if skip > len(rows) {
		skip = len(rows)
	}
	pageRows := rows[skip:]
	items := make([]Song, 0, len(pageRows))
	for _, raw := range pageRows {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if song := parseKugouSearchSong(obj); song != nil {
			items = append(items, *song)
		}
	}
	var totalPtr *int64
	if total, ok := jLong(data, "total"); ok && total >= 0 {
		totalPtr = &total
	}
	consumed := len(pageRows)
	var nextPtr *int
	hasMore := false
	base := offset - skip
	if totalPtr != nil {
		hasMore = base+consumed < int(*totalPtr)
	} else {
		hasMore = consumed >= limit
	}
	if hasMore {
		next := (offset/limit + 1) * limit
		nextPtr = &next
	}
	if consumed > 0 && len(items) == 0 && nextPtr == nil {
		return SearchResult[Song]{}, errors.New("酷狗音乐搜索失败：无法解析歌曲")
	}
	return SearchResult[Song]{Items: items, NextOffset: nextPtr, Total: totalPtr}, nil
}

func hashField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := scalarText(m[k]); ok {
			s = strings.TrimSpace(s)
			if len(s) == 32 {
				return s
			}
		}
	}
	return ""
}

// parseKugouSearchSong mirrors SongSearchPages.parseKugouSearchSong.
func parseKugouSearchSong(item map[string]any) *Song {
	if item == nil {
		return nil
	}
	fileHash := strings.TrimSpace(jText(item, "FileHash"))
	if len(fileHash) != 32 {
		return nil
	}
	title := cleanKugouText(jFirstText(item, "SongName"))
	if title == "" {
		title = stripAudioFileExtension(cleanKugouText(jFirstText(item, "Filename", "FileName")))
	}
	if title == "" {
		return nil
	}
	artist := cleanKugouText(jFirstText(item, "SingerName"))
	if artist == "" {
		artist = "未知歌手"
	}
	album := cleanKugouText(jFirstText(item, "AlbumName"))
	if album == "" {
		album = "未知专辑"
	}
	albumID := jFirstText(item, "AlbumID")
	albumAudioID := jFirstText(item, "MixSongID", "EMixSongID", "AudioID")
	durationSec, _ := jLong(item, "Duration")
	if durationSec < 0 {
		durationSec = 0
	}
	artwork := kgArtwork(findTextIn(item, "Image"))
	platform := map[string]string{
		"hash":      fileHash,
		"file_hash": fileHash,
	}
	if h := hashField(item, "HQFileHash", "HqFileHash", "hq_hash"); h != "" {
		platform["hq_hash"] = h
	}
	if h := hashField(item, "SQFileHash", "SqFileHash", "sq_hash"); h != "" {
		platform["sq_hash"] = h
	}
	if h := hashField(item, "ResFileHash", "res_hash", "Hash_high"); h != "" {
		platform["res_hash"] = h
	}
	if albumID != "" {
		platform["album_id"] = albumID
	}
	if albumAudioID != "" {
		platform["album_audio_id"] = albumAudioID
	}
	if p := jFirstText(item, "Privilege", "privilege", "MediaPrivilege"); p != "" {
		platform["privilege"] = p
	}
	song := &Song{
		ID:           stablePlatformID("kugou:song:" + strings.ToLower(fileHash)),
		Title:        title,
		Artist:       artist,
		Album:        album,
		AlbumID:      albumID,
		DurationMs:   durationSec * 1000,
		Source:       "kugou",
		RemoteID:     fileHash,
		ArtworkURL:   artwork,
		PlatformData: platform,
	}
	return song
}

var _ = http.MethodGet
