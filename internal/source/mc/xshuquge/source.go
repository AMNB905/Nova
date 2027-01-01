// Package xshuquge implements crawler.Source for www.xshuquge.info (书趣阁).
package xshuquge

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
	defaultBaseURL    = "http://www.xshuquge.info"
	defaultSourceID   = "xshuquge"
	defaultSourceName = "书趣阁"
	browserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	searchToken = "6445266503022880974"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 16 << 20
	maxChapterBytes = 8 << 20
)

var (
	bookPathRE         = regexp.MustCompile(`^/txt/(\d+)(?:/|/index\.html)?$`)
	chapterPathRE      = regexp.MustCompile(`^/txt/(\d+)/(\d+)\.html$`)
	relativeChapterRE  = regexp.MustCompile(`^(?:\./)?(\d+)\.html$`)
	numberedTitleRE    = regexp.MustCompile(`^第[0-9零〇一二三四五六七八九十百千万两]+章`)
	arabicNumberRE     = regexp.MustCompile(`^第\s*(\d+)\s*章`)
	nonStoryNumberedRE = regexp.MustCompile(`上架感言|完本感言|请假条|更新通知|停更通知|公告`)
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
		return nil, fmt.Errorf("%w: invalid xshuquge base URL %q", crawler.ErrInvalidArgument, baseURL)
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
	for _, host := range []string{"xshuquge.info", "www.xshuquge.info", "wap.xshuquge.info"} {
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
	if m := chapterPathRE.FindStringSubmatch(u.Path); len(m) == 3 {
		return crawler.Ref{
			SourceID:  s.id,
			BookID:    m[1],
			ChapterID: m[2],
			URL:       s.baseURL + "/txt/" + m[1] + "/" + m[2] + ".html",
		}, true
	}
	if m := bookPathRE.FindStringSubmatch(u.Path); len(m) == 2 {
		return crawler.Ref{
			SourceID: s.id,
			BookID:   m[1],
			URL:      s.baseURL + "/txt/" + m[1] + "/index.html",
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
	form.Set("s", searchToken)
	form.Set("searchkey", keyword)
	resp, err := s.client.Fetch(ctx, crawler.Request{
		Method: http.MethodPost,
		URL:    s.baseURL + "/search.php",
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

func (s *Source) parseSearchResults(body []byte) ([]crawler.Book, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("xshuquge: parse search page: %w", err)
	}
	items := make([]crawler.Book, 0, 20)
	seen := make(map[string]struct{})
	doc.Find(".bookbox").Each(func(_ int, box *goquery.Selection) {
		link := box.Find("h4.bookname a").First()
		href := strings.TrimSpace(link.AttrOr("href", ""))
		bookID := bookIDFromHref(href)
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
		category := cleanText(box.Find(".cat").First().Text())
		category = trimPrefixAny(category, "分类：", "分类:")
		author := cleanText(box.Find(".author").First().Text())
		author = trimPrefixAny(author, "作者：", "作者:")
		items = append(items, crawler.Book{
			SourceID: s.id,
			ID:       bookID,
			Kind:     crawler.KindNovel,
			Title:    title,
			Author:   author,
			Language: "zh",
			URL:      s.baseURL + "/txt/" + bookID + "/index.html",
			Tags:     tagList(category),
		})
	})
	return items, nil
}

func bookIDFromHref(href string) string {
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
		return nil, fmt.Errorf("%w: invalid xshuquge book id %q", crawler.ErrInvalidArgument, bookID)
	}
	bookURL := s.baseURL + "/txt/" + bookID + "/index.html"
	body, err := s.fetchPage(ctx, bookURL, s.baseURL+"/", maxBookBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("xshuquge: parse book page: %w", err)
	}
	meta := func(property string) string {
		return cleanText(doc.Find(fmt.Sprintf(`meta[property="%s"]`, property)).First().AttrOr("content", ""))
	}
	title := meta("og:novel:book_name")
	if title == "" {
		title = cleanText(doc.Find("h1").First().Text())
	}
	if title == "" {
		title = bookID
	}
	author := meta("og:novel:author")
	status := meta("og:novel:status")
	category := meta("og:novel:category")
	description := meta("og:description")
	if description == "" {
		description = cleanText(doc.Find("#intro").First().Text())
	}
	cover := s.absURL(meta("og:image"))

	entries := parseChapterEntries(doc, bookID)
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: xshuquge book %q has no chapters", crawler.ErrNotFound, bookID)
	}
	entries = normalizeChapterEntries(entries)
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: xshuquge book %q has no chapters", crawler.ErrNotFound, bookID)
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
			URL:    s.baseURL + "/txt/" + bookID + "/" + entry.id + ".html",
		})
	}
	book := &crawler.Book{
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
	}
	return book, nil
}

type chapterEntry struct {
	id    string
	title string
}

