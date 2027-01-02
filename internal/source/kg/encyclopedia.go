package kg

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"ammusic/internal/httpx"
	"ammusic/internal/netease"
)

var (
	kgLrcTagRe    = regexp.MustCompile(`^\[[0-9]{1,2}:[0-9]{1,2}(?:[.:][0-9]{1,3})?\]\s*`)
	kgLrcHeaderRe = regexp.MustCompile(`^\[[a-zA-Z]+:.*\]$`)
	kgHashRe      = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)
)

func kgTemplateURL(raw string, size int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.ReplaceAll(raw, "{size}", strconv.Itoa(size))
	if strings.HasPrefix(raw, "http://") {
		raw = "https://" + strings.TrimPrefix(raw, "http://")
	}
	return raw
}

func kgHTTPJSON(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &kgHTTPError{status: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	root, ok := decodeJSONObject(body)
	if !ok {
		return nil, &kgHTTPError{status: resp.StatusCode}
	}
	return root, nil
}

type kgHTTPError struct{ status int }

func (e *kgHTTPError) Error() string { return "kugou upstream status " + strconv.Itoa(e.status) }

func (s *service) kgPlayInfo(ctx context.Context, hash string) (map[string]any, error) {
	u := "https://m.kugou.com/app/i/getSongInfo.php?cmd=playInfo&hash=" + url.QueryEscape(hash)
	return kgHTTPJSON(ctx, s.client, u, map[string]string{
		"User-Agent": "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Mobile Safari/537.36",
		"Referer":    "https://www.kugou.com/",
	})
}

func (s *service) kgAlbumInfo(ctx context.Context, albumID string) (map[string]any, error) {
	u := "https://gateway.kugou.com/api/v3/album/info?albumid=" + url.QueryEscape(albumID)
	root, err := kgHTTPJSON(ctx, s.client, u, map[string]string{
		"User-Agent": "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Mobile Safari/537.36",
		"Referer":    "https://www.kugou.com/",
		"x-router":   "mobilecdn.kugou.com",
	})
	if err != nil {
		return nil, err
	}
	if data, ok := root["data"].(map[string]any); ok {
		return data, nil
	}
	return root, nil
}

func kgAuthorsOf(info map[string]any) []map[string]any {
	var out []map[string]any
	switch t := info["authors"].(type) {
	case []any:
		for _, it := range t {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
	case map[string]any:
		out = append(out, t)
	}
	return out
}

func kgAuthorName(a map[string]any) string {
	return strings.TrimSpace(jFirstText(a, "author_name", "name", "singer_name"))
}

func kgAuthorAvatar(a map[string]any) string {
	return kgTemplateURL(jFirstText(a, "avatar", "imgUrl", "singerHead"), 240)
}

func kgLanguageOf(info map[string]any) string {
	tp, ok := info["trans_param"].(map[string]any)
	if ok {
		if v := strings.TrimSpace(jFirstText(tp, "language")); v != "" {
			return v
		}
	}
	if raw, ok := info["trans_param"].(string); ok {
		if m := regexp.MustCompile(`language=([^;}\s]+)`).FindStringSubmatch(raw); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func kgNormalizeCreditRole(raw string) string {
	role := strings.TrimSpace(raw)
	role = strings.Trim(role, "[]【】()（）")
	role = strings.ReplaceAll(role, " ", "")
	aliases := map[string]string{
		"词": "作词", "作词": "作词", "作詞": "作词",
		"曲": "作曲", "作曲": "作曲",
		"编曲": "编曲", "編曲": "编曲", "arranger": "编曲",
		"制作人": "制作人", "制作": "制作人", "producer": "制作人",
		"词曲": "词曲", "词曲创作": "词曲",
		"混音": "混音", "混音师": "混音", "mix": "混音", "mixing": "混音",
		"母带": "母带", "母带工程师": "母带", "母带处理": "母带", "mastering": "母带",
		"录音": "录音", "录音师": "录音", "recording": "录音",
		"和声": "和声", "和声编写": "和声", "和音": "和声",
		"吉他": "吉他", "吉他手": "吉他", "guitar": "吉他",
		"贝斯": "贝斯", "bass": "贝斯",
		"鼓": "鼓", "鼓手": "鼓", "drums": "鼓",
		"键盘": "键盘", "keyboard": "键盘",
		"弦乐": "弦乐", "strings": "弦乐",
		"监制": "监制", "出品": "出品", "出品人": "出品", "发行": "发行",
		"统筹": "统筹", "制作统筹": "统筹", "策划": "策划",
		"op": "OP", "OP": "OP", "sp": "SP", "SP": "SP",
		"人声编辑": "人声编辑", "音频编辑": "音频编辑", "配唱": "配唱", "配唱制作人": "配唱制作人",
	}
	if mapped, ok := aliases[role]; ok {
		return mapped
	}
	lower := strings.ToLower(role)
	if mapped, ok := aliases[lower]; ok {
		return mapped
	}
	if len([]rune(role)) > 10 {
		return ""
	}
	for _, key := range []string{
		"作词", "作曲", "编曲", "制作", "混音", "母带", "录音", "和声", "吉他", "贝斯",
		"鼓", "键盘", "弦乐", "监制", "出品", "发行", "统筹", "策划", "编辑", "配唱",
	} {
		if strings.Contains(role, key) {
			return role
		}
	}
	return ""
}

func kgSplitCreditNames(raw string) []string {
	out := make([]string, 0, 4)
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '/' || r == '、' || r == '，' || r == ',' || r == ';' || r == '；'
	}) {
		name := strings.TrimSpace(part)
		if name == "" || name == "-" || name == "—" || name == "无" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// kgParseLyricsCredits 从 LRC 头部/开头几行提取制作名单（酷狗与波点歌词格式一致）。
func kgParseLyricsCredits(lrc string) []netease.EncyclopediaCreditsRole {
	if strings.TrimSpace(lrc) == "" {
		return nil
	}
	var roles []netease.EncyclopediaCreditsRole
	roleIndex := map[string]int{}
	seenName := map[string]map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(lrc, "\r\n", "\n"), "\n")
	if len(lines) > 40 {
		lines = lines[:40]
	}
	for _, raw := range lines {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
		if line == "" {
			continue
		}
		line = kgLrcTagRe.ReplaceAllString(line, "")
		line = strings.TrimSpace(line)
		if line == "" || kgLrcHeaderRe.MatchString(line) {
			continue
		}
		idx := strings.IndexAny(line, "：:")
		if idx <= 0 || idx > 32 {
			continue
		}
		roleRaw := strings.TrimSpace(line[:idx])
		namesRaw := strings.TrimSpace(line[idx+len(string([]rune(line[idx:])[0])):])
		role := kgNormalizeCreditRole(roleRaw)
		if role == "" || namesRaw == "" {
			continue
		}
		names := kgSplitCreditNames(namesRaw)
		if len(names) == 0 {
			continue
		}
		pos, ok := roleIndex[role]
		if !ok {
			pos = len(roles)
			roleIndex[role] = pos
			roles = append(roles, netease.EncyclopediaCreditsRole{Role: role})
			seenName[role] = map[string]bool{}
		}
		for _, name := range names {
			if seenName[role][name] {
				continue
			}
			seenName[role][name] = true
			roles[pos].Names = append(roles[pos].Names, name)
		}
	}
	out := make([]netease.EncyclopediaCreditsRole, 0, len(roles))
	for _, r := range roles {
		if len(r.Names) > 0 {
			out = append(out, r)
		}
	}
	return out
}

func kgDecodeEncyclopediaID(raw string) (hash, mixSongID, albumID string) {
	parts := strings.Split(strings.TrimSpace(raw), "-")
	if len(parts) > 0 {
		hash = strings.TrimSpace(parts[0])
	}
	if len(parts) > 1 {
		mixSongID = strings.TrimSpace(parts[1])
	}
	if len(parts) > 2 {
		albumID = strings.TrimSpace(parts[2])
	}
	return
}

func kgLikesArtist(row map[string]any) string {
	switch t := row["singerinfo"].(type) {
	case string:
		if v := strings.TrimSpace(t); v != "" {
			return v
		}
	case []any:
		names := make([]string, 0, len(t))
		for _, it := range t {
			if m, ok := it.(map[string]any); ok {
				if name := strings.TrimSpace(jFirstText(m, "name", "author_name", "singer_name")); name != "" {
					names = append(names, name)
				}
			} else if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				names = append(names, strings.TrimSpace(s))
			}
		}
		if len(names) > 0 {
			return strings.Join(names, "/")
		}
	}
	return strings.TrimSpace(jFirstText(row, "author_name", "singer_name"))
}

func asSliceAny(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case nil:
		return nil
	default:
		return nil
	}
}

func kgLikesSimilar(mods []recognizeExtModule, currentHash string) []netease.EncyclopediaSimilarSong {
	var out []netease.EncyclopediaSimilarSong
	seen := map[string]bool{}
	if currentHash != "" {
		seen[strings.ToUpper(strings.TrimSpace(currentHash))] = true
	}
	for _, mod := range mods {
		if !strings.EqualFold(strings.TrimSpace(mod.Module), "likes") {
			continue
		}
		var rows []map[string]any
		if err := json.Unmarshal(mod.Data, &rows); err != nil {
			continue
		}
		for _, row := range rows {
			hash := strings.ToUpper(strings.TrimSpace(jFirstText(row, "hash", "hash_128", "hash_320", "hash_flac")))
			if len(hash) != 32 || seen[hash] {
				continue
			}
			seen[hash] = true
			mixID := kgNumericID(jFirstText(row, "mixsongid", "album_audio_id", "audio_id", "songid"))
			albumID := kgNumericID(jFirstText(row, "album_id", "albumid"))
			name := strings.TrimSpace(jFirstText(row, "songname", "name", "song_name"))
			artist := kgLikesArtist(row)
			filename := strings.TrimSpace(jFirstText(row, "filename"))
			if artist == "" && filename != "" {
				if idx := strings.Index(filename, " - "); idx > 0 {
					artist = strings.TrimSpace(filename[:idx])
					if name == "" {
						name = strings.TrimSpace(filename[idx+3:])
					}
				}
			}
			albumID2 := albumID
			if albumID2 == "" {
				if goods := asSliceAny(row["relate_goods"]); len(goods) > 0 {
					if gm, ok := goods[0].(map[string]any); ok {
						albumID2 = kgNumericID(jFirstText(gm, "album_id", "albumid"))
					}
				}
			}
			if name == "" {
				name = "未命名歌曲"
			}
			if artist == "" {
				artist = "未知艺术家"
			}
			durationMs := int64(0)
			if sec, ok := jFirstLong(row, "time_length", "timelength", "duration"); ok && sec > 0 {
				durationMs = sec * 1000
			}
			out = append(out, netease.EncyclopediaSimilarSong{
				ID:       hash + "-" + mixID + "-" + albumID2,
				Name:     name,
				Artist:   artist,
				Album:    strings.TrimSpace(jFirstText(row, "album_name", "albumname")),
				Cover:    kgTemplateURL(jFirstText(row, "sizable_cover", "album_img", "imgurl"), 480),
				Duration: durationMs,
			})
			if len(out) >= 10 {
				return out
			}
		}
	}
	return out
}

func (s *service) handleEncyclopedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, 405, "GET only")
		return
	}
	q := r.URL.Query()
	hash, mixFromID, albumFromID := kgDecodeEncyclopediaID(q.Get("id"))
	if v := strings.TrimSpace(q.Get("hash")); v != "" {
		hash = strings.ToUpper(v)
	}
	if mixFromID == "" {
		mixFromID = kgNumericID(q.Get("mixsongid"))
	}
	if albumFromID == "" {
		albumFromID = kgNumericID(q.Get("albumid"))
	}
	if !kgHashRe.MatchString(hash) {
		httpx.Fail(w, 400, "缺少有效的酷狗 hash")
		return
	}
	ctx := r.Context()
	cookie := s.creds.Cookie()

	playInfo, playErr := s.kgPlayInfo(ctx, hash)
	if playErr != nil && albumFromID == "" {
		kgFail(w, 502, playErr)
		return
	}
	if playInfo == nil {
		playInfo = map[string]any{}
	}
	name := strings.TrimSpace(jFirstText(playInfo, "songName", "song_name", "fileName"))
	if name == "" {
		name = "未知歌曲"
	}
	authorRows := kgAuthorsOf(playInfo)
	authorIDs := make([]string, 0, len(authorRows))
	artistNames := make([]string, 0, len(authorRows))
	primaryAvatar := ""
	for _, a := range authorRows {
		if id := kgNumericID(jFirstText(a, "author_id", "id", "singer_id")); id != "" {
			authorIDs = append(authorIDs, id)
		}
		if n := kgAuthorName(a); n != "" {
			artistNames = append(artistNames, n)
		}
		if primaryAvatar == "" {
			primaryAvatar = kgAuthorAvatar(a)
		}
	}
	if len(artistNames) == 0 {
		if singer := strings.TrimSpace(jFirstText(playInfo, "singerName", "author_name")); singer != "" {
			for _, part := range strings.FieldsFunc(singer, func(r rune) bool {
				return r == '/' || r == '、' || r == '&' || r == '，' || r == ','
			}) {
				if v := strings.TrimSpace(part); v != "" {
					artistNames = append(artistNames, v)
				}
			}
		}
	}
	if primaryAvatar == "" {
		primaryAvatar = kgTemplateURL(jFirstText(playInfo, "singerHead", "imgUrl"), 240)
	}
	mixSongID := mixFromID
	if mixSongID == "" {
		mixSongID = kgNumericID(jFirstText(playInfo, "album_audio_id", "audio_id", "mixsongid"))
	}
	albumID := albumFromID
	if albumID == "" {
		albumID = kgNumericID(jFirstText(playInfo, "albumid", "album_id"))
	}
	authorID := ""
	if len(authorIDs) > 0 {
		authorID = authorIDs[0]
	}
	if authorID == "" {
		authorID = kgNumericID(jFirstText(playInfo, "singerId", "author_id"))
	}

	out := netease.Encyclopedia{
		ID:          strings.TrimSpace(q.Get("id")),
		Name:        name,
		Artists:     artistNames,
		AlbumID:     albumID,
		AlbumCover:  kgTemplateURL(jFirstText(playInfo, "album_img", "imgUrl"), 480),
		PublishDate: "",
		Language:    kgLanguageOf(playInfo),
		Description: strings.TrimSpace(jFirstText(playInfo, "intro")),
	}
	if out.ID == "" {
		out.ID = hash
	}
	if sec, ok := jFirstLong(playInfo, "timeLength", "timelength"); ok && sec > 0 {
		out.DurationMs = sec * 1000
	}
	if len(out.Artists) > 0 {
		out.Artists = uniqueKGStrings(out.Artists)
	}

	var (
		wg         sync.WaitGroup
		albumInfo  map[string]any
		artistDet  ArtistDetail
		artistOK   bool
		lyr        *Lyrics
		mods       []recognizeExtModule
		modsOK     bool
		playlists  SearchResult[Playlist]
		playlistOK bool
	)
	hasArtist := authorID != ""
	hasAlbum := albumID != ""
	hasMix := mixSongID != ""
	wg.Add(5)
	go func() {
		defer wg.Done()
		if hasAlbum {
			albumInfo, _ = s.kgAlbumInfo(ctx, albumID)
		}
	}()
	go func() {
		defer wg.Done()
		if hasArtist {
			if det, err := s.getArtist(ctx, authorID); err == nil {
				artistDet, artistOK = det, true
			}
		}
	}()
	go func() {
		defer wg.Done()
		song := &Song{
			ID:       mixSongID,
			RemoteID: hash,
			PlatformData: map[string]string{
				"hash":           hash,
				"album_audio_id": mixSongID,
			},
		}
		lyr = s.fetchKugouLyrics(ctx, song)
	}()
	go func() {
		defer wg.Done()
		if hasMix && hasArtist {
			if m, err := s.recognizeMusicExt(ctx, cookie, mixSongID, "5", authorID, hash); err == nil {
				mods, modsOK = m, true
			}
		}
	}()
	go func() {
		defer wg.Done()
		if strings.TrimSpace(name) != "" {
			keyword := name
			if res, err := s.searchPlaylists(ctx, keyword, 0, 4); err == nil {
				playlists, playlistOK = res, true
			}
		}
	}()
	wg.Wait()

	if albumInfo != nil {
		if v := strings.TrimSpace(jFirstText(albumInfo, "albumname", "album_name")); v != "" {
			out.Album = v
		}
		if v := strings.TrimSpace(jFirstText(albumInfo, "publishtime", "publish_time")); v != "" {
			if len(v) >= 10 {
				out.PublishDate = v[:10]
			} else {
				out.PublishDate = v
			}
		}
		if out.AlbumCover == "" {
			out.AlbumCover = kgTemplateURL(jFirstText(albumInfo, "imgurl", "img_url"), 480)
		}
	}
	if out.Album == "" {
		out.Album = strings.TrimSpace(jFirstText(playInfo, "album_name", "albumname"))
	}
	if out.Description != "" {
		// 过长的专辑简介会撑爆百科页，截到 600 字以内。
		if rs := []rune(out.Description); len(rs) > 600 {
			out.Description = string(rs[:600]) + "…"
		}
	}

	if artistOK {
		ar := artistDet.Artist
		avatar := kgTemplateURL(ar.ArtworkURL, 720)
		if avatar == "" {
			avatar = primaryAvatar
		}
		art := &netease.EncyclopediaArtist{
			ID:     firstNonEmpty(ar.ID, authorID),
			Name:   firstNonEmpty(ar.Name, firstKG(artistNames)),
			Avatar: avatar,
			Cover:  avatar,
			Brief:  strings.TrimSpace(artistDet.Intro),
		}
		if ar.SongCount != nil && *ar.SongCount > 0 {
			art.SongCount = *ar.SongCount
		}
		if ar.AlbumCount != nil && *ar.AlbumCount > 0 {
			art.AlbumCount = *ar.AlbumCount
		}
		if art.Name != "" {
			out.Artist = art
		}
	} else if authorID != "" && len(artistNames) > 0 {
		out.Artist = &netease.EncyclopediaArtist{
			ID:     authorID,
			Name:   artistNames[0],
			Avatar: primaryAvatar,
			Cover:  primaryAvatar,
		}
	}

	if lyr != nil {
		out.Credits = kgParseLyricsCredits(lyr.OriginalLrc)
	}
	if modsOK {
		out.SimilarSongs = kgLikesSimilar(mods, hash)
	}
	if playlistOK {
		for _, p := range playlists.Items {
			if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Name) == "" {
				continue
			}
			out.RelatedPlaylists = append(out.RelatedPlaylists, netease.EncyclopediaPlaylist{
				ID:    p.ID,
				Name:  p.Name,
				Cover: p.ArtworkURL,
			})
			if len(out.RelatedPlaylists) >= 4 {
				break
			}
		}
	}
	httpx.OK0(w, out)
}

func uniqueKGStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func firstKG(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
