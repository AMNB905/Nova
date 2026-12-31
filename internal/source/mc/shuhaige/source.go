// Package shuhaige implements crawler.Source for www.shuhaige.net (书海阁).
package shuhaige

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.shuhaige.net"
	defaultSourceID   = "shuhaige"
	defaultSourceName = "书海阁"
	browserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 16 << 20
	maxChapterBytes = 4 << 20
)

var (
	bookPathRE    = regexp.MustCompile(`^/(\d+)/?$`)
	chapterPathRE = regexp.MustCompile(`^/(\d+)/(\d+)(?:_\d+)?\.html$`)
	chapterLinkRE = regexp.MustCompile(`^/(\d+)/(\d+)(?:_(\d+))?\.html$`)
	authorRE      = regexp.MustCompile(`作\s*者[：:]\s*(?:<[^>]*>\s*)*([^<\s]+)`)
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
		return nil, fmt.Errorf("%w: invalid shuhaige base URL %q", crawler.ErrInvalidArgument, baseURL)
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   browserUserAgent,
			MinInterval: 200 * time.Millisecond,
			Retries:     2,
			Timeout:     60 * time.Second,
		})
	}
	hosts := []string{parsed.Hostname()}
	for _, host := range []string{"shuhaige.net", "www.shuhaige.net", "m.shuhaige.net"} {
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
	form.Set("searchtype", "all")
	form.Set("searchkey", keyword)
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	cookie := "Hm_lpvt_3094b20ed277f38e8f9ac2b2b29d6263=" + now + "; Hm_lpvt_c3da01855456ad902664af23cc3254cb=" + now
	resp, err := s.client.Fetch(ctx, crawler.Request{
		Method: http.MethodPost,
		URL:    s.baseURL + "/search.html",
		Headers: map[string]string{
			"Accept":       "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       s.baseURL,
			"Referer":      s.baseURL + "/search.html",
			"Cookie":       cookie,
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
	return crawler.SearchResult{Items: items, Page: page}, nil
}

func (s *Source) parseSearchResults(body []byte) ([]crawler.Book, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("shuhaige: parse search page: %w", err)
	}
	items := make([]crawler.Book, 0, 10)
	seen := make(map[string]struct{})
	doc.Find("#sitembox dl").Each(func(_ int, dl *goquery.Selection) {
		link := dl.Find("h3 a").First()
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
		seen[id] = struct{}{}
		title := cleanText(link.Text())
		if title == "" {
			title = cleanText(link.AttrOr("title", ""))
		}
		cover := strings.TrimSpace(dl.Find("dt img").First().AttrOr("src", ""))
		author, status, category := "", "", ""
		spans := dl.Find("dd.book_other span")
		if spans.Length() > 0 {
			author = cleanText(spans.Eq(0).Text())
		}
		if spans.Length() > 1 {
			status = cleanText(spans.Eq(1).Text())
		}
		if spans.Length() > 2 {
			category = cleanText(spans.Eq(2).Text())
		}
		description := cleanText(dl.Find("dd.book_des").First().Text())
		book := crawler.Book{
			SourceID:    s.id,
			ID:          id,
			Kind:        crawler.KindNovel,
			Title:       title,
			Author:      author,
			Language:    "zh",
			Description: description,
			CoverURL:    s.absURL(cover),
			URL:         s.baseURL + "/" + id + "/",
			Status:      status,
		}
		if category != "" {
			book.Tags = []string{category}
		}
		items = append(items, book)
	})
	return items, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !isDigits(bookID) {
		return nil, fmt.Errorf("%w: invalid shuhaige book id %q", crawler.ErrInvalidArgument, bookID)
	}
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: s.baseURL + "/" + bookID + "/",
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    s.baseURL + "/",
			"User-Agent": browserUserAgent,
		},
	}, maxBookBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return nil, fmt.Errorf("shuhaige: parse book page: %w", err)
	}
	meta := func(property string) string {
		return cleanText(doc.Find(fmt.Sprintf(`meta[property="%s"]`, property)).First().AttrOr("content", ""))
	}
	title := meta("og:novel:book_name")
	if title == "" {
		title = meta("og:title")
	}
	if title == "" {
		title = cleanText(doc.Find("h1").First().Text())
	}
	if title == "" {
		title = bookID
	}
	author := meta("og:novel:author")
	if author == "" {
		if m := authorRE.FindSubmatch(resp.Body); len(m) == 2 {
			author = cleanText(string(m[1]))
		}
	}
	if author == "" {
		author = cleanText(doc.Find(`meta[name="author"]`).First().AttrOr("content", ""))
	}
	status := meta("og:novel:status")
	category := meta("og:novel:category")
	description := cleanText(doc.Find("#intro p").First().Text())
	if description == "" {
		description = cleanText(doc.Find("#intro").First().Text())
	}
	if description == "" {
		description = meta("og:description")
	}
	cover := s.absURL(meta("og:image"))

	chapters, seen := make([]crawler.Chapter, 0, 512), make(map[string]struct{})
	doc.Find("#list dd a[href]").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		m := chapterLinkRE.FindStringSubmatch(href)
		if len(m) != 4 || m[1] != bookID || m[3] != "" {
			return
		}
		chapterID := m[2]
		if _, ok := seen[chapterID]; ok {
			return
		}
		seen[chapterID] = struct{}{}
		title := cleanText(a.Text())
		if title == "" {
			title = "第" + chapterID + "章"
		}
		chapters = append(chapters, crawler.Chapter{
			ID:    chapterID,
			Title: title,
			URL:   s.baseURL + "/" + bookID + "/" + chapterID + ".html",
		})
	})
	// The site lists newest chapters first; reading order is ascending chapter id.
	for i, j := 0, len(chapters)-1; i < j; i, j = i+1, j-1 {
		chapters[i], chapters[j] = chapters[j], chapters[i]
	}
	for i := range chapters {
		if chapters[i].Number == 0 {
			chapters[i].Number = float64(i + 1)
		}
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
		URL:         s.baseURL + "/" + bookID + "/",
		Status:      status,
		Chapters:    chapters,
	}
	if category != "" {
		book.Tags = []string{category}
	}
	return book, nil
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	chapterID := strings.TrimSpace(chapter.ID)
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" && strings.TrimSpace(chapter.URL) != "" {
		if resolved, ok := s.ResolveURL(chapter.URL); ok {
			bookID = resolved.BookID
			if chapterID == "" {
				chapterID = resolved.ChapterID
			}
		}
	}
	if !isDigits(bookID) || !isDigits(chapterID) {
		return nil, fmt.Errorf("%w: invalid shuhaige book/chapter id %q/%q", crawler.ErrInvalidArgument, bookID, chapterID)
	}
	pageURL := s.baseURL + "/" + bookID + "/" + chapterID + ".html"
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: pageURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    s.baseURL + "/" + bookID + "/",
			"User-Agent": browserUserAgent,
		},
	}, maxChapterBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return nil, fmt.Errorf("shuhaige: parse chapter page: %w", err)
	}
	title := cleanText(doc.Find(".bookname h1").First().Text())
	if title == "" {
		title = cleanText(doc.Find("h1").First().Text())
	}
	// Some chapters are split into _2.html, _3.html pages; follow the links.
	maxPage := 1
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		m := chapterLinkRE.FindStringSubmatch(href)
		if len(m) != 4 || m[1] != bookID || m[2] != chapterID || m[3] == "" {
			return
		}
		if n, err := strconv.Atoi(m[3]); err == nil && n > maxPage && n <= 30 {
			maxPage = n
		}
	})
	parts := []string{extractContent(doc)}
	for page := 2; page <= maxPage; page++ {
		partURL := fmt.Sprintf("%s/%s/%s_%d.html", s.baseURL, bookID, chapterID, page)
		pageResp, err := s.client.Fetch(ctx, crawler.Request{
			URL: partURL,
			Headers: map[string]string{
				"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
				"Referer":    pageURL,
				"User-Agent": browserUserAgent,
			},
		}, maxChapterBytes)
		if err != nil {
			return nil, err
		}
		partDoc, err := goquery.NewDocumentFromReader(bytes.NewReader(pageResp.Body))
		if err != nil {
			return nil, fmt.Errorf("shuhaige: parse chapter page %d: %w", page, err)
		}
		parts = append(parts, extractContent(partDoc))
	}
	text := strings.TrimSpace(strings.Join(nonEmpty(parts), "\n\n"))
	if text == "" {
		return nil, fmt.Errorf("%w: shuhaige chapter %q is empty", crawler.ErrNotFound, chapterID)
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = title
	}
	return &crawler.ChapterContent{Chapter: chapter, Text: text}, nil
}

