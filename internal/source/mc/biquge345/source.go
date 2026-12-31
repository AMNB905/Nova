// Package biquge345 implements crawler.Source for xbiquge345.com.
//
// The site exposes a search form, a book page containing the full chapter
// list, and one HTML page per chapter. The adapter is deliberately specific:
// search uses POST, the contents live under ul.info, and chapter text lives
// under #txt with site advertisements mixed into the markup.
package biquge345

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.xbiquge345.com"
	defaultSourceID   = "biquge345"
	defaultSourceName = "笔趣阁345"
	sourceUserAgent   = "MediaCrawler/0.1 (Go; biquge345 source)"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 16 << 20
	maxChapterBytes = 4 << 20
)

var (
	bookPathRE    = regexp.MustCompile(`^/book/(\d+)/?$`)
	shuPathRE     = regexp.MustCompile(`^/shu/(\d+)/?$`)
	chapterPathRE = regexp.MustCompile(`^/chapter/(\d+)/(\d+)(?:_\d+)?\.html$`)
	inlineAdRE    = regexp.MustCompile(`(?i)m\.{2}com|xbiquge345\.com|biquge345\.com`)
)

// Options configures a biquge345 source. BaseURL, SearchAttempts, and
// SearchRetryDelay are overridable for tests and mirrors.
type Options struct {
	ID               string
	Name             string
	BaseURL          string
	Client           *crawler.HTTPClient
	SearchAttempts   int
	SearchRetryDelay time.Duration
}

type Source struct {
	id               string
	name             string
	baseURL          string
	client           *crawler.HTTPClient
	searchAttempts   int
	searchRetryDelay time.Duration
	descriptor       crawler.Descriptor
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
		return nil, fmt.Errorf("%w: invalid biquge345 base URL %q", crawler.ErrInvalidArgument, baseURL)
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   sourceUserAgent,
			MinInterval: 500 * time.Millisecond,
			Retries:     3,
			Timeout:     60 * time.Second,
		})
	}
	if opts.SearchAttempts <= 0 {
		// Keep a single attempt by default: retries sleep for the site's
		// 15-second search interval and make empty searches extremely slow.
		opts.SearchAttempts = 1
	}
	if opts.SearchRetryDelay <= 0 {
		// The site enforces a 15-second search interval and answers earlier
		// requests with an empty page containing only a JavaScript alert.
		opts.SearchRetryDelay = 16 * time.Second
	}

	hosts := []string{parsed.Hostname()}
	for _, host := range []string{"xbiquge345.com", "www.xbiquge345.com", "m.xbiquge345.com", "biquge345.com", "www.biquge345.com"} {
		if !containsFold(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return &Source{
		id:               opts.ID,
		name:             opts.Name,
		baseURL:          baseURL,
		client:           opts.Client,
		searchAttempts:   opts.SearchAttempts,
		searchRetryDelay: opts.SearchRetryDelay,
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
			URL:       s.baseURL + "/chapter/" + m[1] + "/" + m[2] + ".html",
		}, true
	}
	if m := bookPathRE.FindStringSubmatch(u.Path); len(m) == 2 {
		return crawler.Ref{
			SourceID: s.id,
			BookID:   m[1],
			URL:      s.baseURL + "/book/" + m[1] + "/",
		}, true
	}
	if m := shuPathRE.FindStringSubmatch(u.Path); len(m) == 2 {
		return crawler.Ref{
			SourceID: s.id,
			BookID:   m[1],
			URL:      s.baseURL + "/book/" + m[1] + "/",
		}, true
	}
	return crawler.Ref{}, false
}

