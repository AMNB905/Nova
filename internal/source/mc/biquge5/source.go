// Package biquge5 implements crawler.Source for www.biquge5.com (笔趣阁5).
package biquge5

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.biquge5.com"
	defaultSourceID   = "biquge5"
	defaultSourceName = "笔趣阁5"
	browserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 16 << 20
	maxChapterBytes = 4 << 20
	bookPageWorkers = 4
	pageTimeout     = 5 * time.Second
	pageAttempts    = 2
)

var (
	bookIDRE       = regexp.MustCompile(`^\d+_\d+$`)
	bookPathRE     = regexp.MustCompile(`^/(\d+_\d+)/?$`)
	chapterPathRE  = regexp.MustCompile(`^/(\d+_\d+)/(\d+)(?:_\d+)?\.html$`)
	chapterLinkRE  = regexp.MustCompile(`^/(\d+_\d+)/(\d+)\.html$`)
	indexPageRE    = regexp.MustCompile(`^/(\d+_\d+)/index_(\d+)\.html$`)
	categoryTagRE  = regexp.MustCompile(`^\s*\[[^\]]+\]\s*`)
	pageMarkerRE   = regexp.MustCompile(`第\s*\(\s*\d+\s*/\s*\d+\s*\)\s*页`)
	pagePositionRE = regexp.MustCompile(`第\s*\(\s*(\d+)\s*/\s*(\d+)\s*\)\s*页`)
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
		return nil, fmt.Errorf("%w: invalid biquge5 base URL %q", crawler.ErrInvalidArgument, baseURL)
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
	for _, host := range []string{"biquge5.com", "www.biquge5.com", "m.biquge5.com"} {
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
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if !containsHan(keyword) {
		return crawler.SearchResult{Page: page}, nil
	}
	params := url.Values{}
	params.Set("q", keyword)
	params.Set("p", strconv.Itoa(page))
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: s.baseURL + "/search.php?" + params.Encode(),
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    s.baseURL + "/",
			"User-Agent": browserUserAgent,
		},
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
		return nil, fmt.Errorf("biquge5: parse search page: %w", err)
	}
	items := make([]crawler.Book, 0, 10)
	seen := make(map[string]struct{})
	doc.Find("dl").Each(func(_ int, dl *goquery.Selection) {
		link := dl.Find("dd h3 a").First()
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
		title := cleanText(categoryTagRE.ReplaceAllString(link.Text(), ""))
		if title == "" {
			title = cleanText(dl.Find("dt img").First().AttrOr("alt", ""))
		}
		cover := strings.TrimSpace(dl.Find("dt img").First().AttrOr("src", ""))
		author, status := "", ""
		dl.Find("dd.book_other").Each(func(_ int, dd *goquery.Selection) {
			text := cleanText(dd.Text())
			switch {
			case strings.HasPrefix(text, "作者"):
				if span := cleanText(dd.Find("span").First().Text()); span != "" {
					author = span
				} else {
					author = strings.TrimSpace(strings.TrimPrefix(text, "作者："))
					author = strings.TrimSpace(strings.TrimPrefix(author, "作者:"))
				}
			case strings.HasPrefix(text, "状态"):
				status = strings.TrimSpace(strings.TrimPrefix(text, "状态："))
				if status == text {
					status = strings.TrimSpace(strings.TrimPrefix(text, "状态:"))
				}
			}
		})
		items = append(items, crawler.Book{
			SourceID: s.id,
			ID:       id,
			Kind:     crawler.KindNovel,
			Title:    title,
			Author:   author,
			Language: "zh",
			CoverURL: s.absURL(cover),
			URL:      s.baseURL + "/" + id + "/",
			Status:   status,
		})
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
	if !bookIDRE.MatchString(bookID) {
		return nil, fmt.Errorf("%w: invalid biquge5 book id %q", crawler.ErrInvalidArgument, bookID)
	}
	firstURL := s.baseURL + "/" + bookID + "/"
	firstBody, err := s.fetchBookPageWithRetry(ctx, firstURL, s.baseURL+"/")
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(firstBody))
	if err != nil {
		return nil, fmt.Errorf("biquge5: parse book page: %w", err)
	}
	meta := func(property string) string {
		return cleanText(doc.Find(fmt.Sprintf(`meta[property="%s"]`, property)).First().AttrOr("content", ""))
	}
	title := meta("og:novel:book_name")
	if title == "" {
		title = cleanText(strings.TrimSuffix(meta("og:title"), "最新章节"))
	}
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
	cover := s.absURL(meta("og:image"))

	chapterMap := parseChapterLinks(doc, bookID)
	maxPage := 1
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		m := indexPageRE.FindStringSubmatch(href)
		if len(m) != 3 || m[1] != bookID {
			return
		}
		if n, err := strconv.Atoi(m[2]); err == nil && n > maxPage && n <= 200 {
			maxPage = n
		}
	})
	if maxPage > 1 {
		type pageResult struct {
			page     int
			chapters map[string]string
			err      error
		}
		results := make([]pageResult, maxPage-1)
		sem := make(chan struct{}, bookPageWorkers)
		var wg sync.WaitGroup
		for page := 2; page <= maxPage; page++ {
			wg.Add(1)
			go func(page int) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					results[page-2] = pageResult{page: page, err: ctx.Err()}
					return
				}
				pageURL := fmt.Sprintf("%s/%s/index_%d.html", s.baseURL, bookID, page)
				resp, err := s.fetchBookPageWithRetry(ctx, pageURL, firstURL)
				if err != nil {
					results[page-2] = pageResult{page: page, err: err}
					return
				}
				pageDoc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp))
				if err != nil {
					results[page-2] = pageResult{page: page, err: err}
					return
				}
				results[page-2] = pageResult{page: page, chapters: parseChapterLinks(pageDoc, bookID)}
			}(page)
		}
		wg.Wait()
		for _, r := range results {
			// The site occasionally stalls a single index page for tens of
			// seconds; skip that page rather than making the whole book fail.
			if r.err != nil {
				continue
			}
			for id, name := range r.chapters {
				if _, ok := chapterMap[id]; !ok {
					chapterMap[id] = name
				}
			}
		}
	}
	ids := make([]string, 0, len(chapterMap))
	for id := range chapterMap {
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
	chapters := make([]crawler.Chapter, 0, len(ids))
	for i, id := range ids {
		name := strings.TrimSpace(chapterMap[id])
		if name == "" {
			name = "第" + id + "章"
		}
		chapters = append(chapters, crawler.Chapter{
			ID:     id,
			Title:  name,
			Number: float64(i + 1),
			URL:    s.baseURL + "/" + bookID + "/" + id + ".html",
		})
	}
	if len(chapters) == 0 {
		return nil, fmt.Errorf("%w: biquge5 book %q has no chapters", crawler.ErrNotFound, bookID)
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
		URL:         firstURL,
		Status:      status,
		Chapters:    chapters,
	}
	if category != "" {
		book.Tags = []string{category}
	}
	return book, nil
}

