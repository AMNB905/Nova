package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	PathEncyclopediaPage    = "/api/song/play/about/block/page"
	PathEncyclopediaCredits = "/api/song/creators"
	PathSongDetailLegacy    = "/api/song/detail"
)

// EncyclopediaCreditsRole 是百科里的一个制作角色（作词 / 作曲 / 编曲…）。
type EncyclopediaCreditsRole struct {
	Role  string   `json:"role"`
	Names []string `json:"names"`
}

// EncyclopediaArtist 是百科中「关于歌手」卡片所需的歌手摘要。
type EncyclopediaArtist struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Avatar     string `json:"avatar,omitempty"`
	Cover      string `json:"cover,omitempty"`
	Brief      string `json:"brief,omitempty"`
	AlbumCount int    `json:"album_count,omitempty"`
	SongCount  int    `json:"song_count,omitempty"`
}

// EncyclopediaSimilarSong 是百科「相似歌曲」里的一首。
type EncyclopediaSimilarSong struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Artist   string `json:"artist"`
	Album    string `json:"album,omitempty"`
	Cover    string `json:"cover,omitempty"`
	Duration int64  `json:"duration_ms,omitempty"`
}

// EncyclopediaPlaylist 是百科「相关歌单」里的一个歌单。
type EncyclopediaPlaylist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Cover     string `json:"cover,omitempty"`
	PlayCount int64  `json:"play_count,omitempty"`
}

// EncyclopediaAward 是获奖 / 收录记录。
type EncyclopediaAward struct {
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

// Encyclopedia 是歌曲百科聚合结果（字段与 App 端模型一一对应）。
type Encyclopedia struct {
	ID               string                    `json:"id"`
	Name             string                    `json:"name"`
	Artists          []string                  `json:"artists"`
	Album            string                    `json:"album"`
	AlbumID          string                    `json:"album_id,omitempty"`
	AlbumCover       string                    `json:"album_cover,omitempty"`
	PublishDate      string                    `json:"publish_date,omitempty"`
	Company          string                    `json:"company,omitempty"`
	Genres           []string                  `json:"genres,omitempty"`
	Tags             []string                  `json:"tags,omitempty"`
	Language         string                    `json:"language,omitempty"`
	BPM              int                       `json:"bpm,omitempty"`
	DurationMs       int64                     `json:"duration_ms,omitempty"`
	Description      string                    `json:"description,omitempty"`
	Awards           []EncyclopediaAward       `json:"awards,omitempty"`
	Appearances      []string                  `json:"appearances,omitempty"`
	Credits          []EncyclopediaCreditsRole `json:"credits,omitempty"`
	Artist           *EncyclopediaArtist       `json:"artist,omitempty"`
	SimilarSongs     []EncyclopediaSimilarSong `json:"similar_songs,omitempty"`
	RelatedPlaylists []EncyclopediaPlaylist    `json:"related_playlists,omitempty"`
}

type encText struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

type encImage struct {
	ImageURL string `json:"imageUrl"`
}

type encUI struct {
	MainTitle    *encText   `json:"mainTitle"`
	SubTitles    []encText  `json:"subTitles"`
	Descriptions []encText  `json:"descriptions"`
	TextLinks    []encText  `json:"textLinks"`
	Images       []encImage `json:"images"`
}

type encResourceExt struct {
	PlayCount int64 `json:"playCount"`
}

type encResource struct {
	ResourceType string          `json:"resourceType"`
	ResourceID   any             `json:"resourceId"`
	ResourceExt  *encResourceExt `json:"resourceExt"`
	UI           *encUI          `json:"uiElement"`
	Valid        *bool           `json:"valid"`
}

type encCreative struct {
	CreativeType string        `json:"creativeType"`
	UI           *encUI        `json:"uiElement"`
	Resources    []encResource `json:"resources"`
}

type encBlock struct {
	Code      string        `json:"code"`
	ShowType  string        `json:"showType"`
	Creatives []encCreative `json:"creatives"`
}

type encPageResp struct {
	Code int `json:"code"`
	Data struct {
		Blocks []encBlock `json:"blocks"`
	} `json:"data"`
}

type encCreditsResp struct {
	Code int `json:"code"`
	Data struct {
		Roles []struct {
			RoleName string `json:"roleName"`
			Creators []struct {
				ArtistName string `json:"artistName"`
			} `json:"creatorMetaVOS"`
		} `json:"songCreatorsRoleVos"`
	} `json:"data"`
}

type LegacySongArtist struct {
	ID     any    `json:"id"`
	Name   string `json:"name"`
	PicURL string `json:"picUrl"`
	Brief  string `json:"briefDesc"`
}

type LegacySongAlbum struct {
	ID      any    `json:"id"`
	Name    string `json:"name"`
	PicURL  string `json:"picUrl"`
	Company string `json:"company"`
}

type LegacySongDetail struct {
	Name     string             `json:"name"`
	Duration int64              `json:"duration"`
	Publish  int64              `json:"publishTime"`
	Artists  []LegacySongArtist `json:"artists"`
	Album    LegacySongAlbum    `json:"album"`
}

type legacyDetailResp struct {
	Code  int                `json:"code"`
	Songs []LegacySongDetail `json:"songs"`
}

func anyText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		return x.String()
	}
	return ""
}

