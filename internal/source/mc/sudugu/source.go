// Package sudugu implements crawler.Source for www.sudugu.cc (速读谷).
//
// 速读谷把较长章节拆成多个分页（4591498.html、4591498_2.html ...），正文在
// div.con 中且干净完整；Chapter 会自动跟随“下一页”把同一章的所有分页合并。
package sudugu

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.sudugu.cc"
	defaultSourceID   = "sudugu"
	defaultSourceName = "速读谷"
	browserUserAgent  = "Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 16 << 20
	maxChapterBytes = 8 << 20
	maxChapterPages = 20
)

var (
	bookPathRE      = regexp.MustCompile(`^/(\d+)/?$`)
	chapterPathRE   = regexp.MustCompile(`^/(\d+)/(\d+)(?:_(\d+))?\.html$`)
	numberedTitleRE = regexp.MustCompile(`^第\s*[0-9零〇一二三四五六七八九十百千万两]+\s*[章、]`)
	pageSuffixRE    = regexp.MustCompile(`\s*[（(]\s*\d+\s*/\s*\d+\s*[)）]\s*$`)
	urlJunkHostRE   = regexp.MustCompile(`(?i)sudugu|deqixs`)
)

type Options struct {
	ID      string
	Name    string
	BaseURL string
	Client  *crawler.HTTPClient
}

type Source struct {
	id         string
	name       string
	baseURL    string
	client     *crawler.HTTPClient
	descriptor crawler.Descriptor
}

var _ crawler.Source = (*Source)(nil)

func New(opts Options) (*Source, error) {
	if strings.TrimSpace(opts.ID) == "" {
		opts.ID = defaultSourceID
	}
	if strings.TrimSpace(opts.Name) == "" {
		opts.Name = defaultSourceName
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("%w: invalid sudugu base URL %q", crawler.ErrInvalidArgument, baseURL)
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   browserUserAgent,
			MinInterval: 200 * time.Millisecond,
			Retries:     1,
			Timeout:     45 * time.Second,
		})
	}
	hosts := []string{parsed.Hostname()}
	for _, host := range []string{
		"sudugu.cc", "www.sudugu.cc", "m.sudugu.cc",
		"suduguu.com", "www.suduguu.com",
		"sudugu520.com", "www.sudugu520.com",
		"deqixs.org", "www.deqixs.org",
		"deqixss.com", "www.deqixss.com",
	} {
		if !containsFold(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return &Source{
		id:      opts.ID,
		name:    opts.Name,
		baseURL: baseURL,
		client:  opts.Client,
		descriptor: crawler.Descriptor{
			ID:      opts.ID,
			Name:    opts.Name,
			Kind:    crawler.KindNovel,
			BaseURL: baseURL,
			Hosts:   hosts,
			Capabilities: crawler.Capabilities{
				Search:     true,
				ResolveURL: true,
			},
		},
	}, nil
}

func (s *Source) Descriptor() crawler.Descriptor { return s.descriptor }

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func (s *Source) ownsHost(host string) bool {
	for _, candidate := range s.descriptor.Hosts {
		if strings.EqualFold(host, candidate) {
			return true
		}
	}
	return false
}

func (s *Source) ResolveURL(rawURL string) (crawler.Ref, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return crawler.Ref{}, false
	}
	if !s.ownsHost(u.Hostname()) {
		return crawler.Ref{}, false
	}
	if m := chapterPathRE.FindStringSubmatch(u.Path); len(m) == 4 {
		return crawler.Ref{
			SourceID:  s.id,
			BookID:    m[1],
			ChapterID: m[2],
			URL:       s.baseURL + "/" + m[1] + "/" + m[2] + ".html",
		}, true
	}
	if m := bookPathRE.FindStringSubmatch(u.Path); len(m) == 2 {
		return crawler.Ref{
			SourceID: s.id,
			BookID:   m[1],
			URL:      s.baseURL + "/" + m[1] + "/",
		}, true
	}
	return crawler.Ref{}, false
}

