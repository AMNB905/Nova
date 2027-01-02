package bd

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"ammusic/internal/netease"
)

var (
	bdLrcTagRe    = regexp.MustCompile(`^\[[0-9]{1,2}:[0-9]{1,2}(?:[.:][0-9]{1,3})?\]\s*`)
	bdLrcHeaderRe = regexp.MustCompile(`^\[[a-zA-Z]+:.*\]$`)
)

func bdSplitNames(raw string) []string {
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

func bdNormalizeCreditRole(raw string) string {
	role := strings.TrimSpace(raw)
	role = strings.Trim(role, "[]【】()（）")
	role = strings.ReplaceAll(role, " ", "")
	aliases := map[string]string{
		"词": "作词", "作词": "作词", "作詞": "作词",
		"曲": "作曲", "作曲": "作曲",
		"编曲": "编曲", "編曲": "编曲",
		"制作人": "制作人", "制作": "制作人",
		"词曲": "词曲",
		"混音": "混音", "混音师": "混音",
		"母带": "母带", "母带工程师": "母带", "母带处理": "母带",
		"录音": "录音", "录音师": "录音",
		"和声": "和声", "和声编写": "和声", "和音": "和声",
		"吉他": "吉他", "吉他手": "吉他",
		"贝斯": "贝斯", "鼓": "鼓", "鼓手": "鼓",
		"键盘": "键盘", "弦乐": "弦乐",
		"监制": "监制", "出品": "出品", "发行": "发行",
		"统筹": "统筹", "制作统筹": "统筹", "策划": "策划",
		"OP": "OP", "SP": "SP", "op": "OP", "sp": "SP",
		"人声编辑": "人声编辑", "音频编辑": "音频编辑", "配唱": "配唱", "配唱制作人": "配唱制作人",
	}
	if mapped, ok := aliases[role]; ok {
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

// bdParseLyricsCredits 从波点/酷我 LRC 开头的制作名单行解析角色。
func bdParseLyricsCredits(lrc string) []netease.EncyclopediaCreditsRole {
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
		line = bdLrcTagRe.ReplaceAllString(line, "")
		line = strings.TrimSpace(line)
		if line == "" || bdLrcHeaderRe.MatchString(line) {
			continue
		}
		idx := strings.IndexAny(line, "：:")
		if idx <= 0 || idx > 32 {
			continue
		}
		roleRaw := strings.TrimSpace(line[:idx])
		colonBytes := len(string([]rune(line[idx:])[0]))
		namesRaw := strings.TrimSpace(line[idx+colonBytes:])
		role := bdNormalizeCreditRole(roleRaw)
		if role == "" || namesRaw == "" {
			continue
		}
		names := bdSplitNames(namesRaw)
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

func bdLanguageLabel(raw string) string {
	raw = strings.TrimSpace(raw)
	switch raw {
	case "普通话", "国语", "华语":
		return "国语"
	case "粤语", "广东话":
		return "粤语"
	case "英语", "英文":
		return "英语"
	case "日语", "日文":
		return "日语"
	case "韩语", "韩文":
		return "韩语"
	}
	return raw
}

func bdFilterCategories(items []obj) (genres, tags []string) {
	styleSet := map[string]bool{
		"流行": true, "摇滚": true, "民谣": true, "电子": true, "说唱": true, "嘻哈": true,
		"古风": true, "国风": true, "古典": true, "爵士": true, "R&B": true, "轻音乐": true,
		"纯音乐": true, "乡村": true, "金属": true, "舞曲": true, "朋克": true, "蓝调": true,
		"雷鬼": true, "二次元": true, "影视原声": true, "原声": true,
	}
	seenG := map[string]bool{}
	seenT := map[string]bool{}
	for _, it := range items {
		name := strings.TrimSpace(jText(it, "name", "tagName"))
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		// 过滤运营/渠道标签，它们对用户没有阅读价值。
		if strings.Contains(name, "准入") || strings.Contains(name, "更换专辑") ||
			strings.Contains(lower, "top") || strings.Contains(name, "测试") ||
			strings.Contains(name, "渠道") || strings.Contains(name, "池") {
			continue
		}
		if styleSet[name] && !seenG[name] {
			seenG[name] = true
			genres = append(genres, name)
		}
		if !seenT[name] {
			seenT[name] = true
			tags = append(tags, name)
		}
	}
	return
}

func bdEncyclopediaDurationMs(raw int64) int64 {
	if raw <= 0 {
		return 0
	}
	if raw < 10000 {
		return raw * 1000
	}
	return raw
}

func (s *service) encyclopedia(ctx context.Context, creds *Credentials, musicID string) (netease.Encyclopedia, error) {
	info, err := s.winAPI(ctx, http.MethodGet, "service/music/info", [][2]string{{"musicId", musicID}}, nil, creds, "", nil)
	if err != nil {
		return netease.Encyclopedia{}, err
	}
	out := netease.Encyclopedia{ID: musicID}
	out.Name = strings.TrimSpace(jText(info, "name", "songName"))
	out.Album = strings.TrimSpace(jText(info, "album"))
	out.AlbumID = strings.TrimSpace(asString(info["albumId"]))
	out.AlbumCover = bdArtworkURL(jText(info, "albumPic", "albumPic120"))
	out.DurationMs = bdEncyclopediaDurationMs(jIntVal(info, "duration"))
	out.PublishDate = strings.TrimSpace(jText(info, "releaseDate"))
	out.Language = bdLanguageLabel(jText(info, "language"))

	artists := make([]string, 0, 4)
	artistID := strings.TrimSpace(asString(info["artistId"]))
	primaryPic := bdArtworkURL(jText(info, "artistPic"))
	primaryName := strings.TrimSpace(jText(info, "artist"))
	for _, raw := range jArray(info, "artists") {
		id := strings.TrimSpace(asString(raw["id"]))
		name := strings.TrimSpace(jText(raw, "name"))
		pic := bdArtworkURL(jText(raw, "pic"))
		if artistID == "" && id != "" {
			artistID = id
		}
		if primaryPic == "" && pic != "" {
			primaryPic = pic
		}
		if name == "" {
			continue
		}
		if primaryName == "" {
			primaryName = name
		}
		found := false
		for _, existing := range artists {
			if existing == name {
				found = true
				break
			}
		}
		if !found {
			artists = append(artists, name)
		}
	}
	if len(artists) == 0 && primaryName != "" {
		for _, part := range strings.FieldsFunc(primaryName, func(r rune) bool {
			return r == '/' || r == '、' || r == '&' || r == '，' || r == ','
		}) {
			if v := strings.TrimSpace(part); v != "" {
				artists = append(artists, v)
			}
		}
	}
	out.Artists = artists
	out.Genres, out.Tags = bdFilterCategories(jArray(info, "categorys", "categories"))

	var (
		wg        sync.WaitGroup
		lyr       *Lyrics
		artistDet *ArtistDetail
		albumDet  *AlbumRef
		playlists []Playlist
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		idNum, err := strconv.ParseFloat(strings.TrimSpace(musicID), 64)
		if err != nil || idNum <= 0 {
			return
		}
		bp := newParser(s, creds)
		if res, err := bp.lyrics(ctx, idNum, out.Name, primaryName); err == nil {
			lyr = res
		}
	}()
	go func() {
		defer wg.Done()
		if artistID == "" {
			return
		}
		if det, err := s.getArtistWin(ctx, creds, artistID); err == nil {
			artistDet = det
		}
	}()
	go func() {
		defer wg.Done()
		if out.AlbumID == "" {
			return
		}
		if al, _, err := s.getAlbumWin(ctx, creds, out.AlbumID); err == nil {
			albumDet = al
		}
	}()
	go func() {
		defer wg.Done()
		keyword := strings.TrimSpace(out.Name)
		if keyword == "" {
			return
		}
		if primaryName != "" {
			keyword += " " + primaryName
		}
		if res, _, err := s.searchPlaylistsWin(ctx, creds, keyword, 1, 4); err == nil {
			playlists = res
		}
	}()
	wg.Wait()

	if albumDet != nil {
		if out.Album == "" {
			out.Album = strings.TrimSpace(albumDet.Name)
		}
		if out.AlbumCover == "" {
			out.AlbumCover = bdArtworkURL(albumDet.ArtworkURL)
		}
		if out.PublishDate == "" {
			out.PublishDate = strings.TrimSpace(albumDet.ReleaseDate)
		}
	}
	if lyr != nil {
		lrc := lyr.OriginalLrc
		if lrc == "" {
			lrc = lyr.LRC
		}
		out.Credits = bdParseLyricsCredits(lrc)
	}
	if artistDet != nil {
		ar := artistDet.Artist
		avatar := bdArtworkURL(ar.ArtworkURL)
		if avatar == "" {
			avatar = primaryPic
		}
		encArtist := &netease.EncyclopediaArtist{
			ID:     firstNonEmpty(ar.ID, artistID),
			Name:   firstNonEmpty(ar.Name, primaryName),
			Avatar: avatar,
			Cover:  avatar,
			Brief:  strings.TrimSpace(artistDet.Intro),
		}
		if ar.SongCount != nil && *ar.SongCount > 0 {
			encArtist.SongCount = *ar.SongCount
		}
		if ar.AlbumCount != nil && *ar.AlbumCount > 0 {
			encArtist.AlbumCount = *ar.AlbumCount
		}
		if encArtist.Name != "" {
			out.Artist = encArtist
		}
	} else if artistID != "" && primaryName != "" {
		out.Artist = &netease.EncyclopediaArtist{
			ID:     artistID,
			Name:   primaryName,
			Avatar: primaryPic,
			Cover:  primaryPic,
		}
	}
	for _, p := range playlists {
		if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Name) == "" {
			continue
		}
		switch p.SourceType {
		case BDPlaylistOwn, BDPlaylistOthers, 13:
		default:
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
	return out, nil
}
