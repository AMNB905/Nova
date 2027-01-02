package ac

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/upstream"
)

// 电影聚合：豆瓣热门榜单负责「热门」发现，多个公开苹果 CMS (V10) 资源站负责
// 可播放片源。所有结果在 Go 后端归一化成与 AniCh 番剧相同的 Bangumi 结构，
// App 的详情页 / 播放器 / 历史记录无需区分番剧还是电影。
//
// 电影使用合成 ID（>= movieIDBase）与番剧 ID 空间隔离：
// id = movieIDBase + source.idx*movieIDStride + vod_id
const (
	movieIDBase    = 1_000_000_000
	movieIDStride  = 100_000_000
	movieUA        = "okhttp/4.12"
	movieDoubanUA  = "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/120 Mobile Safari/537.36"
	moviePageSize  = 20
	movieSearchTTL = 15 * time.Minute
)

type movieSource struct {
	key  string
	idx  int
	name string
	base string
}

var movieSources = []movieSource{
	{key: "ffzy", idx: 1, name: "非凡", base: "https://api.ffzyapi.com/api.php/provide/vod/"},
	{key: "bdzy", idx: 2, name: "百度", base: "https://api.apibdzy.com/api.php/provide/vod/"},
	{key: "wujin", idx: 3, name: "无尽", base: "https://api.wujinapi.com/api.php/provide/vod/"},
}

func movieSourceByIndex(idx int) (movieSource, bool) {
	for _, src := range movieSources {
		if src.idx == idx {
			return src, true
		}
	}
	return movieSource{}, false
}

func encodeMovieID(srcIdx, vodID int) int {
	return movieIDBase + srcIdx*movieIDStride + vodID
}

func decodeMovieID(id int) (movieSource, int, bool) {
	if id < movieIDBase {
		return movieSource{}, 0, false
	}
	rel := id - movieIDBase
	idx := rel / movieIDStride
	vodID := rel % movieIDStride
	src, ok := movieSourceByIndex(idx)
	if !ok || vodID <= 0 {
		return movieSource{}, 0, false
	}
	return src, vodID, true
}

func isMovieID(id int) bool {
	_, _, ok := decodeMovieID(id)
	return ok
}

// flexString / flexInt 兼容 CMS 接口里同一字段有时是数字、有时是字符串的情况。
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*f = flexString(v)
		return nil
	}
	*f = flexString(s)
	return nil
}

type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		s = strings.TrimSpace(v)
	}
	if s == "" {
		*f = 0
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		// 少数站点的评分字段是小数，这里只用于数字 ID，忽略小数部分。
		if fl, ferr := strconv.ParseFloat(s, 64); ferr == nil {
			n = int(fl)
		} else {
			n = 0
		}
	}
	*f = flexInt(n)
	return nil
}

type cmsVod struct {
	VodID       flexInt    `json:"vod_id"`
	TypeID      flexInt    `json:"type_id"`
	TypeID1     flexInt    `json:"type_id_1"`
	TypeName    string     `json:"type_name"`
	VodName     string     `json:"vod_name"`
	VodSub      string     `json:"vod_sub"`
	VodEn       string     `json:"vod_en"`
	VodPic      string     `json:"vod_pic"`
	VodRemarks  string     `json:"vod_remarks"`
	VodBlurb    string     `json:"vod_blurb"`
	VodContent  string     `json:"vod_content"`
	VodYear     flexString `json:"vod_year"`
	VodArea     flexString `json:"vod_area"`
	VodLang     flexString `json:"vod_lang"`
	VodScore    flexString `json:"vod_score"`
	VodDouban   flexString `json:"vod_douban_score"`
	VodDirector string     `json:"vod_director"`
	VodActor    string     `json:"vod_actor"`
	VodClass    string     `json:"vod_class"`
	VodPlayFrom string     `json:"vod_play_from"`
	VodPlayURL  string     `json:"vod_play_url"`
	VodTime     flexString `json:"vod_time"`
}

