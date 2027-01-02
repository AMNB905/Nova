package qs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/netease"
	"ammusic/internal/upstream"
)

// qsArtist 是从曲目里带出的简化歌手对象。
type qsArtist struct {
	ID     string
	Name   string
	Avatar string
}

// qsAlbum 是曲目/专辑接口里可复用的专辑字段。
type qsAlbum struct {
	ID          string
	Name        string
	Cover       string
	ReleaseDate int64
	Company     string
}

// qsTrack 是百科/歌手页构建时需要的曲目字段，全部从原始 track 对象提取。
func qsArtistsOf(track map[string]any) []qsArtist {
	out := make([]qsArtist, 0, 4)
	for _, raw := range asSlice(track["artists"]) {
		am := asMap(raw)
		if am == nil {
			continue
		}
		id := jsonValueString(am["id"])
		name := jsonValueString(am["name"])
		if name == "" {
			name = jsonValueString(am["simple_display_name"])
		}
		if id == "" && name == "" {
			continue
		}
		avatar := ""
		if u, ok := buildImageURL(am["url_avatar"], 720); ok {
			avatar = upgradeQSImage(u)
		}
		out = append(out, qsArtist{ID: id, Name: name, Avatar: avatar})
	}
	return out
}

func qsAlbumOf(track map[string]any) qsAlbum {
	am := asMap(track["album"])
	if am == nil {
		return qsAlbum{}
	}
	al := qsAlbum{
		ID:          jsonValueString(am["id"]),
		Name:        jsonValueString(am["name"]),
		ReleaseDate: asInt(am["release_date"]),
		Cover:       pickCover(track),
	}
	return al
}

// qsPublishDate 把上游 Unix 秒格式化成北京时间日期。
func qsPublishDate(sec int64) string {
	if sec <= 0 {
		return ""
	}
	if sec > 1_000_000_000_000 {
		sec /= 1000
	}
	return time.Unix(sec, 0).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}

func qsLanguageOf(v any) string {
	label := func(code string) string {
		switch strings.ToUpper(strings.TrimSpace(code)) {
		case "ZH", "CMN", "CHS", "CHT":
			return "国语"
		case "YUE":
			return "粤语"
		case "EN":
			return "英语"
		case "JA":
			return "日语"
		case "KO":
			return "韩语"
		case "FR":
			return "法语"
		case "DE":
			return "德语"
		case "ES":
			return "西班牙语"
		case "RU":
			return "俄语"
		case "PT":
			return "葡萄牙语"
		case "IT":
			return "意大利语"
		case "TH":
			return "泰语"
		case "VI":
			return "越南语"
		case "ID":
			return "印尼语"
		case "AR":
			return "阿拉伯语"
		default:
			return ""
		}
	}
	seen := map[string]bool{}
	var out []string
	add := func(code string) {
		text := label(code)
		if text == "" {
			return
		}
		if seen[text] {
			return
		}
		seen[text] = true
		out = append(out, text)
	}
	switch t := v.(type) {
	case []any:
		for _, it := range t {
			if s, ok := it.(string); ok {
				add(s)
			}
		}
	case string:
		for _, p := range strings.FieldsFunc(t, func(r rune) bool {
			return r == ',' || r == '/' || r == '|' || r == ';'
		}) {
			add(p)
		}
	}
	return strings.Join(out, "/")
}

func qsGenresOf(track map[string]any) ([]string, []string) {
	var genres, tags []string
	seenG := map[string]bool{}
	seenT := map[string]bool{}
	addG := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seenG[s] {
			return
		}
		seenG[s] = true
		genres = append(genres, s)
	}
	addT := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seenT[s] {
			return
		}
		seenT[s] = true
		tags = append(tags, s)
	}
	for _, raw := range asSlice(track["tags"]) {
		tm := asMap(raw)
		if tm == nil {
			continue
		}
		addG(jsonValueString(nested(tm, "first_level_tag", "tag_name")))
		addT(jsonValueString(nested(tm, "second_level_tag", "tag_name")))
	}
	for _, raw := range asSlice(track["tag_list"]) {
		if s, ok := raw.(string); ok {
			addT(s)
		}
	}
	return genres, tags
}

