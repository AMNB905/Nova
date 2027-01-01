// Package bzmh implements crawler.Source for www.bzmh.net (包子漫画).
//
// The site is server-rendered HTML: /search?q= returns comic cards, /comic/{id}.html
// carries metadata plus the full chapter list in #dmChapterList, and /zhang/{fid}/{cid}.html
// exposes every page as img.reader-img. Note that the folder id in a chapter URL is
// not always the comic id, so chapters must keep the exact URL parsed from the book page.
package bzmh

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.bzmh.net"
	defaultSourceID   = "bzmh"
	defaultSourceName = "包子漫画"
	browserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 8 << 20
	maxChapterBytes = 8 << 20
)

var (
	comicPathRE   = regexp.MustCompile(`^/comic/(\d+)(?:\.html)?/?$`)
	chapterPathRE = regexp.MustCompile(`^/zhang/(\d+)/(\d+)(?:\.html)?/?$`)
	chapterIDRE   = regexp.MustCompile(`^(\d+)[-/](\d+)$`)
	numberRE      = regexp.MustCompile(`(\d+(?:\.\d+)?)`)
	authorRE      = regexp.MustCompile(`作者\s*[:：]\s*(.+)`)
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
		return nil, fmt.Errorf("%w: invalid bzmh base URL %q", crawler.ErrInvalidArgument, baseURL)
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   browserUserAgent,
			MinInterval: 150 * time.Millisecond,
			Retries:     1,
			Timeout:     45 * time.Second,
		})
	}
	hosts := []string{parsed.Hostname()}
	for _, host := range []string{"bzmh.net", "www.bzmh.net", "m.bzmh.net"} {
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
			Kind:    crawler.KindManga,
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
			ChapterID: m[1] + "-" + m[2],
			URL:       s.baseURL + "/zhang/" + m[1] + "/" + m[2] + ".html",
		}, true
	}
	if m := comicPathRE.FindStringSubmatch(u.Path); len(m) == 2 {
		return crawler.Ref{
			SourceID: s.id,
			BookID:   m[1],
			URL:      s.baseURL + "/comic/" + m[1] + ".html",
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
	if page > 1 {
		// The search page is a single server-rendered result list.
		return crawler.SearchResult{Page: page}, nil
	}

	rawURL := s.baseURL + "/search?q=" + url.QueryEscape(keyword)
	body, err := s.fetchHTML(ctx, rawURL, s.baseURL+"/", maxSearchBytes)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return crawler.SearchResult{}, fmt.Errorf("bzmh: parse search page: %w", err)
	}

	needle := compactKey(keyword)
	items := make([]crawler.Book, 0)
	seen := make(map[string]struct{})
	doc.Find("a.dm-card").Each(func(_ int, sel *goquery.Selection) {
		href := strings.TrimSpace(sel.AttrOr("href", ""))
		m := comicPathRE.FindStringSubmatch(href)
		if len(m) != 2 {
			return
		}
		id := m[1]
		title := cleanText(sel.AttrOr("title", ""))
		if title == "" {
			title = cleanText(sel.Find("h3").First().Text())
		}
		if title == "" || !titleMatches(title, needle) {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		cover := ""
		img := sel.Find("img").First()
		for _, attr := range []string{"data-src", "data-original", "src"} {
			if v := strings.TrimSpace(img.AttrOr(attr, "")); v != "" && !strings.HasPrefix(v, "data:") {
				cover = s.absURL(v)
				break
			}
		}
		items = append(items, crawler.Book{
			SourceID: s.id,
			ID:       id,
			Kind:     crawler.KindManga,
			Title:    title,
			Language: "zh",
			CoverURL: cover,
			URL:      s.baseURL + "/comic/" + id + ".html",
			Status:   cleanText(sel.Find(".dm-badge").First().Text()),
		})
		if len(items) >= limit {
			return
		}
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return crawler.SearchResult{Items: items, Page: page}, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !isDigits(bookID) {
		return nil, fmt.Errorf("%w: invalid bzmh comic id %q", crawler.ErrInvalidArgument, bookID)
	}
	pageURL := s.baseURL + "/comic/" + bookID + ".html"
	body, err := s.fetchHTML(ctx, pageURL, s.baseURL+"/", maxBookBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("bzmh: parse book page: %w", err)
	}

	title := cleanText(doc.Find(".dm-detail h1").First().Text())
	if title == "" {
		title = cleanText(doc.Find("h1").First().Text())
	}
	if title == "" {
		title = bookID
	}
	cover := ""
	img := doc.Find(".dm-detail .dm-cover img").First()
	for _, attr := range []string{"data-src", "data-original", "src"} {
		if v := strings.TrimSpace(img.AttrOr(attr, "")); v != "" && !strings.HasPrefix(v, "data:") {
			cover = s.absURL(v)
			break
		}
	}
	author := ""
	doc.Find("p.dm-meta").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		text := cleanText(sel.Text())
		if m := authorRE.FindStringSubmatch(text); len(m) == 2 {
			author = strings.TrimSpace(m[1])
			return false
		}
		return true
	})
	status := cleanText(doc.Find(".dm-status").First().Text())
	tags := make([]string, 0)
	seenTag := make(map[string]struct{})
	doc.Find(`.dm-facts a[href^="/tag/"]`).Each(func(_ int, sel *goquery.Selection) {
		name := cleanText(sel.Text())
		if name == "" {
			return
		}
		if _, ok := seenTag[name]; ok {
			return
		}
		seenTag[name] = struct{}{}
		tags = append(tags, name)
	})
	description := cleanText(doc.Find(".dm-desc p").First().Text())

	chapters := make([]crawler.Chapter, 0)
	seen := make(map[string]struct{})
	doc.Find("#dmChapterList a[href]").Each(func(_ int, sel *goquery.Selection) {
		href := strings.TrimSpace(sel.AttrOr("href", ""))
		m := chapterPathRE.FindStringSubmatch(href)
		if len(m) != 3 {
			return
		}
		key := m[1] + "-" + m[2]
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		name := cleanText(sel.Text())
		if name == "" {
			name = "第" + m[2] + "话"
		}
		chapters = append(chapters, crawler.Chapter{
			ID:     key,
			Title:  name,
			Number: parseNumber(name),
			URL:    s.baseURL + "/zhang/" + m[1] + "/" + m[2] + ".html",
		})
	})
	if len(chapters) == 0 {
		return nil, fmt.Errorf("%w: bzmh comic %q has no chapters", crawler.ErrNotFound, bookID)
	}
	// The page lists newest chapters first; reverse to reading order and sort by number.
	for i, j := 0, len(chapters)-1; i < j; i, j = i+1, j-1 {
		chapters[i], chapters[j] = chapters[j], chapters[i]
	}
	sort.SliceStable(chapters, func(i, j int) bool {
		ni, nj := chapters[i].Number, chapters[j].Number
		if ni > 0 && nj > 0 {
			return ni < nj
		}
		if (ni > 0) != (nj > 0) {
			return ni > 0
		}
		return false
	})

	return &crawler.Book{
		SourceID:    s.id,
		ID:          bookID,
		Kind:        crawler.KindManga,
		Title:       title,
		Author:      author,
		Language:    "zh",
		Description: description,
		CoverURL:    cover,
		URL:         pageURL,
		Status:      status,
		Tags:        tags,
		Chapters:    chapters,
	}, nil
}

func (s *Source) Chapter(ctx context.Context, _ crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	pageURL := strings.TrimSpace(chapter.URL)
	if pageURL == "" {
		m := chapterIDRE.FindStringSubmatch(strings.TrimSpace(chapter.ID))
		if len(m) != 3 {
			return nil, fmt.Errorf("%w: invalid bzmh chapter id %q", crawler.ErrInvalidArgument, chapter.ID)
		}
		pageURL = s.baseURL + "/zhang/" + m[1] + "/" + m[2] + ".html"
	} else if resolved, ok := s.ResolveURL(pageURL); ok {
		pageURL = resolved.URL
	}
	body, err := s.fetchHTML(ctx, pageURL, s.baseURL+"/", maxChapterBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("bzmh: parse chapter page: %w", err)
	}
	pages := make([]crawler.Page, 0)
	seen := make(map[string]struct{})
	doc.Find("img.reader-img").Each(func(_ int, sel *goquery.Selection) {
		raw := ""
		for _, attr := range []string{"data-src", "data-original", "src"} {
			if v := strings.TrimSpace(sel.AttrOr(attr, "")); v != "" && !strings.HasPrefix(v, "data:") {
				raw = v
				break
			}
		}
		if raw == "" {
			return
		}
		imageURL := s.absURL(raw)
		if imageURL == "" {
			return
		}
		if _, ok := seen[imageURL]; ok {
			return
		}
		seen[imageURL] = struct{}{}
		index := len(pages) + 1
		pages = append(pages, crawler.Page{
			Index:    index,
			URL:      imageURL,
			Referer:  s.baseURL + "/",
			Filename: fmt.Sprintf("%03d.jpg", index),
		})
	})
	if len(pages) == 0 {
		return nil, fmt.Errorf("%w: bzmh chapter %q has no pages", crawler.ErrNotFound, chapter.ID)
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = cleanText(doc.Find(".dm-rb-main h1").First().Text())
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = "Chapter " + chapter.ID
	}
	return &crawler.ChapterContent{Chapter: chapter, Pages: pages}, nil
}

func (s *Source) FetchPage(ctx context.Context, page crawler.Page) ([]byte, error) {
	referer := strings.TrimSpace(page.Referer)
	if referer == "" {
		referer = s.baseURL + "/"
	}
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: page.URL,
		Headers: map[string]string{
			"Accept":     "image/avif,image/webp,image/png,image/*,*/*;q=0.8",
			"Referer":    referer,
			"User-Agent": browserUserAgent,
		},
	}, 64<<20)
	if err != nil {
		return nil, err
	}
	if len(resp.Body) == 0 {
		return nil, fmt.Errorf("bzmh: empty page body: %s", page.URL)
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(resp.Body[:minInt(len(resp.Body), 128)]))), "<!doctype") {
		return nil, fmt.Errorf("bzmh: page returned HTML instead of image: %s", page.URL)
	}
	return resp.Body, nil
}

func (s *Source) fetchHTML(ctx context.Context, rawURL, referer string, maxBytes int64) ([]byte, error) {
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
	if len(resp.Body) == 0 {
		return nil, fmt.Errorf("%w: empty response from %s", crawler.ErrNotFound, rawURL)
	}
	return resp.Body, nil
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

func parseNumber(raw string) float64 {
	if m := numberRE.FindStringSubmatch(raw); len(m) == 2 {
		var n float64
		if _, err := fmt.Sscanf(m[1], "%f", &n); err == nil {
			return n
		}
	}
	return 0
}

func titleMatches(title, needle string) bool {
	titleKey := compactKey(title)
	if titleKey == "" || needle == "" {
		return false
	}
	if titleKey == needle || strings.Contains(titleKey, needle) {
		return true
	}
	return len([]rune(titleKey)) >= 2 && strings.Contains(needle, titleKey)
}

func compactKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isDigits(raw string) bool {
	if raw == "" {
		return false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func cleanText(raw string) string {
	raw = html.UnescapeString(raw)
	raw = strings.ReplaceAll(raw, "\u00a0", " ")
	return strings.Join(strings.Fields(raw), " ")
}

func containsFold(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