func uiText(t *encText) string {
	if t == nil {
		return ""
	}
	if strings.TrimSpace(t.Title) != "" {
		return strings.TrimSpace(t.Title)
	}
	return strings.TrimSpace(t.Text)
}

func uiSub(u *encUI, idx int) string {
	if u == nil || idx >= len(u.SubTitles) {
		return ""
	}
	return strings.TrimSpace(u.SubTitles[idx].Title)
}

func uiImage(u *encUI) string {
	if u == nil || len(u.Images) == 0 {
		return ""
	}
	return httpsImage(u.Images[0].ImageURL)
}

func httpsImage(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "http://") {
		return "https://" + raw[len("http://"):]
	}
	return raw
}

func splitList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	raw = strings.ReplaceAll(raw, "、", ",")
	raw = strings.ReplaceAll(raw, "/", ",")
	raw = strings.ReplaceAll(raw, "|", ",")
	raw = strings.ReplaceAll(raw, "-", ",")
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func parseEncyclopediaPage(body []byte) (Encyclopedia, error) {
	var resp encPageResp
	if err := json.Unmarshal(body, &resp); err != nil {
		return Encyclopedia{}, err
	}
	if resp.Code != 0 && resp.Code != 200 {
		return Encyclopedia{}, fmt.Errorf("netease encyclopedia code=%d", resp.Code)
	}
	var out Encyclopedia
	for _, block := range resp.Data.Blocks {
		switch block.Code {
		case "SONG_PLAY_ABOUT_SONG_BASIC":
			parseBasicBlock(block, &out)
		case "SONG_PLAY_ABOUT_SIMILAR_SONG":
			out.SimilarSongs = parseSimilarBlock(block)
		case "SONG_PLAY_ABOUT_RELATED_PLAYLIST":
			out.RelatedPlaylists = parsePlaylistBlock(block)
		}
	}
	return out, nil
}