func (s *Source) ownsHost(host string) bool {
	for _, candidate := range s.descriptor.Hosts {
		if strings.EqualFold(host, candidate) {
			return true
		}
	}
	return false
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
	if page > 1 {
		return crawler.SearchResult{Page: page}, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if !containsHan(keyword) {
		return crawler.SearchResult{Page: page}, nil
	}

	form := url.Values{}
	form.Set("type", "articlename")
	form.Set("s", keyword)
	form.Set("submit", "")
	body := []byte(form.Encode())

	var lastErr error
	for attempt := 0; attempt < s.searchAttempts; attempt++ {
		if attempt > 0 {
			if err := sleepContext(ctx, s.searchRetryDelay); err != nil {
				return crawler.SearchResult{}, err
			}
		}
		resp, err := s.client.Fetch(ctx, crawler.Request{
			Method: http.MethodPost,
			URL:    s.baseURL + "/s.php",
			Headers: map[string]string{
				"Accept":       "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
				"Content-Type": "application/x-www-form-urlencoded",
				"Referer":      s.baseURL + "/",
			},
			Body: body,
		}, maxSearchBytes)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return crawler.SearchResult{}, ctx.Err()
			}
			continue
		}
		items, err := parseSearchResults(resp.Body, s.baseURL, s.id)
		if err != nil {
			lastErr = err
			continue
		}
		if len(items) == 0 {
			lastErr = nil
			continue
		}
		if len(items) > limit {
			items = items[:limit]
		}
		return crawler.SearchResult{Items: items, Page: page}, nil
	}
	if lastErr != nil {
		return crawler.SearchResult{}, lastErr
	}
	return crawler.SearchResult{Page: page}, nil
}