type cmsResponse struct {
	Code      flexInt  `json:"code"`
	Msg       string   `json:"msg"`
	Page      flexInt  `json:"page"`
	PageCount flexInt  `json:"pagecount"`
	Total     flexInt  `json:"total"`
	List      []cmsVod `json:"list"`
}

func (s *server) fetchCMS(ctx context.Context, src movieSource, q url.Values) (*cmsResponse, error) {
	q.Set("ac", "videolist")
	endpoint := src.base + "?" + q.Encode()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		resp, err := s.up.Do(ctx, upstream.Request{
			Method:  http.MethodGet,
			URL:     endpoint,
			Headers: map[string]string{"User-Agent": movieUA, "Accept": "application/json,*/*"},
			Timeout: 10 * time.Second,
		})
		if err == nil && resp.Status >= 200 && resp.Status < 300 {
			var out cmsResponse
			if uerr := json.Unmarshal(resp.Body, &out); uerr != nil {
				lastErr = fmt.Errorf("%s: invalid json", src.name)
			} else if out.Code != 1 {
				lastErr = fmt.Errorf("%s: %s", src.name, strings.TrimSpace(out.Msg))
			} else {
				return &out, nil
			}
		} else if err == nil {
			lastErr = fmt.Errorf("%s: http %d", src.name, resp.Status)
		} else {
			lastErr = err
		}
		if attempt == 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	return nil, lastErr
}

func (s *server) searchCMS(ctx context.Context, src movieSource, keyword string) ([]cmsVod, error) {
	res, err := s.fetchCMS(ctx, src, url.Values{
		"pg": {"1"},
		"wd": {keyword},
	})
	if err != nil {
		return nil, err
	}
	return res.List, nil
}

func (s *server) fetchMovieByID(ctx context.Context, src movieSource, vodID int) (cmsVod, error) {
	res, err := s.fetchCMS(ctx, src, url.Values{
		"ids": {strconv.Itoa(vodID)},
	})
	if err != nil {
		return cmsVod{}, &upError{status: http.StatusBadGateway, msg: "电影源暂时不可用，请稍后再试"}
	}
	for _, v := range res.List {
		if int(v.VodID) == vodID {
			return v, nil
		}
	}
	if len(res.List) > 0 {
		return res.List[0], nil
	}
	return cmsVod{}, &upError{status: http.StatusNotFound, msg: "未找到该影片"}
}

func normalizeTitle(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "　", "")
	s = strings.ToLower(s)
	return s
}

func pickExactVod(list []cmsVod, title string) (cmsVod, bool) {
	nt := normalizeTitle(title)
	if nt == "" {
		return cmsVod{}, false
	}
	for _, v := range list {
		if normalizeTitle(v.VodName) == nt {
			return v, true
		}
	}
	return cmsVod{}, false
}

func isMovieTypeName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if !strings.Contains(name, "电影") && !strings.HasSuffix(name, "片") {
		return false
	}
	for _, bad := range []string{
		"连续剧", "国产剧", "欧美剧", "动画剧", "电视剧", "短剧", "综艺",
		"动漫", "预告", "解说", "演唱会", "体育", "篮球", "足球", "伦理",
		"写真", "儿歌", "资讯", "公告", "头条",
	} {
		if strings.Contains(name, bad) {
			return false
		}
	}
	return true
}

func isMovieVod(v cmsVod) bool {
	if int(v.TypeID1) == 1 && isMovieTypeName(v.TypeName) {
		return true
	}
	return isMovieTypeName(v.TypeName)
}

func parseYearMillis(yearRaw string) int64 {
	yearStr := strings.TrimSpace(yearRaw)
	if len(yearStr) >= 4 {
		yearStr = yearStr[:4]
	}
	year, err := strconv.Atoi(yearStr)
	if err != nil || year < 1900 || year > 2200 {
		return 0
	}
	return time.Date(year, 1, 1, 0, 0, 0, 0, time.Local).UnixMilli()
}