// qsCreditsFromTeam 把 song_maker_team 的各角色键映射为中文制作名单。
func qsCreditsFromTeam(team any) []netease.EncyclopediaCreditsRole {
	m := asMap(team)
	if m == nil {
		return nil
	}
	roleLabels := map[string]string{
		"lyricists":           "作词",
		"lyricist":            "作词",
		"lyric":               "作词",
		"composers":           "作曲",
		"composer":            "作曲",
		"composers_lyricists": "词曲",
		"composer_lyricist":   "词曲",
		"songwriters":         "词曲",
		"songwriter":          "词曲",
		"arrangers":           "编曲",
		"arranger":            "编曲",
		"producers":           "制作人",
		"producer":            "制作人",
		"mixing_engineers":    "混音",
		"mixers":              "混音",
		"mixing":              "混音",
		"mastering_engineers": "母带",
		"mastering":           "母带",
		"recording_engineers": "录音",
		"recording":           "录音",
		"guitar":              "吉他",
		"guitars":             "吉他",
		"bass":                "贝斯",
		"drums":               "鼓",
		"keyboard":            "键盘",
		"keyboards":           "键盘",
		"strings":             "弦乐",
		"backing_vocal":       "和声",
		"backing_vocals":      "和声",
		"publisher":           "发行",
		"op":                  "OP",
		"sp":                  "SP",
	}
	roleOrder := []string{
		"作词", "作曲", "词曲", "编曲", "制作人", "吉他", "贝斯", "鼓", "键盘", "弦乐", "和声",
		"录音", "混音", "母带", "发行", "OP", "SP",
	}
	namesByRole := map[string][]string{}
	seenName := map[string]map[string]bool{}
	addNames := func(role string, raw any) {
		if strings.TrimSpace(role) == "" || raw == nil {
			return
		}
		add := func(name string) {
			name = strings.TrimSpace(name)
			if name == "" {
				return
			}
			if seenName[role] == nil {
				seenName[role] = map[string]bool{}
			}
			if seenName[role][name] {
				return
			}
			seenName[role][name] = true
			namesByRole[role] = append(namesByRole[role], name)
		}
		switch t := raw.(type) {
		case string:
			for _, part := range strings.FieldsFunc(t, func(r rune) bool {
				return r == '/' || r == '、' || r == '，' || r == ','
			}) {
				add(part)
			}
		case []any:
			for _, it := range t {
				switch x := it.(type) {
				case string:
					add(x)
				default:
					if om := asMap(it); om != nil {
						add(jsonValueString(om["name"]))
					}
				}
			}
		default:
			if om := asMap(raw); om != nil {
				add(jsonValueString(om["name"]))
			}
		}
	}
	// 先按固定顺序处理已知键，最后收下未知键（用原始键名兜底），避免丢掉冷门制作角色。
	processed := map[string]bool{}
	for _, key := range []string{
		"lyricists", "lyricist", "lyric",
		"composers", "composer",
		"composers_lyricists", "composer_lyricist", "songwriters", "songwriter",
		"arrangers", "arranger", "producers", "producer",
		"guitar", "guitars", "bass", "drums", "keyboard", "keyboards", "strings", "backing_vocal", "backing_vocals",
		"recording_engineers", "recording", "mixing_engineers", "mixers", "mixing",
		"mastering_engineers", "mastering", "publisher", "op", "sp",
	} {
		if v, ok := m[key]; ok {
			processed[key] = true
			addNames(roleLabels[key], v)
		}
	}
	for key, v := range m {
		if processed[key] {
			continue
		}
		role := strings.TrimSpace(key)
		if role == "" {
			continue
		}
		addNames(role, v)
	}
	out := make([]netease.EncyclopediaCreditsRole, 0, len(namesByRole))
	for _, role := range roleOrder {
		if names := namesByRole[role]; len(names) > 0 {
			out = append(out, netease.EncyclopediaCreditsRole{Role: role, Names: names})
		}
	}
	// 未知键产生的角色按字母序追加。
	var extra []string
	for role := range namesByRole {
		found := false
		for _, r := range roleOrder {
			if r == role {
				found = true
				break
			}
		}
		if !found {
			extra = append(extra, role)
		}
	}
	for i := 0; i < len(extra); i++ {
		for j := i + 1; j < len(extra); j++ {
			if extra[j] < extra[i] {
				extra[i], extra[j] = extra[j], extra[i]
			}
		}
	}
	for _, role := range extra {
		if names := namesByRole[role]; len(names) > 0 {
			out = append(out, netease.EncyclopediaCreditsRole{Role: role, Names: names})
		}
	}
	return out
}