func parseSearchResults(body []byte, baseURL, sourceID string) ([]crawler.Book, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("biquge345: parse search page: %w", err)
	}
	books := make([]crawler.Book, 0, 10)
	seen := make(map[string]struct{})
	doc.Find("ul.search li").Each(func(_ int, item *goquery.Selection) {
		link := item.Find(".name a").First()
		href, ok := link.Attr("href")
		if !ok {
			return
		}
		match := bookPathRE.FindStringSubmatch(strings.TrimSpace(href))
		if len(match) != 2 {
			return
		}
		id := match[1]
		if _, exists := seen[id]; exists {
			return
		}
		// The link text is the clean title. The title attribute on this site
		// appends "文章列表" (for example "大王饶命文章列表").
		title := cleanText(link.Text())
		if title == "" {
			if attr, ok := link.Attr("title"); ok {
				title = cleanText(strings.TrimSuffix(strings.TrimSpace(attr), "文章列表"))
			}
		}
		if title == "" {
			return
		}
		seen[id] = struct{}{}
		book := crawler.Book{
			SourceID: sourceID,
			ID:       id,
			Kind:     crawler.KindNovel,
			Title:    title,
			Author:   cleanText(item.Find(".zuo a").First().Text()),
			Language: "zh",
			URL:      absoluteURL(baseURL, "/book/"+id+"/"),
		}
		if category := cleanText(item.Find(".lei a").First().Text()); category != "" {
			book.Tags = []string{strings.Trim(category, "[]【】")}
		}
		books = append(books, book)
	})
	return books, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !digitsOnly(bookID) {
		return nil, fmt.Errorf("%w: invalid biquge345 book id %q", crawler.ErrInvalidArgument, bookID)
	}
	bookURL := s.baseURL + "/book/" + bookID + "/"
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: bookURL,
		Headers: map[string]string{
			"Accept":  "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
			"Referer": s.baseURL + "/",
		},
	}, maxBookBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return nil, fmt.Errorf("biquge345: parse book page: %w", err)
	}

	book := &crawler.Book{
		SourceID:    s.id,
		ID:          bookID,
		Kind:        crawler.KindNovel,
		Title:       firstNonEmpty(metaContent(doc, "og:novel:book_name"), metaContent(doc, "og:title"), cleanText(doc.Find("h1").First().Text())),
		Author:      firstNonEmpty(metaContent(doc, "og:novel:author"), cleanText(doc.Find(".x1 a").First().Text())),
		Language:    "zh",
		Description: firstNonEmpty(metaContent(doc, "og:description"), cleanText(doc.Find("#intro_pc").First().Text())),
		CoverURL:    absoluteURL(s.baseURL, metaContent(doc, "og:image")),
		URL:         bookURL,
		Status:      cleanText(metaContent(doc, "og:novel:status")),
	}
	if category := cleanText(metaContent(doc, "og:novel:category")); category != "" {
		book.Tags = []string{category}
	}
	if book.Title == "" {
		return nil, fmt.Errorf("%w: biquge345 book %s has no title", crawler.ErrNotFound, bookID)
	}

	seen := make(map[string]struct{})
	doc.Find("ul.info li a").Each(func(_ int, link *goquery.Selection) {
		href, ok := link.Attr("href")
		if !ok {
			return
		}
		match := chapterPathRE.FindStringSubmatch(strings.TrimSpace(href))
		if len(match) != 3 || match[1] != bookID {
			return
		}
		chapterID := match[2]
		if _, exists := seen[chapterID]; exists {
			return
		}
		title := cleanText(link.Text())
		if attr, ok := link.Attr("title"); ok && strings.TrimSpace(attr) != "" {
			title = cleanText(attr)
		}
		if title == "" {
			return
		}
		seen[chapterID] = struct{}{}
		book.Chapters = append(book.Chapters, crawler.Chapter{
			ID:     chapterID,
			Title:  title,
			Number: float64(len(book.Chapters) + 1),
			URL:    absoluteURL(s.baseURL, "/chapter/"+bookID+"/"+chapterID+".html"),
		})
	})
	if len(book.Chapters) == 0 {
		return nil, fmt.Errorf("%w: biquge345 book %s has no chapters", crawler.ErrNotFound, bookID)
	}
	return book, nil
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	bookID := strings.TrimSpace(ref.BookID)
	chapterID := strings.TrimSpace(chapter.ID)
	if chapterID == "" {
		chapterID = strings.TrimSpace(ref.ChapterID)
	}
	if !digitsOnly(bookID) || !digitsOnly(chapterID) {
		return nil, fmt.Errorf("%w: invalid biquge345 book/chapter id", crawler.ErrInvalidArgument)
	}
	chapterURL := s.baseURL + "/chapter/" + bookID + "/" + chapterID + ".html"
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: chapterURL,
		Headers: map[string]string{
			"Accept":  "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
			"Referer": s.baseURL + "/book/" + bookID + "/",
		},
	}, maxChapterBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return nil, fmt.Errorf("biquge345: parse chapter page: %w", err)
	}
	title := firstNonEmpty(cleanText(doc.Find("#neirong h1").First().Text()), cleanText(doc.Find("h1").First().Text()), chapter.Title)
	container := doc.Find("#txt").First()
	if container.Length() == 0 {
		container = doc.Find(".txt").First()
	}
	if container.Length() == 0 {
		return nil, fmt.Errorf("%w: biquge345 chapter %s has no text container", crawler.ErrNotFound, chapterID)
	}
	content, err := cleanChapterText(container, title)
	if err != nil {
		return nil, err
	}
	return &crawler.ChapterContent{
		Chapter: crawler.Chapter{
			ID:     chapterID,
			Title:  title,
			URL:    chapterURL,
			Number: chapter.Number,
		},
		Text: content,
	}, nil
}

func (s *Source) FetchPage(context.Context, crawler.Page) ([]byte, error) {
	return nil, fmt.Errorf("%w: biquge345 is a text source", crawler.ErrUnsupported)
}