func movieYear(v cmsVod) string {
	y := strings.TrimSpace(string(v.VodYear))
	if len(y) > 4 {
		y = y[:4]
	}
	return y
}

func splitClean(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '/' || r == ',' || r == '，' || r == '、' || r == '|'
	})
	seen := map[string]bool{}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "0" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

var htmlTagRe = regexp.MustCompile(`<[^>]+>`)
var multiSpaceRe = regexp.MustCompile(`\s+`)

func cleanHTML(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = strings.ReplaceAll(s, "</p>", "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = multiSpaceRe.ReplaceAllString(strings.TrimSpace(line), " ")
		if line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, " ")
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func movieTagline(v cmsVod) string {
	parts := make([]string, 0, 3)
	if y := movieYear(v); y != "" {
		parts = append(parts, y)
	}
	if t := strings.TrimSpace(v.TypeName); t != "" {
		parts = append(parts, t)
	}
	if r := strings.TrimSpace(v.VodRemarks); r != "" {
		parts = append(parts, r)
	}
	return strings.Join(parts, " · ")
}

func movieListItem(src movieSource, v cmsVod) BangumiListItem {
	return BangumiListItem{
		ID:            uint32(encodeMovieID(src.idx, int(v.VodID))),
		Title:         strings.TrimSpace(v.VodName),
		Image:         strings.TrimSpace(v.VodPic),
		Tagline:       movieTagline(v),
		Episode:       1,
		EpisodesTotal: 1,
		Status:        strings.TrimSpace(v.VodRemarks),
		Date:          float64(parseYearMillis(string(v.VodYear))),
	}
}

// ---- 豆瓣热门 + 资源站匹配 ----

type doubanSubject struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Rate  string `json:"rate"`
	Cover string `json:"cover"`
	URL   string `json:"url"`
}

type doubanResponse struct {
	Subjects []doubanSubject `json:"subjects"`
}

func (s *server) doubanHot(ctx context.Context, page int) ([]doubanSubject, error) {
	start := (page - 1) * moviePageSize
	if start < 0 {
		start = 0
	}
	endpoint := fmt.Sprintf(
		"https://movie.douban.com/j/search_subjects?type=movie&tag=%s&page_limit=%d&page_start=%d",
		url.QueryEscape("热门"), moviePageSize, start,
	)
	resp, err := s.up.Do(ctx, upstream.Request{
		Method: http.MethodGet,
		URL:    endpoint,
		Headers: map[string]string{
			"User-Agent": movieDoubanUA,
			"Referer":    "https://movie.douban.com/",
			"Accept":     "application/json,*/*",
		},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, fmt.Errorf("douban http %d", resp.Status)
	}
	var out doubanResponse
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, err
	}
	return out.Subjects, nil
}