func (s *Source) fetchBookPage(ctx context.Context, rawURL, referer string) ([]byte, error) {
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: rawURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    referer,
			"User-Agent": browserUserAgent,
		},
	}, maxBookBytes)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (s *Source) fetchBookPageWithRetry(ctx context.Context, rawURL, referer string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < pageAttempts; attempt++ {
		pageCtx, cancel := context.WithTimeout(ctx, pageTimeout)
		body, err := s.fetchBookPage(pageCtx, rawURL, referer)
		cancel()
		if err == nil {
			return body, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func parseChapterLinks(doc *goquery.Document, bookID string) map[string]string {
	chapters := make(map[string]string)
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		m := chapterLinkRE.FindStringSubmatch(href)
		if len(m) != 3 || m[1] != bookID {
			return
		}
		name := cleanText(a.Text())
		if name == "" {
			name = cleanText(a.AttrOr("title", ""))
		}
		if existing, ok := chapters[m[2]]; !ok || (existing == "" && name != "") {
			chapters[m[2]] = name
		}
	})
	return chapters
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
	if !bookIDRE.MatchString(bookID) || !isDigits(chapterID) {
		return nil, fmt.Errorf("%w: invalid biquge5 book/chapter id %q/%q", crawler.ErrInvalidArgument, bookID, chapterID)
	}
	firstURL := s.baseURL + "/" + bookID + "/" + chapterID + ".html"
	firstBody, err := s.fetchBookPageWithRetry(ctx, firstURL, s.baseURL+"/"+bookID+"/")
	if err != nil {
		return nil, err
	}
	text, title, maxPage, err := s.parseChapterPage(firstBody)
	if err != nil {
		return nil, err
	}
	if maxPage < 1 {
		maxPage = 1
	}
	parts := make([]string, maxPage-1)
	if maxPage > 1 {
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for page := 2; page <= maxPage; page++ {
			wg.Add(1)
			go func(page int) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				partURL := fmt.Sprintf("%s/%s/%s_%d.html", s.baseURL, bookID, chapterID, page)
				partBody, err := s.fetchBookPageWithRetry(ctx, partURL, firstURL)
				if err != nil {
					return
				}
				partText, _, _, err := s.parseChapterPage(partBody)
				if err != nil {
					return
				}
				parts[page-2] = partText
			}(page)
		}
		wg.Wait()
	}
	allParts := []string{text}
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			allParts = append(allParts, part)
		}
	}
	joined := strings.TrimSpace(strings.Join(allParts, "\n\n"))
	joined = strings.TrimSpace(pageMarkerRE.ReplaceAllString(joined, ""))
	// Clean any standalone page markers left behind after paragraph splitting.
	lines := strings.Split(joined, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = cleanLine(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	finalText := strings.Join(out, "\n")
	if finalText == "" {
		return nil, fmt.Errorf("%w: biquge5 chapter %q is empty", crawler.ErrNotFound, chapterID)
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = title
	}
	return &crawler.ChapterContent{Chapter: chapter, Text: finalText}, nil
}

func (s *Source) parseChapterPage(body []byte) (string, string, int, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return "", "", 0, fmt.Errorf("biquge5: parse chapter page: %w", err)
	}
	title := cleanText(doc.Find("h1").First().Text())
	article := doc.Find("article.font_max").First()
	if article.Length() == 0 {
		article = doc.Find("article").First()
	}
	if article.Length() == 0 {
		return "", title, 0, fmt.Errorf("%w: biquge5 chapter content not found", crawler.ErrNotFound)
	}
	raw, err := article.Html()
	if err != nil {
		return "", title, 0, err
	}
	maxPage := 1
	if m := pagePositionRE.FindStringSubmatch(raw); len(m) == 3 {
		if n, err := strconv.Atoi(m[2]); err == nil && n > maxPage && n <= 30 {
			maxPage = n
		}
	}
	replacer := strings.NewReplacer(
		"<br>", "\n", "<br/>", "\n", "<br />", "\n", "<BR>", "\n", "<BR/>", "\n", "<BR />", "\n",
		"</p>", "\n", "</P>", "\n", "</div>", "\n", "</DIV>", "\n",
	)
	raw = replacer.Replace(raw)
	textDoc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		return "", title, maxPage, err
	}
	lines := strings.Split(html.UnescapeString(textDoc.Text()), "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		line = cleanLine(pageMarkerRE.ReplaceAllString(line, ""))
		if line == "" {
			continue
		}
		cleaned = append(cleaned, line)
	}
	return strings.Join(cleaned, "\n"), title, maxPage, nil
}

func (s *Source) FetchPage(context.Context, crawler.Page) ([]byte, error) {
	return nil, fmt.Errorf("%w: biquge5 is a novel source", crawler.ErrUnsupported)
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