func (c *client) anonJSON(ctx context.Context, method, url string, body []byte) (map[string]any, error) {
	headers := map[string]string{
		"user-agent":   qsUA,
		"accept":       "application/json",
		"content-type": "application/json; charset=utf-8",
	}
	resp, err := c.up.Do(ctx, upstream.Request{
		Method:  method,
		URL:     url,
		Body:    body,
		Headers: headers,
		Timeout: 20 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, errors.New("qishui upstream status")
	}
	raw, err := decodeJSON(resp.Body)
	if err != nil {
		return nil, err
	}
	j, ok := objectOf(raw)
	if !ok {
		return nil, errors.New("qishui invalid json")
	}
	return j, nil
}

// albumDetail 匿名读取专辑公司与发行时间；上游不要求签名。
func (c *client) albumDetail(ctx context.Context, albumID string) qsAlbum {
	albumID = strings.TrimSpace(albumID)
	if albumID == "" {
		return qsAlbum{}
	}
	j, err := c.anonJSON(ctx, http.MethodGet, c.apiBase+"/luna/albums/"+albumID+"?"+buildQuery(c.pcParams()), nil)
	if err != nil {
		return qsAlbum{}
	}
	am := asMap(nested(j, "album_info", "album"))
	if am == nil {
		return qsAlbum{}
	}
	out := qsAlbum{
		ID:          jsonValueString(am["id"]),
		Name:        jsonValueString(am["name"]),
		ReleaseDate: asInt(am["release_date"]),
		Company:     strings.TrimSpace(jsonValueString(am["company"])),
	}
	if u, ok := buildImageURL(am["url_cover"], 1440); ok {
		out.Cover = upgradeQSImage(u)
	}
	return out
}

// relatedTracks 匿名调用以歌推歌接口。
func (c *client) relatedTracks(ctx context.Context, trackID string, excludeID string, limit int) []trackItem {
	if strings.TrimSpace(trackID) == "" {
		return nil
	}
	body, err := marshalJSON(map[string]any{"media_id": trackID})
	if err != nil {
		return nil
	}
	j, err := c.anonJSON(ctx, http.MethodPost, c.apiBase+"/luna/media/related", body)
	if err != nil {
		return nil
	}
	out := make([]trackItem, 0, limit)
	seen := map[string]bool{}
	if excludeID != "" {
		seen[excludeID] = true
	}
	for _, it := range asSlice(j["items"]) {
		im := asMap(it)
		if im == nil {
			continue
		}
		t, ok := entityTrack(asMap(asMap(asMap(im["entity"])["track_wrapper"])["track"]))
		if !ok {
			continue
		}
		item := c.toTrack(t)
		if item.ID == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, item)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (c *client) encyclopedia(ctx context.Context, trackID string) (netease.Encyclopedia, error) {
	j, err := c.getTrack(ctx, trackID)
	if err != nil {
		return netease.Encyclopedia{}, err
	}
	track := asMap(j["track"])
	if track == nil || jsonValueString(track["id"]) == "" {
		return netease.Encyclopedia{}, errors.New("qishui track not found")
	}
	base := c.toTrack(track)
	album := qsAlbumOf(track)
	artists := qsArtistsOf(track)
	names := make([]string, 0, len(artists))
	for _, a := range artists {
		if a.Name != "" {
			names = append(names, a.Name)
		}
	}
	if len(names) == 0 && base.Artist != "" {
		names = append(names, base.Artist)
	}
	out := netease.Encyclopedia{
		ID:         trackID,
		Name:       base.Name,
		Artists:    names,
		Album:      album.Name,
		AlbumID:    album.ID,
		AlbumCover: album.Cover,
		DurationMs: base.DurationMs,
	}
	if out.AlbumCover == "" {
		out.AlbumCover = base.Cover
	}
	out.PublishDate = qsPublishDate(album.ReleaseDate)
	out.Language = qsLanguageOf(track["lang_codes"])
	out.Genres, out.Tags = qsGenresOf(track)
	out.Credits = qsCreditsFromTeam(track["song_maker_team"])

	// 专辑详情：补公司/发行日期（匿名可用，失败不影响主体）。
	albumID := album.ID
	if albumID == "" {
		albumID = jsonValueString(nested(track, "album", "id"))
	}
	if albumID != "" {
		if detail := c.albumDetail(ctx, albumID); detail.ID != "" || detail.Name != "" || detail.Company != "" {
			if detail.Company != "" {
				out.Company = detail.Company
			}
			if out.PublishDate == "" && detail.ReleaseDate > 0 {
				out.PublishDate = qsPublishDate(detail.ReleaseDate)
			}
			if out.AlbumCover == "" && detail.Cover != "" {
				out.AlbumCover = detail.Cover
			}
			if out.Album == "" && detail.Name != "" {
				out.Album = detail.Name
			}
		}
	}

	if len(artists) > 0 {
		primary := artists[0]
		out.Artist = &netease.EncyclopediaArtist{
			ID:     primary.ID,
			Name:   primary.Name,
			Avatar: primary.Avatar,
			Cover:  primary.Avatar,
		}
	}

	if related := c.relatedTracks(ctx, trackID, trackID, 10); len(related) > 0 {
		out.SimilarSongs = make([]netease.EncyclopediaSimilarSong, 0, len(related))
		for _, item := range related {
			out.SimilarSongs = append(out.SimilarSongs, netease.EncyclopediaSimilarSong{
				ID:       item.ID,
				Name:     item.Name,
				Artist:   item.Artist,
				Cover:    item.Cover,
				Duration: item.DurationMs,
			})
		}
	}
	return out, nil
}

func (c *client) handleEncyclopedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少歌曲 id")
		return
	}
	out, err := c.encyclopedia(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "歌曲百科获取失败")
		return
	}
	httpx.OK0(w, out)
}