// matchDoubanHot 并发在资源站里搜同名电影；优先非凡，未命中再试百度。
// 只返回能匹配到可播资源站的影片，避免首页出现点进去没资源的卡片。
func (s *server) matchDoubanHot(ctx context.Context, subs []doubanSubject) []BangumiListItem {
	type slot struct {
		ok   bool
		item BangumiListItem
	}
	slots := make([]slot, len(subs))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range subs {
		if ctx.Err() != nil {
			break
		}
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			sub := subs[i]
			title := strings.TrimSpace(sub.Title)
			if title == "" {
				return
			}
			reqCtx, cancel := context.WithTimeout(ctx, 9*time.Second)
			defer cancel()
			var matched *cmsVod
			var src movieSource
			for _, candidate := range movieSources {
				// 无尽的搜索接口不稳定（wd 会被忽略），热门匹配只用非凡和百度。
				if candidate.key == "wujin" {
					continue
				}
				list, err := s.searchCMS(reqCtx, candidate, title)
				if err != nil {
					continue
				}
				if v, ok := pickExactVod(list, title); ok {
					matched = &v
					src = candidate
					break
				}
			}
			if matched == nil {
				return
			}
			item := movieListItem(src, *matched)
			if item.Image == "" {
				item.Image = sub.Cover
			}
			parts := make([]string, 0, 3)
			if rate := strings.TrimSpace(sub.Rate); rate != "" && rate != "0" {
				parts = append(parts, "豆瓣 "+rate)
			}
			if y := movieYear(*matched); y != "" {
				parts = append(parts, y)
			}
			if t := strings.TrimSpace(matched.TypeName); t != "" {
				parts = append(parts, t)
			}
			item.Tagline = strings.Join(parts, " · ")
			slots[i] = slot{ok: true, item: item}
		}()
	}
	wg.Wait()
	out := make([]BangumiListItem, 0, len(subs))
	seen := map[uint32]bool{}
	for _, sl := range slots {
		if sl.ok && !seen[sl.item.ID] {
			seen[sl.item.ID] = true
			out = append(out, sl.item)
		}
	}
	return out
}

// recentMovies 是豆瓣不可用时的兜底：直接抓资源站最近 24 小时更新里的电影类条目。
func (s *server) recentMovies(ctx context.Context) ([]BangumiListItem, error) {
	type result struct {
		src   movieSource
		items []cmsVod
		err   error
	}
	type job struct {
		src  movieSource
		page int
	}
	jobs := make(chan job)
	results := make(chan result, 16)
	var wg sync.WaitGroup
	// 先并发拉第一页，拿到 pagecount 后再补后续页；为控制请求量最多抓 4 页。
	firstPages := []movieSource{movieSources[0], movieSources[1]}
	for _, src := range firstPages {
		wg.Add(1)
		go func(src movieSource) {
			defer wg.Done()
			res, err := s.fetchCMS(ctx, src, url.Values{"pg": {"1"}, "by": {"time"}, "h": {"24"}})
			if err != nil {
				results <- result{src: src, err: err}
				return
			}
			results <- result{src: src, items: res.List}
			maxPage := int(res.PageCount)
			if maxPage > 4 {
				maxPage = 4
			}
			for p := 2; p <= maxPage; p++ {
				jobs <- job{src: src, page: p}
			}
		}(src)
	}
	go func() {
		wg.Wait()
		close(jobs)
	}()
	var workers sync.WaitGroup
	for w := 0; w < 6; w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := range jobs {
				j := j
				res, err := s.fetchCMS(ctx, j.src, url.Values{
					"pg": {strconv.Itoa(j.page)},
					"by": {"time"},
					"h":  {"24"},
				})
				if err != nil {
					results <- result{src: j.src, err: err}
					continue
				}
				results <- result{src: j.src, items: res.List}
			}
		}()
	}
	go func() {
		workers.Wait()
		close(results)
	}()

	seen := map[string]bool{}
	items := make([]BangumiListItem, 0, 32)
	anyOK := false
	for res := range results {
		if res.err != nil {
			continue
		}
		anyOK = true
		for _, v := range res.items {
			if !isMovieVod(v) {
				continue
			}
			key := normalizeTitle(v.VodName)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			items = append(items, movieListItem(res.src, v))
		}
	}
	if !anyOK {
		return nil, &upError{status: http.StatusBadGateway, msg: "电影源暂时不可用，请稍后再试"}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Date > items[j].Date
	})
	if len(items) > 30 {
		items = items[:30]
	}
	return items, nil
}