func (s *Source) Search(ctx context.Context, q crawler.SearchQuery) (crawler.SearchResult, error) {
	keyword := strings.TrimSpace(q.Keyword)
	if keyword == "" {
		return crawler.SearchResult{}, fmt.Errorf("%w: keyword is empty", crawler.ErrInvalidArgument)
	}
	page := q.Page
	if page <= 0 {
		page = 1
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if !containsHan(keyword) {
		return crawler.SearchResult{Page: page}, nil
	}
	form := url.Values{}
	form.Set("searchkey", keyword)
	form.Set("searchtype", "articlename")
	form.Set("action", "login")
	resp, err := s.client.Fetch(ctx, crawler.Request{
		Method: http.MethodPost,
		URL:    s.baseURL + "/modules/article/search.php",
		Headers: map[string]string{
			"Accept":       "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Content-Type": "application/x-www-form-urlencoded",
			"Referer":      s.baseURL + "/",
			"User-Agent":   browserUserAgent,
		},
		Body: []byte(form.Encode()),
	}, maxSearchBytes)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	items, err := s.parseSearchResults(resp.Body)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	if len(items) > limit {
		items = items[:limit]
	}
	return crawler.SearchResult{Items: items, Page: page, HasMore: len(items) >= limit}, nil
}

// parseSearchResults handles both the result list (h3 links) and the single
// exact-match response, which is the book detail page itself (h1 link).
func (s *Source) parseSearchResults(body []byte) ([]crawler.Book, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("sudugu: parse search page: %w", err)
	}
	items := make([]crawler.Book, 0, 20)
	seen := make(map[string]struct{})
	doc.Find("div.item").Each(func(_ int, box *goquery.Selection) {
		link := box.Find(".itemtxt h3 a[href]").First()
		if link.Length() == 0 {
			link = box.Find(".itemtxt h1 a[href]").First()
		}
		href := strings.TrimSpace(link.AttrOr("href", ""))
		bookID := s.bookIDFromHref(href)
		if bookID == "" {
			return
		}
		if _, exists := seen[bookID]; exists {
			return
		}
		seen[bookID] = struct{}{}
		title := cleanText(link.Text())
		if title == "" {
			title = cleanText(link.AttrOr("title", ""))
		}
		author := ""
		box.Find(".itemtxt li").Each(func(_ int, li *goquery.Selection) {
			text := cleanText(li.Text())
			if strings.HasPrefix(text, "作者：") || strings.HasPrefix(text, "作者:") {
				author = trimPrefixAny(text, "作者：", "作者:")
			}
		})
		if author == "" {
			author = trimPrefixAny(cleanText(box.Find(`a[href*="authorarticle"]`).First().Text()), "作者：", "作者:")
		}
		description := trimPrefixAny(cleanText(box.Find(".itemtxt p").First().Text()), "简介：", "简介:")
		items = append(items, crawler.Book{
			SourceID:    s.id,
			ID:          bookID,
			Kind:        crawler.KindNovel,
			Title:       title,
			Author:      author,
			Language:    "zh",
			Description: description,
			URL:         s.baseURL + "/" + bookID + "/",
		})
	})
	return items, nil
}

func (s *Source) bookIDFromHref(href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if m := bookPathRE.FindStringSubmatch(u.Path); len(m) == 2 {
		return m[1]
	}
	return ""
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !isDigits(bookID) {
		return nil, fmt.Errorf("%w: invalid sudugu book id %q", crawler.ErrInvalidArgument, bookID)
	}
	bookURL := s.baseURL + "/" + bookID + "/"
	body, err := s.fetchPage(ctx, bookURL, s.baseURL+"/", maxBookBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("sudugu: parse book page: %w", err)
	}
	meta := func(property string) string {
		return cleanText(doc.Find(fmt.Sprintf(`meta[property="%s"]`, property)).First().AttrOr("content", ""))
	}
	title := cleanText(doc.Find(".itemtxt h1 a").First().Text())
	if title == "" {
		title = meta("og:novel:book_name")
	}
	if title == "" {
		title = cleanText(doc.Find("h1").First().Text())
	}
	if title == "" {
		title = bookID
	}
	author := trimPrefixAny(cleanText(doc.Find(`a[href*="authorarticle"]`).First().Text()), "作者：", "作者:")
	if author == "" {
		author = meta("og:novel:author")
	}
	status := meta("og:novel:status")
	category := meta("og:novel:category")
	description := cleanText(doc.Find(".des").First().Text())
	if description == "" {
		description = meta("og:description")
	}
	if description == "" {
		description = cleanText(doc.Find("#intro").First().Text())
	}
	cover := doc.Find(".item img").First().AttrOr("src", "")
	if cover == "" {
		cover = meta("og:image")
	}
	cover = s.absURL(cover)

	entries := parseChapterEntries(doc, bookID)
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: sudugu book %q has no chapters", crawler.ErrNotFound, bookID)
	}
	chapters := make([]crawler.Chapter, 0, len(entries))
	for i, entry := range entries {
		name := strings.TrimSpace(entry.title)
		if name == "" {
			name = "第" + entry.id + "章"
		}
		chapters = append(chapters, crawler.Chapter{
			ID:     entry.id,
			Title:  name,
			Number: float64(i + 1),
			URL:    s.baseURL + "/" + bookID + "/" + entry.id + ".html",
		})
	}
	return &crawler.Book{
		SourceID:    s.id,
		ID:          bookID,
		Kind:        crawler.KindNovel,
		Title:       title,
		Author:      author,
		Language:    "zh",
		Description: description,
		CoverURL:    cover,
		URL:         bookURL,
		Status:      status,
		Chapters:    chapters,
		Tags:        tagList(category),
	}, nil
}

