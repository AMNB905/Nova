package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"ammusic/internal/httpx"
	"ammusic/internal/netease"
)

type qqEncyclopediaDetail struct {
	Name       string
	AlbumID    string
	Album      string
	Publish    string
	DurationMs int64
	BPM        int
	Singers    []qqEncycloSinger
}

type qqEncycloSinger struct {
	ID   string
	Mid  string
	Name string
}

func (s *server) fetchQQEncyclopediaDetail(ctx context.Context, cookieStr, mid string) (qqEncyclopediaDetail, error) {
	apiURL := "https://c.y.qq.com/v8/fcg-bin/fcg_play_single_song.fcg?" +
		urlEnc("songmid", mid, "format", "json")
	headers := map[string]string{
		"User-Agent": uaIPhone,
		"Referer":    "http://m.y.qq.com",
	}
	setCookieHeader(headers, cookieStr)
	body, err := s.get(ctx, apiURL, headers)
	if err != nil {
		return qqEncyclopediaDetail{}, err
	}
	var resp struct {
		Data []struct {
			Name     string `json:"name"`
			Interval int64  `json:"interval"`
			BPM      int    `json:"bpm"`
			Album    struct {
				Mid        string `json:"mid"`
				Name       string `json:"name"`
				TimePublic string `json:"time_public"`
			} `json:"album"`
			Singer []struct {
				ID   int64  `json:"id"`
				Mid  string `json:"mid"`
				Name string `json:"name"`
			} `json:"singer"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return qqEncyclopediaDetail{}, err
	}
	if len(resp.Data) == 0 {
		return qqEncyclopediaDetail{}, errParse("song detail not found")
	}
	it := resp.Data[0]
	out := qqEncyclopediaDetail{
		Name:       it.Name,
		AlbumID:    it.Album.Mid,
		Album:      it.Album.Name,
		Publish:    it.Album.TimePublic,
		DurationMs: it.Interval * 1000,
		BPM:        it.BPM,
	}
	for _, sg := range it.Singer {
		out.Singers = append(out.Singers, qqEncycloSinger{
			ID: strconvFormatInt(sg.ID), Mid: sg.Mid, Name: sg.Name,
		})
	}
	return out, nil
}

func strconvFormatInt(v int64) string {
	if v <= 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

func splitNames(raw string) []string {
	raw = strings.NewReplacer("、", "/", ",", "/", "，", "/", "|", "/").Replace(raw)
	seen := map[string]bool{}
	var out []string
	for _, p := range strings.Split(raw, "/") {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func buildQQEncyclopedia(mid string, wiki wikiSongOut, detail qqEncyclopediaDetail) netease.Encyclopedia {
	out := netease.Encyclopedia{
		ID:          mid,
		Name:        strings.TrimSpace(firstNonEmptyQQ(wiki.Name, detail.Name)),
		Album:       strings.TrimSpace(firstNonEmptyQQ(wiki.Album, detail.Album)),
		AlbumID:     firstNonEmptyQQ(wiki.AlbumMid, detail.AlbumID),
		Company:     strings.TrimSpace(wiki.Company),
		Language:    strings.TrimSpace(wiki.Language),
		BPM:         detail.BPM,
		DurationMs:  detail.DurationMs,
		Description: strings.TrimSpace(wiki.Desc),
	}
	if out.AlbumID != "" {
		out.AlbumCover = songCover(out.AlbumID)
	}
	if wiki.Cover != "" {
		out.AlbumCover = wiki.Cover
	}
	if detail.Publish != "" {
		out.PublishDate = detail.Publish
	}
	if len(wiki.Singers) > 0 {
		out.Artists = append(out.Artists, wiki.Singers...)
	} else {
		for _, sg := range detail.Singers {
			if strings.TrimSpace(sg.Name) != "" {
				out.Artists = append(out.Artists, sg.Name)
			}
		}
	}
	out.Genres = splitNames(wiki.Genre)
	roleOrder := []struct{ key, label string }{
		{"word", "作词"}, {"music", "作曲"}, {"arranger", "编曲"}, {"producer", "制作人"},
	}
	used := map[string]bool{}
	for _, r := range roleOrder {
		names := splitNames(wiki.Authors[r.key])
		if len(names) > 0 {
			out.Credits = append(out.Credits, netease.EncyclopediaCreditsRole{Role: r.label, Names: names})
			used[r.key] = true
		}
	}
	for k, v := range wiki.Authors {
		if used[k] {
			continue
		}
		names := splitNames(v)
		if len(names) > 0 {
			out.Credits = append(out.Credits, netease.EncyclopediaCreditsRole{Role: k, Names: names})
		}
	}
	return out
}

func (s *server) qqArtistSummary(ctx context.Context, cookieStr, singerMid string) *netease.EncyclopediaArtist {
	if strings.TrimSpace(singerMid) == "" {
		return nil
	}
	detail, err := s.singerDetailRaw(ctx, cookieStr, singerMid)
	if err != nil || detail == nil {
		return nil
	}
	si := jobj(detail.get("getSingerInfo"))
	name := strings.TrimSpace(jstr(si.get("Fsinger_name")))
	if name == "" {
		return nil
	}
	avatar := singerPic(singerMid, 1500)
	return &netease.EncyclopediaArtist{
		ID:         singerMid,
		Name:       name,
		Avatar:     avatar,
		Cover:      avatar,
		Brief:      strings.TrimSpace(jstr(detail.get("singerBrief"))),
		AlbumCount: int(jint(detail.get("total_album"))),
		SongCount:  int(jint(detail.get("total_song"))),
	}
}

func firstNonEmptyQQ(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// qqWikiMeta 是 QQ 音乐百科 H5 首屏数据里拆出来的词条信息。
// 详情接口（GetSongDetail）对不少歌曲只返回简介，制作名单 / 曲风 / 语种 / 唱片公司 /
// 获奖记录都放在百科 H5 的 __ssrFirstPageData__ 里，这里作为补充来源。
type qqWikiMeta struct {
	Genres      []string
	Language    string
	Company     string
	Description string
	Creation    string
	Awards      []netease.EncyclopediaAward
	Credits     []netease.EncyclopediaCreditsRole
}

func qqWikiPageURL(mid string) string {
	return "https://i2.y.qq.com/n3/client/pages/music_wiki/index.html?songmid=" +
		url.QueryEscape(mid) + "&songtype=0&_hidehd=1&_miniplayer=1"
}

// extractQQSSRData 从百科 H5 页面里取出 window.__ssrFirstPageData__ 的 JSON 原文。
// 该变量是一个 JS 字符串字面量（外层带引号、内部转义），先按字符串解码再去解析对象。
func extractQQSSRData(html []byte) ([]byte, error) {
	const marker = "window.__ssrFirstPageData__="
	text := string(html)
	idx := strings.Index(text, marker)
	if idx < 0 {
		return nil, fmt.Errorf("ssr data not found")
	}
	rest := text[idx+len(marker):]
	// 跳过可选空白
	start := 0
	for start < len(rest) && (rest[start] == ' ' || rest[start] == '\n' || rest[start] == '\r' || rest[start] == '\t') {
		start++
	}
	if start >= len(rest) {
		return nil, fmt.Errorf("ssr data empty")
	}
	if rest[start] == '"' {
		escaped := false
		end := -1
		for i := start + 1; i < len(rest); i++ {
			c := rest[i]
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, fmt.Errorf("ssr data string not closed")
		}
		var decoded string
		if err := json.Unmarshal([]byte(rest[start:end+1]), &decoded); err != nil {
			return nil, err
		}
		return []byte(decoded), nil
	}
	// 兜底：万一页面直接内联对象而非字符串
	end := strings.Index(rest[start:], "</script>")
	if end < 0 {
		return nil, fmt.Errorf("ssr data end not found")
	}
	raw := strings.TrimSpace(rest[start : start+end])
	raw = strings.TrimSuffix(raw, ";")
	return []byte(raw), nil
}

func parseQQWikiSSR(raw []byte) (qqWikiMeta, error) {
	var doc struct {
		ResData struct {
			SongData struct {
				Info []struct {
					Title   string `json:"title"`
					Type    string `json:"type"`
					Content []struct {
						Value string `json:"value"`
					} `json:"content"`
				} `json:"info"`
			} `json:"songData"`
		} `json:"resData"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return qqWikiMeta{}, err
	}
	var meta qqWikiMeta
	addCredit := func(role string, values []string) {
		role = strings.TrimSpace(role)
		if role == "" || len(values) == 0 {
			return
		}
		for i := range meta.Credits {
			if meta.Credits[i].Role == role {
				seen := map[string]bool{}
				for _, n := range meta.Credits[i].Names {
					seen[n] = true
				}
				for _, n := range values {
					if !seen[n] {
						seen[n] = true
						meta.Credits[i].Names = append(meta.Credits[i].Names, n)
					}
				}
				return
			}
		}
		meta.Credits = append(meta.Credits, netease.EncyclopediaCreditsRole{Role: role, Names: values})
	}
	for _, item := range doc.ResData.SongData.Info {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			continue
		}
		var values []string
		seen := map[string]bool{}
		for _, c := range item.Content {
			v := strings.TrimSpace(c.Value)
			if v != "" && !seen[v] {
				seen[v] = true
				values = append(values, v)
			}
		}
		if len(values) == 0 {
			continue
		}
		switch title {
		case "歌曲语种":
			if meta.Language == "" {
				meta.Language = strings.Join(values, "/")
			}
		case "歌曲流派":
			if len(meta.Genres) == 0 {
				var all []string
				for _, v := range values {
					all = append(all, splitNames(v)...)
				}
				meta.Genres = dedupeStrings(all)
			}
		case "唱片公司":
			if meta.Company == "" {
				meta.Company = strings.Join(values, " / ")
			}
		case "简介":
			if meta.Description == "" {
				meta.Description = strings.Join(values, "\n")
			}
		case "创作背景":
			if meta.Creation == "" {
				meta.Creation = strings.Join(values, "\n")
			}
		case "获奖记录":
			for _, v := range values {
				for _, line := range strings.Split(v, "\n") {
					line = strings.TrimSpace(line)
					if line == "" {
						continue
					}
					titlePart, detailPart := splitAwardText(line)
					meta.Awards = append(meta.Awards, netease.EncyclopediaAward{Title: titlePart, Detail: detailPart})
				}
			}
		case "演唱者", "延展阅读", "歌词", "曲谱":
			// 演唱者已在歌手字段里；歌词 / 曲谱不是百科文字资料。
		default:
			addCredit(title, values)
		}
	}
	return meta, nil
}