func (s *server) moviesHot(ctx context.Context, page int) (BangumiList, error) {
	out := BangumiList{Data: []BangumiListItem{}}
	if page < 1 {
		page = 1
	}
	if page > 1 {
		out.Prev = uint32(page - 1)
	}
	subs, err := s.doubanHot(ctx, page)
	if err == nil && len(subs) > 0 {
		items := s.matchDoubanHot(ctx, subs)
		if len(items) > 0 {
			out.Data = items
			if len(subs) >= moviePageSize {
				out.Next = uint32(page + 1)
			}
			return out, nil
		}
	}
	// 第二页之后不再回退到最近更新，避免翻页时内容突然变成另一批。
	if page > 1 {
		return out, nil
	}
	items, ferr := s.recentMovies(ctx)
	if ferr != nil {
		if err != nil {
			return out, ferr
		}
		return out, ferr
	}
	out.Data = items
	return out, nil
}

// ---- 搜索 ----

func (s *server) moviesSearch(ctx context.Context, keyword string) (BangumiList, error) {
	out := BangumiList{Data: []BangumiListItem{}}
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return out, nil
	}
	type result struct {
		src  movieSource
		list []cmsVod
		err  error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, src := range movieSources {
		if src.key == "wujin" {
			continue
		}
		wg.Add(1)
		go func(src movieSource) {
			defer wg.Done()
			reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			list, err := s.searchCMS(reqCtx, src, keyword)
			results <- result{src: src, list: list, err: err}
		}(src)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	type scored struct {
		item  BangumiListItem
		exact bool
		year  int64
		order int
	}
	seen := map[string]bool{}
	all := make([]scored, 0, 32)
	anyOK := false
	order := 0
	// 先读全部结果，保证来源顺序稳定（按 movieSources 的顺序排优先）。
	bySrc := map[string][]cmsVod{}
	for res := range results {
		if res.err != nil {
			continue
		}
		anyOK = true
		bySrc[res.src.key] = res.list
	}
	for _, src := range movieSources {
		for _, v := range bySrc[src.key] {
			if !isMovieVod(v) {
				continue
			}
			key := normalizeTitle(v.VodName)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			item := movieListItem(src, v)
			all = append(all, scored{
				item:  item,
				exact: normalizeTitle(v.VodName) == normalizeTitle(keyword),
				year:  int64(item.Date),
				order: order,
			})
			order++
		}
	}
	if !anyOK {
		return out, &upError{status: http.StatusBadGateway, msg: "电影源暂时不可用，请稍后再试"}
	}
	// 只保留包含关键词的结果，避免个别源搜索不准混入无关条目。
	filtered := make([]scored, 0, len(all))
	nt := normalizeTitle(keyword)
	for _, it := range all {
		name := normalizeTitle(strings.TrimSpace(it.item.Title))
		if strings.Contains(name, nt) || strings.Contains(nt, name) {
			filtered = append(filtered, it)
		}
	}
	if len(filtered) > 0 {
		all = filtered
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].exact != all[j].exact {
			return all[i].exact
		}
		if all[i].year != all[j].year {
			return all[i].year > all[j].year
		}
		return all[i].order < all[j].order
	})
	if len(all) > 36 {
		all = all[:36]
	}
	for _, it := range all {
		out.Data = append(out.Data, it.item)
	}
	return out, nil
}

// ---- 详情 / 剧集 / 播放线路 ----

type movieRating struct {
	Site  string  `json:"site,omitempty"`
	Score float64 `json:"score,omitempty"`
	Count int     `json:"count,omitempty"`
}

type movieDetailJSON struct {
	ID            uint32        `json:"id"`
	Title         string        `json:"title"`
	Titles        []string      `json:"titles"`
	Image         string        `json:"image"`
	Airdate       int64         `json:"airdate,omitempty"`
	Lang          string        `json:"lang,omitempty"`
	Region        []string      `json:"region"`
	Genres        []string      `json:"genres"`
	Marks         []any         `json:"marks"`
	Rating        []movieRating `json:"rating"`
	Sites         []any         `json:"sites"`
	Overview      string        `json:"overview"`
	Taglines      string        `json:"taglines"`
	Episode       uint32        `json:"episode"`
	EpisodesTotal uint32        `json:"episodes_total"`
	Status        string        `json:"status"`
}