func parseBasicBlock(block encBlock, out *Encyclopedia) {
	for _, c := range block.Creatives {
		switch c.CreativeType {
		case "songTag":
			for _, r := range c.Resources {
				if r.ResourceType != "melody_style" || r.UI == nil {
					continue
				}
				out.Genres = append(out.Genres, splitList(uiText(r.UI.MainTitle))...)
			}
		case "songBizTag":
			for _, r := range c.Resources {
				if r.UI == nil {
					continue
				}
				tag := uiText(r.UI.MainTitle)
				if tag == "" {
					tag = uiSub(r.UI, 0)
				}
				if tag != "" {
					out.Tags = append(out.Tags, tag)
				}
			}
		case "language":
			if c.UI != nil && len(c.UI.TextLinks) > 0 {
				out.Language = strings.TrimSpace(c.UI.TextLinks[0].Text)
			}
		case "bpm":
			if c.UI != nil && len(c.UI.TextLinks) > 0 {
				raw := strings.TrimSpace(c.UI.TextLinks[0].Text)
				if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(raw, "BPM"))); err == nil && n > 0 {
					out.BPM = n
				}
			}
		case "songAward":
			for _, r := range c.Resources {
				if r.UI == nil {
					continue
				}
				title := uiText(r.UI.MainTitle)
				if title == "" {
					continue
				}
				detail := uiSub(r.UI, 0)
				if desc := uiSub(r.UI, 1); desc != "" {
					if detail != "" {
						detail += " · " + desc
					} else {
						detail = desc
					}
				}
				out.Awards = append(out.Awards, EncyclopediaAward{Title: title, Detail: detail})
			}
		case "entertainment":
			for _, r := range c.Resources {
				if r.UI == nil {
					continue
				}
				if title := uiText(r.UI.MainTitle); title != "" {
					out.Appearances = append(out.Appearances, title)
				}
			}
		}
	}
	out.Genres = dedupe(out.Genres)
	out.Tags = dedupe(out.Tags)
	out.Appearances = dedupe(out.Appearances)
}

func parseSimilarBlock(block encBlock) []EncyclopediaSimilarSong {
	var out []EncyclopediaSimilarSong
	seen := map[string]bool{}
	for _, c := range block.Creatives {
		for _, r := range c.Resources {
			if r.ResourceType != "SONG" || r.UI == nil || (r.Valid != nil && !*r.Valid) {
				continue
			}
			id := anyText(r.ResourceID)
			title := uiText(r.UI.MainTitle)
			if id == "" || title == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, EncyclopediaSimilarSong{
				ID:     id,
				Name:   title,
				Artist: uiSub(r.UI, 0),
				Cover:  uiImage(r.UI),
			})
		}
	}
	return out
}

func parsePlaylistBlock(block encBlock) []EncyclopediaPlaylist {
	var out []EncyclopediaPlaylist
	seen := map[string]bool{}
	for _, c := range block.Creatives {
		for _, r := range c.Resources {
			if r.ResourceType != "PLAYLIST" || r.UI == nil || (r.Valid != nil && !*r.Valid) {
				continue
			}
			id := anyText(r.ResourceID)
			name := uiText(r.UI.MainTitle)
			if id == "" || name == "" || seen[id] {
				continue
			}
			seen[id] = true
			item := EncyclopediaPlaylist{ID: id, Name: name, Cover: uiImage(r.UI)}
			if r.ResourceExt != nil {
				item.PlayCount = r.ResourceExt.PlayCount
			}
			out = append(out, item)
		}
	}
	return out
}