type chapterEntry struct {
	id    string
	title string
}

func parseChapterEntries(doc *goquery.Document, bookID string) []chapterEntry {
	collect := func(sel string) []chapterEntry {
		entries := make([]chapterEntry, 0, 32)
		seen := make(map[string]struct{})
		doc.Find(sel).Each(func(_ int, a *goquery.Selection) {
			href := strings.TrimSpace(a.AttrOr("href", ""))
			if href == "" {
				return
			}
			u, err := url.Parse(href)
			if err != nil {
				return
			}
			m := chapterPathRE.FindStringSubmatch(u.Path)
			if len(m) != 4 || m[1] != bookID || m[3] != "" {
				return
			}
			if _, dup := seen[m[2]]; dup {
				return
			}
			seen[m[2]] = struct{}{}
			name := cleanText(a.Text())
			if name == "" {
				name = cleanText(a.AttrOr("title", ""))
			}
			entries = append(entries, chapterEntry{id: m[2], title: strings.TrimSpace(name)})
		})
		return entries
	}

	lists := collect("#list li a[href], .dir li a[href]")
	if len(lists) == 0 {
		lists = collect("a[href]")
	}
	if len(lists) == 0 {
		return nil
	}
	// 速读谷的“最新章节”区块（.itemtxt ul）会先于完整目录出现，最新一两章
	// 有时只在这里出现而还没写进 #list；把缺失章节按 ID 升序补到末尾。
	latest := collect(".itemtxt ul li a[href]")
	if len(latest) > 0 {
		have := make(map[string]struct{}, len(lists))
		for _, entry := range lists {
			have[entry.id] = struct{}{}
		}
		missing := make([]chapterEntry, 0, len(latest))
		for _, entry := range latest {
			if _, ok := have[entry.id]; !ok {
				missing = append(missing, entry)
			}
		}
		sort.Slice(missing, func(i, j int) bool {
			a, _ := strconv.ParseInt(missing[i].id, 10, 64)
			b, _ := strconv.ParseInt(missing[j].id, 10, 64)
			if a != b {
				return a < b
			}
			return missing[i].id < missing[j].id
		})
		lists = append(lists, missing...)
	}
	if len(lists) > 0 {
		return lists
	}
	return nil
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	bookID := strings.TrimSpace(ref.BookID)
	chapterID := strings.TrimSpace(chapter.ID)
	if strings.TrimSpace(chapter.URL) != "" {
		if resolved, ok := s.ResolveURL(chapter.URL); ok {
			if bookID == "" {
				bookID = resolved.BookID
			}
			if chapterID == "" {
				chapterID = resolved.ChapterID
			}
		}
	}
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !isDigits(bookID) || !isDigits(chapterID) {
		return nil, fmt.Errorf("%w: invalid sudugu book/chapter id %q/%q", crawler.ErrInvalidArgument, bookID, chapterID)
	}
	chapterURL := s.baseURL + "/" + bookID + "/" + chapterID + ".html"
	referer := s.baseURL + "/" + bookID + "/"
	pageURL := chapterURL
	visited := make(map[string]struct{})
	lines := make([]string, 0, 128)
	title := strings.TrimSpace(chapter.Title)
	for pageNo := 1; pageNo <= maxChapterPages; pageNo++ {
		if _, dup := visited[pageURL]; dup {
			break
		}
		visited[pageURL] = struct{}{}
		body, err := s.fetchPage(ctx, pageURL, referer, maxChapterBytes)
		if err != nil {
			return nil, err
		}
		pageLines, pageTitle, nextURL, err := s.parseChapterPage(body, pageURL)
		if err != nil {
			return nil, err
		}
		if title == "" {
			title = pageTitle
		}
		for _, line := range pageLines {
			if line == "" {
				continue
			}
			// The first line of every page is the chapter heading; it is not
			// part of the story body.
			if isChapterHeading(line, title, pageTitle) {
				continue
			}
			lines = append(lines, line)
		}
		if nextURL == "" {
			break
		}
		if resolved, ok := s.ResolveURL(nextURL); !ok || resolved.BookID != bookID || resolved.ChapterID != chapterID {
			break
		}
		pageURL = nextURL
	}
	text := strings.TrimSpace(strings.Join(lines, "\n"))
	if text == "" {
		return nil, fmt.Errorf("%w: sudugu chapter is empty", crawler.ErrNotFound)
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = title
	}
	return &crawler.ChapterContent{Chapter: chapter, Text: text}, nil
}