func parseScore(v cmsVod) (float64, bool) {
	raw := strings.TrimSpace(string(v.VodDouban))
	if raw == "" || raw == "0" || raw == "0.0" {
		raw = strings.TrimSpace(string(v.VodScore))
	}
	if raw == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	return f, true
}

func buildMovieDetail(encodedID int, v cmsVod) movieDetailJSON {
	title := strings.TrimSpace(v.VodName)
	overview := cleanHTML(v.VodContent)
	if overview == "" {
		overview = cleanHTML(v.VodBlurb)
	}
	overview = truncateRunes(overview, 600)
	genres := make([]string, 0, 4)
	seenGenre := map[string]bool{}
	addGenre := func(g string) {
		g = strings.TrimSpace(g)
		if g == "" || g == "0" || seenGenre[g] {
			return
		}
		seenGenre[g] = true
		genres = append(genres, g)
	}
	addGenre(v.TypeName)
	for _, g := range splitClean(v.VodClass) {
		addGenre(g)
	}
	if len(genres) > 4 {
		genres = genres[:4]
	}
	titles := make([]string, 0, 3)
	for _, t := range splitClean(v.VodSub) {
		if normalizeTitle(t) != normalizeTitle(title) {
			titles = append(titles, t)
		}
		if len(titles) >= 3 {
			break
		}
	}
	areas := splitClean(string(v.VodArea))
	if len(areas) > 2 {
		areas = areas[:2]
	}
	var rating []movieRating
	if score, ok := parseScore(v); ok {
		site := "评分"
		if strings.TrimSpace(string(v.VodDouban)) != "" && strings.TrimSpace(string(v.VodDouban)) != "0" {
			site = "豆瓣"
		}
		rating = []movieRating{{Site: site, Score: score}}
	}
	tagParts := make([]string, 0, 2)
	if d := strings.TrimSpace(cleanHTML(v.VodDirector)); d != "" {
		tagParts = append(tagParts, "导演："+truncateRunes(d, 40))
	}
	if a := strings.TrimSpace(cleanHTML(v.VodActor)); a != "" {
		tagParts = append(tagParts, "主演："+truncateRunes(a, 70))
	}
	return movieDetailJSON{
		ID:            uint32(encodedID),
		Title:         title,
		Titles:        titles,
		Image:         strings.TrimSpace(v.VodPic),
		Airdate:       parseYearMillis(string(v.VodYear)),
		Lang:          strings.TrimSpace(string(v.VodLang)),
		Region:        areas,
		Genres:        genres,
		Marks:         []any{},
		Rating:        rating,
		Sites:         []any{},
		Overview:      overview,
		Taglines:      strings.Join(tagParts, " · "),
		Episode:       1,
		EpisodesTotal: 1,
		Status:        strings.TrimSpace(v.VodRemarks),
	}
}

func (s *server) movieDetail(ctx context.Context, encodedID int) (movieDetailJSON, error) {
	src, vodID, ok := decodeMovieID(encodedID)
	if !ok {
		return movieDetailJSON{}, &upError{status: http.StatusBadRequest, msg: "无效的影片 id"}
	}
	v, err := s.fetchMovieByID(ctx, src, vodID)
	if err != nil {
		return movieDetailJSON{}, err
	}
	if strings.TrimSpace(v.VodName) == "" {
		return movieDetailJSON{}, &upError{status: http.StatusNotFound, msg: "未找到该影片"}
	}
	return buildMovieDetail(encodedID, v), nil
}

func (s *server) movieEpisodes(ctx context.Context, encodedID int) (EpisodeList, error) {
	detail, err := s.movieDetail(ctx, encodedID)
	if err != nil {
		return EpisodeList{Data: []EpisodeItem{}}, err
	}
	return EpisodeList{Data: []EpisodeItem{{
		Status:   true,
		Sort:     1,
		Airdate:  float64(detail.Airdate),
		Image:    detail.Image,
		Title:    "正片",
		Overview: detail.Status,
	}}}, nil
}