func parseEncyclopediaCredits(body []byte) ([]EncyclopediaCreditsRole, error) {
	var resp encCreditsResp
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if resp.Code != 0 && resp.Code != 200 {
		return nil, fmt.Errorf("netease credits code=%d", resp.Code)
	}
	var out []EncyclopediaCreditsRole
	for _, r := range resp.Data.Roles {
		role := strings.TrimSpace(r.RoleName)
		var names []string
		seen := map[string]bool{}
		for _, p := range r.Creators {
			name := strings.TrimSpace(p.ArtistName)
			if name != "" && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
		if role != "" && len(names) > 0 {
			out = append(out, EncyclopediaCreditsRole{Role: role, Names: names})
		}
	}
	return out, nil
}

func parseLegacySongDetail(body []byte) (LegacySongDetail, error) {
	var resp legacyDetailResp
	if err := json.Unmarshal(body, &resp); err != nil {
		return LegacySongDetail{}, err
	}
	if len(resp.Songs) == 0 {
		return LegacySongDetail{}, fmt.Errorf("netease legacy song detail empty")
	}
	return resp.Songs[0], nil
}

func dedupe(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// EncyclopediaPage 拉取歌曲百科的基础信息、相似歌曲与相关歌单。
func (c *Client) EncyclopediaPage(ctx context.Context, songID string) (Encyclopedia, error) {
	path := Query(PathEncyclopediaPage, map[string]string{"songId": strings.TrimSpace(songID)})
	body, err := c.GetRaw(ctx, path)
	if err != nil {
		return Encyclopedia{}, err
	}
	return parseEncyclopediaPage(body)
}

// EncyclopediaCredits 拉取歌曲制作人员名单。
func (c *Client) EncyclopediaCredits(ctx context.Context, songID string) ([]EncyclopediaCreditsRole, error) {
	path := Query(PathEncyclopediaCredits, map[string]string{"songId": strings.TrimSpace(songID)})
	body, err := c.GetRaw(ctx, path)
	if err != nil {
		return nil, err
	}
	return parseEncyclopediaCredits(body)
}

// LegacySongDetail 返回旧版歌曲详情（含发行时间、专辑公司、歌手 id）。
func (c *Client) LegacySongDetail(ctx context.Context, songID string) (LegacySongDetail, error) {
	id := strings.TrimSpace(songID)
	path := PathSongDetailLegacy + "?id=" + url.QueryEscape(id) + "&ids=" + url.QueryEscape("["+id+"]")
	body, err := c.GetRaw(ctx, path)
	if err != nil {
		return LegacySongDetail{}, err
	}
	return parseLegacySongDetail(body)
}

// ArtistSummary 拉取歌手摘要（头像 / 简介 / 作品数量）。
func (c *Client) ArtistSummary(ctx context.Context, artistID string) (*EncyclopediaArtist, error) {
	id := strings.TrimSpace(artistID)
	if id == "" || id == "0" {
		return nil, fmt.Errorf("artistID is required")
	}
	body, err := c.GetRaw(ctx, "/api/v1/artist/"+url.PathEscape(id))
	if err != nil {
		return nil, err
	}
	var resp struct {
		Artist struct {
			ID        any      `json:"id"`
			Name      string   `json:"name"`
			PicURL    string   `json:"picUrl"`
			BriefDesc string   `json:"briefDesc"`
			Alias     []string `json:"alias"`
			AlbumSize int      `json:"albumSize"`
			MusicSize int      `json:"musicSize"`
		} `json:"artist"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	a := resp.Artist
	if strings.TrimSpace(a.Name) == "" {
		return nil, fmt.Errorf("artist not found")
	}
	avatar := httpsImage(a.PicURL)
	return &EncyclopediaArtist{
		ID:         firstNonEmpty(anyText(a.ID), id),
		Name:       strings.TrimSpace(a.Name),
		Avatar:     avatar,
		Cover:      avatar,
		Brief:      strings.TrimSpace(a.BriefDesc),
		AlbumCount: a.AlbumSize,
		SongCount:  a.MusicSize,
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ApplyLegacyDetail 把旧版详情中的发行时间 / 专辑信息 / 歌手合并进百科结果。
func ApplyLegacyDetail(enc *Encyclopedia, d LegacySongDetail) {
	if enc == nil {
		return
	}
	if enc.Name == "" {
		enc.Name = strings.TrimSpace(d.Name)
	}
	if enc.Album == "" {
		enc.Album = strings.TrimSpace(d.Album.Name)
	}
	if enc.AlbumID == "" {
		enc.AlbumID = anyText(d.Album.ID)
	}
	if enc.AlbumCover == "" {
		enc.AlbumCover = httpsImage(d.Album.PicURL)
	}
	if enc.Company == "" {
		enc.Company = strings.TrimSpace(d.Album.Company)
	}
	if enc.DurationMs == 0 {
		enc.DurationMs = d.Duration
	}
	if enc.PublishDate == "" && d.Publish > 0 {
		enc.PublishDate = unixMillisDate(d.Publish)
	}
	if len(enc.Artists) == 0 {
		for _, a := range d.Artists {
			if name := strings.TrimSpace(a.Name); name != "" {
				enc.Artists = append(enc.Artists, name)
			}
		}
	}
}

func unixMillisDate(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}