func parseChapterEntries(doc *goquery.Document, bookID string) []chapterEntry {
	links := doc.Find(".listmain a[href]")
	if links.Length() == 0 {
		links = doc.Find("a[href]")
	}
	byID := make(map[string]string)
	links.Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if href == "" {
			return
		}
		u, err := url.Parse(href)
		if err != nil {
			return
		}
		chapterID := ""
		if m := chapterPathRE.FindStringSubmatch(u.Path); len(m) == 3 && m[1] == bookID {
			chapterID = m[2]
		} else if m := relativeChapterRE.FindStringSubmatch(u.Path); len(m) == 2 {
			chapterID = m[1]
		}
		if chapterID == "" {
			return
		}
		name := cleanText(a.Text())
		if name == "" {
			name = cleanText(a.AttrOr("title", ""))
		}
		if existing, ok := byID[chapterID]; !ok || existing == "" {
			byID[chapterID] = name
		}
	})
	if len(byID) == 0 {
		return nil
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, _ := strconv.ParseInt(ids[i], 10, 64)
		b, _ := strconv.ParseInt(ids[j], 10, 64)
		if a != b {
			return a < b
		}
		return ids[i] < ids[j]
	})
	entries := make([]chapterEntry, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, chapterEntry{id: id, title: strings.TrimSpace(byID[id])})
	}
	return entries
}

// normalizeChapterEntries drops site notices (and numbered notices such as
// 上架感言) so the catalog only contains readable story chapters. Some books
// number an 上架感言 as a chapter; when such an entry is dropped, the chapter
// numbers after it are shifted back so the catalog matches the official
// numbering.
func normalizeChapterEntries(entries []chapterEntry) []chapterEntry {
	numbered := 0
	for _, entry := range entries {
		if numberedTitleRE.MatchString(entry.title) {
			numbered++
		}
	}
	if numbered == 0 {
		return entries
	}
	var removedNumbers []int
	kept := make([]chapterEntry, 0, numbered)
	for _, entry := range entries {
		title := entry.title
		if !numberedTitleRE.MatchString(title) {
			continue
		}
		if nonStoryNumberedRE.MatchString(title) {
			if m := arabicNumberRE.FindStringSubmatch(title); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					removedNumbers = append(removedNumbers, n)
				}
			}
			continue
		}
		if len(removedNumbers) > 0 {
			if m := arabicNumberRE.FindStringSubmatch(title); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					drop := 0
					for _, removed := range removedNumbers {
						if removed < n {
							drop++
						}
					}
					if drop > 0 {
						title = strings.Replace(title, m[0], fmt.Sprintf("第%d章", n-drop), 1)
					}
				}
			}
		}
		entry.title = title
		kept = append(kept, entry)
	}
	if len(kept) == 0 {
		return entries
	}
	return kept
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
		return nil, fmt.Errorf("%w: invalid xshuquge book/chapter id %q/%q", crawler.ErrInvalidArgument, bookID, chapterID)
	}
	chapterURL := s.baseURL + "/txt/" + bookID + "/" + chapterID + ".html"
	body, err := s.fetchPage(ctx, chapterURL, s.baseURL+"/txt/"+bookID+"/index.html", maxChapterBytes)
	if err != nil {
		return nil, err
	}
	text, title, err := s.parseChapterPage(body)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = title
	}
	return &crawler.ChapterContent{Chapter: chapter, Text: text}, nil
}

func (s *Source) parseChapterPage(body []byte) (string, string, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return "", "", fmt.Errorf("xshuquge: parse chapter page: %w", err)
	}
	title := cleanText(doc.Find("h1").First().Text())
	content := doc.Find("#content").First()
	if content.Length() == 0 {
		content = doc.Find(".showtxt").First()
	}
	if content.Length() == 0 {
		return "", title, fmt.Errorf("%w: xshuquge chapter content not found", crawler.ErrNotFound)
	}
	content.Find("script, style, #center_tip, .center_tip, a").Remove()
	raw, err := content.Html()
	if err != nil {
		return "", title, err
	}
	replacer := strings.NewReplacer(
		"<br>", "\n", "<br/>", "\n", "<br />", "\n", "<BR>", "\n", "<BR/>", "\n", "<BR />", "\n",
		"</p>", "\n", "</P>", "\n", "</div>", "\n", "</DIV>", "\n",
	)
	raw = replacer.Replace(raw)
	textDoc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		return "", title, err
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
	text := strings.TrimSpace(strings.Join(cleaned, "\n"))
	if text == "" {
		return "", title, fmt.Errorf("%w: xshuquge chapter is empty", crawler.ErrNotFound)
	}
	return text, title, nil
}

func isJunkLine(line string) bool {
	lower := strings.ToLower(line)
	if strings.Contains(line, "请记住本书首发域名") || strings.Contains(line, "书趣阁手机版阅读网址") || strings.Contains(line, "最新网址：") || strings.Contains(line, "最新网址:") {
		return true
	}
	if (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) && strings.Contains(lower, "xshuquge") {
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
	return nil, fmt.Errorf("%w: xshuquge is a novel source", crawler.ErrUnsupported)
}

func (s *Source) absURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		raw = "http:" + raw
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