func parseCMSPlayLines(src movieSource, v cmsVod) []VodItem {
	if strings.TrimSpace(v.VodPlayURL) == "" {
		return nil
	}
	froms := strings.Split(v.VodPlayFrom, "$$$")
	groups := strings.Split(v.VodPlayURL, "$$$")
	out := make([]VodItem, 0, 4)
	seen := map[string]bool{}
	for gi, group := range groups {
		from := ""
		if gi < len(froms) {
			from = strings.TrimSpace(froms[gi])
		}
		for _, chunk := range strings.Split(group, "#") {
			chunk = strings.TrimSpace(chunk)
			if chunk == "" {
				continue
			}
			caption := from
			rawURL := chunk
			if idx := strings.Index(chunk, "$"); idx >= 0 {
				caption = strings.TrimSpace(chunk[:idx])
				rawURL = strings.TrimSpace(chunk[idx+1:])
			}
			if rawURL == "" || seen[rawURL] {
				continue
			}
			if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
				continue
			}
			lower := strings.ToLower(rawURL)
			// 资源站有些线路给的是网页分享页而非视频直链，播放器播不了，只保留直链。
			if strings.Contains(lower, "/share/") {
				continue
			}
			isHLS := strings.Contains(lower, ".m3u8")
			isMP4 := strings.Contains(lower, ".mp4")
			if !isHLS && !isMP4 {
				continue
			}
			seen[rawURL] = true
			label := src.name
			if caption != "" {
				label += " · " + caption
			}
			typ := "mp4"
			if isHLS {
				typ = "hls"
			}
			out = append(out, VodItem{
				URL:     rawURL,
				RawURL:  rawURL,
				Sort:    uint32(len(out) + 1),
				Type:    typ,
				Caption: label,
			})
		}
	}
	return out
}

func (s *server) movieVod(ctx context.Context, encodedID int) (VodList, error) {
	src, vodID, ok := decodeMovieID(encodedID)
	if !ok {
		return VodList{Data: []VodItem{}}, &upError{status: http.StatusBadRequest, msg: "无效的影片 id"}
	}
	primary, err := s.fetchMovieByID(ctx, src, vodID)
	if err != nil {
		return VodList{Data: []VodItem{}}, err
	}
	type sourceDetail struct {
		src movieSource
		v   cmsVod
	}
	details := []sourceDetail{{src: src, v: primary}}

	// 同名影片在其它资源站往往有备用线路：并发查非凡 / 百度，全部并入线路列表，
	// 播放器遇到死线时可以自动切换。
	title := strings.TrimSpace(primary.VodName)
	if title != "" {
		type altResult struct {
			sd sourceDetail
			ok bool
		}
		alts := make(chan altResult, len(movieSources))
		var wg sync.WaitGroup
		for _, candidate := range movieSources {
			if candidate.idx == src.idx || candidate.key == "wujin" {
				continue
			}
			wg.Add(1)
			go func(candidate movieSource) {
				defer wg.Done()
				reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				list, serr := s.searchCMS(reqCtx, candidate, title)
				if serr != nil {
					alts <- altResult{}
					return
				}
				matched, found := pickExactVod(list, title)
				if !found {
					alts <- altResult{}
					return
				}
				detail, derr := s.fetchMovieByID(reqCtx, candidate, int(matched.VodID))
				if derr != nil {
					alts <- altResult{}
					return
				}
				alts <- altResult{sd: sourceDetail{src: candidate, v: detail}, ok: true}
			}(candidate)
		}
		go func() {
			wg.Wait()
			close(alts)
		}()
		for alt := range alts {
			if alt.ok {
				details = append(details, alt.sd)
			}
		}
	}

	lines := make([]VodItem, 0, 8)
	seen := map[string]bool{}
	for _, d := range details {
		for _, line := range parseCMSPlayLines(d.src, d.v) {
			if seen[line.URL] {
				continue
			}
			seen[line.URL] = true
			line.Sort = uint32(len(lines) + 1)
			lines = append(lines, line)
			if len(lines) >= 12 {
				break
			}
		}
		if len(lines) >= 12 {
			break
		}
	}
	if len(lines) == 0 {
		return VodList{Data: []VodItem{}}, &upError{status: http.StatusNotFound, msg: "暂无可播放线路"}
	}
	return VodList{Data: lines}, nil
}