func splitAwardText(line string) (string, string) {
	line = strings.TrimSpace(line)
	if strings.HasSuffix(line, "）") {
		if idx := strings.LastIndex(line, "（"); idx > 0 {
			title := strings.TrimSpace(line[:idx])
			detail := strings.TrimSpace(strings.TrimSuffix(line[idx+len("（"):], "）"))
			if title != "" && detail != "" {
				return title, detail
			}
		}
	}
	return line, ""
}

func dedupeStrings(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (s *server) fetchQQWikiMeta(ctx context.Context, cookieStr, mid string) (qqWikiMeta, error) {
	headers := map[string]string{
		"User-Agent": uaPC,
		"Referer":    "https://y.qq.com/",
	}
	setCookieHeader(headers, cookieStr)
	page, err := s.get(ctx, qqWikiPageURL(mid), headers)
	if err != nil {
		return qqWikiMeta{}, err
	}
	raw, err := extractQQSSRData(page)
	if err != nil {
		return qqWikiMeta{}, err
	}
	return parseQQWikiSSR(raw)
}

func applyQQWikiMeta(out *netease.Encyclopedia, meta qqWikiMeta) {
	if out == nil {
		return
	}
	if len(out.Genres) == 0 && len(meta.Genres) > 0 {
		out.Genres = meta.Genres
	}
	if out.Language == "" && meta.Language != "" {
		out.Language = meta.Language
	}
	if out.Company == "" && meta.Company != "" {
		out.Company = meta.Company
	}
	if out.Description == "" && meta.Description != "" {
		out.Description = meta.Description
	}
	if meta.Creation != "" && !strings.Contains(out.Description, meta.Creation) {
		if out.Description != "" {
			out.Description += "\n\n"
		}
		out.Description += "创作背景：" + meta.Creation
	}
	if len(out.Credits) == 0 && len(meta.Credits) > 0 {
		out.Credits = meta.Credits
	}
	if len(out.Awards) == 0 && len(meta.Awards) > 0 {
		out.Awards = meta.Awards
	}
}

// handleEncyclopedia 聚合 QQ 音乐歌曲百科：简介 / 曲风 / 发行时间 / 制作名单 / 歌手卡片。
func (s *server) handleEncyclopedia(w http.ResponseWriter, r *http.Request) {
	mid := strings.TrimSpace(httpx.Q(r, "mid"))
	if mid == "" {
		httpx.Fail(w, 400, "缺少 songmid")
		return
	}
	cookieStr := s.cookieText(r.Context())
	ctx := r.Context()

	var (
		wg        sync.WaitGroup
		wiki      wikiSongOut
		wikiErr   error
		detail    qqEncyclopediaDetail
		detailErr error
		meta      qqWikiMeta
		metaErr   error
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		wiki, wikiErr = s.fetchWikiSong(ctx, cookieStr, mid)
	}()
	go func() {
		defer wg.Done()
		detail, detailErr = s.fetchQQEncyclopediaDetail(ctx, cookieStr, mid)
	}()
	go func() {
		defer wg.Done()
		meta, metaErr = s.fetchQQWikiMeta(ctx, cookieStr, mid)
	}()
	wg.Wait()
	if wikiErr != nil && detailErr != nil && metaErr != nil {
		httpx.Fail(w, 502, "qq 百科失败："+wikiErr.Error())
		return
	}
	out := buildQQEncyclopedia(mid, wiki, detail)
	if metaErr == nil {
		applyQQWikiMeta(&out, meta)
	}
	if len(detail.Singers) > 0 {
		if artist := s.qqArtistSummary(ctx, cookieStr, detail.Singers[0].Mid); artist != nil {
			out.Artist = artist
		}
	}
	httpx.OK0(w, out)
}