func cleanChapterText(container *goquery.Selection, title string) (string, error) {
	node := container.Get(0)
	if node == nil {
		return "", fmt.Errorf("%w: biquge345 empty text container", crawler.ErrNotFound)
	}
	raw := nodeTextWithBreaks(node)
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	raw = strings.ReplaceAll(raw, "\u00a0", " ")
	compactTitle := strings.Join(strings.Fields(title), "")

	lines := make([]string, 0, 64)
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(html.UnescapeString(rawLine))
		if line == "" {
			continue
		}
		if isChapterErrorLine(line) {
			return "", fmt.Errorf("%w: biquge345 chapter error: %s", crawler.ErrNotFound, line)
		}
		if isAdLine(line) {
			continue
		}
		if compactTitle != "" && strings.Join(strings.Fields(line), "") == compactTitle {
			continue
		}
		line = strings.TrimSpace(inlineAdRE.ReplaceAllString(line, ""))
		line = strings.TrimSpace(strings.TrimSuffix(line, "&lt;"))
		line = stripTrailingScrapeNoise(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("%w: biquge345 chapter has no text", crawler.ErrNotFound)
	}
	return strings.Join(lines, "\n"), nil
}

// stripTrailingScrapeNoise removes the single decorative character that some
// chapters append after their first sentence (for example "教室中。&" or
// "网吧外。u"). Only a character immediately after sentence-ending punctuation
// is removed, so normal prose, closing quotes, ellipses and inline symbols are
// left untouched.
func stripTrailingScrapeNoise(line string) string {
	line = strings.TrimSpace(line)
	runes := []rune(line)
	if len(runes) < 2 {
		return line
	}
	last := len(runes) - 1
	if !endsSentenceAt(runes, last-1) {
		return line
	}
	if isPlausibleSentenceTail(runes[last]) {
		return line
	}
	return strings.TrimSpace(string(runes[:last]))
}

func endsSentenceAt(runes []rune, index int) bool {
	if index < 0 {
		return false
	}
	if isSentenceEnd(runes[index]) {
		return true
	}
	if index >= 1 && isClosingQuote(runes[index]) && isSentenceEnd(runes[index-1]) {
		return true
	}
	return false
}

func isSentenceEnd(r rune) bool {
	return strings.ContainsRune("。！？…", r)
}

func isClosingQuote(r rune) bool {
	return strings.ContainsRune("”’」』）】》〕〉", r)
}

func isPlausibleSentenceTail(r rune) bool {
	if unicode.Is(unicode.Han, r) || unicode.IsDigit(r) {
		return true
	}
	return strings.ContainsRune("。！？…，；：、”’」』）】》〕〉.!?;:)", r)
}

func nodeTextWithBreaks(root *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil {
			return
		}
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
			return
		}
		if node.Type == html.ElementNode {
			switch node.Data {
			case "br":
				b.WriteByte('\n')
				return
			case "p", "div":
				b.WriteByte('\n')
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if node.Type == html.ElementNode && (node.Data == "p" || node.Data == "div") {
			b.WriteByte('\n')
		}
	}
	walk(root)
	return b.String()
}

func isChapterErrorLine(line string) bool {
	for _, marker := range []string{
		"章节错误", "暂时看不了", "正在手打中", "请稍等片刻", "请点击下一页继续阅读",
	} {
		if strings.Contains(line, marker) {
			return true
		}
	}
	return false
}

func isAdLine(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{
		"一秒记住", "更新快，无弹窗", "笔趣阁小说网", "xbiquge345.com", "biquge345.com",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if line == "&lt;div&gt;" || line == "rg。rg" {
		return true
	}
	return false
}

func metaContent(doc *goquery.Document, key string) string {
	value, _ := doc.Find("meta[property='" + key + "']").First().Attr("content")
	if strings.TrimSpace(value) == "" {
		value, _ = doc.Find("meta[name='" + key + "']").First().Attr("content")
	}
	return cleanText(value)
}

func absoluteURL(baseURL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return href
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	return base.ResolveReference(ref).String()
}

func cleanText(value string) string {
	return strings.Join(strings.Fields(html.UnescapeString(value)), " ")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func digitsOnly(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func containsFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(value, target) {
			return true
		}
	}
	return false
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