// ---- HTTP 路由 ----

func (s *server) writeMovieHot(w http.ResponseWriter, r *http.Request) {
	page := 1
	if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 50 {
			httpx.Fail(w, http.StatusBadRequest, "无效的页码")
			return
		}
		page = n
	}
	s.cached(w, r, fmt.Sprintf("movies:hot:%d", page), movieSearchTTL, func(ctx context.Context) (any, error) {
		return s.moviesHot(ctx, page)
	})
}

func (s *server) writeMovieSearch(w http.ResponseWriter, r *http.Request) {
	kw := strings.TrimSpace(r.URL.Query().Get("keyword"))
	if kw == "" {
		writeRawData(w, []byte(`{"data":[],"prev":0,"next":0}`))
		return
	}
	s.cached(w, r, "movies:search", movieSearchTTL, func(ctx context.Context) (any, error) {
		return s.moviesSearch(ctx, kw)
	})
}

func (s *server) writeMovieDetail(w http.ResponseWriter, r *http.Request, id int) {
	s.cached(w, r, fmt.Sprintf("movies:detail:%d", id), 6*time.Hour, func(ctx context.Context) (any, error) {
		return s.movieDetail(ctx, id)
	})
}

func (s *server) writeMovieEpisodes(w http.ResponseWriter, r *http.Request, id int) {
	s.cached(w, r, fmt.Sprintf("movies:episodes:%d", id), 6*time.Hour, func(ctx context.Context) (any, error) {
		return s.movieEpisodes(ctx, id)
	})
}

func (s *server) writeMovieVod(w http.ResponseWriter, r *http.Request, id int) {
	s.cached(w, r, fmt.Sprintf("movies:vod:%d", id), 10*time.Minute, func(ctx context.Context) (any, error) {
		return s.movieVod(ctx, id)
	})
}

// serveMovieBangumi 让 App 继续用 /ac/api/bangumi/{id} 这一套番剧接口访问电影，
// 详情、选集、线路、弹幕、相关的数据形状与 AniCh 保持一致。
func (s *server) serveMovieBangumi(w http.ResponseWriter, r *http.Request, id int, parts []string) {
	switch {
	case len(parts) == 1:
		s.writeMovieDetail(w, r, id)
	case len(parts) == 2 && parts[1] == "episodes":
		s.writeMovieEpisodes(w, r, id)
	case len(parts) == 3 && parts[1] == "vod":
		ep, err := strconv.Atoi(parts[2])
		if err != nil || ep < 1 || ep > 1 {
			httpx.Fail(w, http.StatusBadRequest, "无效的集数")
			return
		}
		s.writeMovieVod(w, r, id)
	case len(parts) == 2 && parts[1] == "related":
		writeRawData(w, []byte(`{"data":[]}`))
	case len(parts) == 2 && parts[1] == "persons":
		writeRawData(w, []byte(`{"data":[]}`))
	case len(parts) == 2 && parts[1] == "characters":
		writeRawData(w, []byte(`{"data":[]}`))
	case len(parts) == 2 && parts[1] == "danmaku":
		writeRawData(w, []byte(`{"data":[],"skip":0}`))
	default:
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
	}
}