func extractContent(doc *goquery.Document) string {
	container := doc.Find("#content").First()
	if container.Length() == 0 {
		return ""
	}
	var lines []string
	container.Find("p").Each(func(_ int, p *goquery.Selection) {
		text := cleanText(p.Text())
		if text != "" {
			lines = append(lines, text)
		}
	})
	if len(lines) > 0 {
		return strings.Join(lines, "\n")
	}
	raw, _ := container.Html()
	return cleanHTMLText(raw)
}

func (s *Source) FetchPage(context.Context, crawler.Page) ([]byte, error) {
	return nil, fmt.Errorf("%w: shuhaige is a novel source", crawler.ErrUnsupported)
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

func cleanHTMLText(raw string) string {
	replacer := strings.NewReplacer(
		"<br>", "\n", "<br/>", "\n", "<br />", "\n", "<BR>", "\n", "<BR/>", "\n", "<BR />", "\n",
		"</p>", "\n", "</P>", "\n",
	)
	raw = replacer.Replace(raw)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		return cleanText(raw)
	}
	lines := strings.Split(doc.Text(), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = cleanText(line); line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func cleanText(raw string) string {
	raw = html.UnescapeString(raw)
	raw = strings.ReplaceAll(raw, "\u00a0", " ")
	return strings.Join(strings.Fields(raw), " ")
}

func nonEmpty(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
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