func isChapterHeading(line, title, pageTitle string) bool {
	line = cleanLine(line)
	if line == "" {
		return false
	}
	for _, candidate := range []string{title, pageTitle} {
		candidate = cleanLine(candidate)
		if candidate != "" && line == candidate {
			return true
		}
	}
	return false
}

// parseChapterPage returns cleaned lines, the page heading and the next-page
// URL (empty when this is the last page of the chapter).
func (s *Source) parseChapterPage(body []byte, pageURL string) ([]string, string, string, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, "", "", fmt.Errorf("sudugu: parse chapter page: %w", err)
	}
	title := cleanText(doc.Find(".submenu h1").First().Text())
	if idx := strings.LastIndex(title, ">"); idx >= 0 {
		title = strings.TrimSpace(title[idx+1:])
	}
	title = pageSuffixRE.ReplaceAllString(title, "")
	title = strings.TrimSpace(title)

	content := doc.Find(".con").First()
	if content.Length() == 0 {
		content = doc.Find("#content").First()
	}
	if content.Length() == 0 {
		return nil, title, "", fmt.Errorf("%w: sudugu chapter content not found", crawler.ErrNotFound)
	}
	content.Find("script, style, a").Remove()
	raw, err := content.Html()
	if err != nil {
		return nil, title, "", err
	}
	replacer := strings.NewReplacer(
		"<br>", "\n", "<br/>", "\n", "<br />", "\n", "<BR>", "\n", "<BR/>", "\n", "<BR />", "\n",
		"</p>", "\n", "</P>", "\n", "</div>", "\n", "</DIV>", "\n",
	)
	raw = replacer.Replace(raw)
	textDoc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		return nil, title, "", err
	}
	lines := strings.Split(html.UnescapeString(textDoc.Text()), "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		line = cleanLine(line)
		if line == "" || isJunkLine(line) {
			continue
		}
		cleaned = append(cleaned, line)
	}

	nextURL := ""
	doc.Find(".prenext a[href]").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		label := cleanText(a.Text())
		if label != "下一页" {
			return true
		}
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if href == "" {
			return false
		}
		base, err := url.Parse(pageURL)
		if err != nil {
			return false
		}
		ref, err := url.Parse(href)
		if err != nil {
			return false
		}
		nextURL = base.ResolveReference(ref).String()
		return false
	})
	return cleaned, title, nextURL, nil
}

func isJunkLine(line string) bool {
	if strings.Contains(line, "请记住本书首发域名") || strings.Contains(line, "手机版阅读网址") {
		return true
	}
	if strings.Contains(line, "最新网址：") || strings.Contains(line, "最新网址:") {
		return true
	}
	lower := strings.ToLower(line)
	if (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) && urlJunkHostRE.MatchString(lower) {
		return true
	}
	return false
}

func (s *Source) fetchPage(ctx context.Context, rawURL, referer string, maxBytes int64) ([]byte, error) {
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: rawURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    referer,
			"User-Agent": browserUserAgent,
		},
	}, maxBytes)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (s *Source) FetchPage(context.Context, crawler.Page) ([]byte, error) {
	return nil, fmt.Errorf("%w: sudugu is a novel source", crawler.ErrUnsupported)
}

func (s *Source) absURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	base, err := url.Parse(s.baseURL + "/")
	if err != nil {
		return raw
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return base.ResolveReference(ref).String()
}

func trimPrefixAny(raw string, prefixes ...string) string {
	raw = strings.TrimSpace(raw)
	for _, prefix := range prefixes {
		if strings.HasPrefix(raw, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(raw, prefix))
		}
	}
	return raw
}

func tagList(category string) []string {
	if category == "" {
		return nil
	}
	return []string{category}
}

func cleanText(raw string) string {
	raw = html.UnescapeString(raw)
	raw = strings.ReplaceAll(raw, "\u00a0", " ")
	return strings.Join(strings.Fields(raw), " ")
}

func cleanLine(raw string) string {
	raw = html.UnescapeString(raw)
	raw = strings.ReplaceAll(raw, "\u00a0", " ")
	raw = strings.ReplaceAll(raw, "\u3000", " ")
	return strings.TrimSpace(raw)
}

func isDigits(raw string) bool {
	if raw == "" {
		return false
	}
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func containsFold(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}
