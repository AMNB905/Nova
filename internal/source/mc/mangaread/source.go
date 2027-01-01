// Package mangaread implements crawler.Source for www.mangaread.org, a large
// English Madara (WordPress) manga catalog.
//
// Search uses ?s=<kw>&post_type=wp-manga, book pages render the complete chapter
// list (hundreds or thousands of li.wp-manga-chapter entries), and chapter pages
// expose page images as img.wp-manga-chapter-img.
package mangaread

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.mangaread.org"
	defaultSourceID   = "mangaread"
	defaultSourceName = "MangaReader"
	browserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	maxSearchBytes  = 8 << 20
	maxBookBytes    = 16 << 20
	maxChapterBytes = 16 << 20
)

var (
	slugRE    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	numberRE  = regexp.MustCompile(`(\d+(?:\.\d+)?)`)
	chapterRE = regexp.MustCompile(`(?i)^chapter[-_ ]?([0-9]+(?:[._-][0-9]+)?)`)
	bookURLRE = regexp.MustCompile(`^/manga/([^/]+)/?$`)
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
		return nil, fmt.Errorf("%w: invalid mangaread base URL %q", crawler.ErrInvalidArgument, baseURL)
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   browserUserAgent,
			MinInterval: 150 * time.Millisecond,
			Retries:     1,
			Timeout:     60 * time.Second,
		})
	}
	hosts := []string{parsed.Hostname()}
	for _, host := range []string{"mangaread.org", "www.mangaread.org"} {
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
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "manga" || !slugRE.MatchString(parts[1]) {
		return crawler.Ref{}, false
	}
	bookID := parts[1]
	if len(parts) >= 3 && parts[2] != "" && parts[2] != "feed" && parts[2] != "chapters" && slugRE.MatchString(parts[2]) {
		return crawler.Ref{
			SourceID:  s.id,
			BookID:    bookID,
			ChapterID: parts[2],
			URL:       s.baseURL + "/manga/" + bookID + "/" + parts[2] + "/",
		}, true
	}
	if len(parts) == 2 {
		return crawler.Ref{
			SourceID: s.id,
			BookID:   bookID,
			URL:      s.baseURL + "/manga/" + bookID + "/",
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
	params := url.Values{}
	params.Set("s", keyword)
	params.Set("post_type", "wp-manga")
	if page > 1 {
		params.Set("paged", strconv.Itoa(page))
	}
	rawURL := s.baseURL + "/?" + params.Encode()
	body, err := s.fetchHTML(ctx, rawURL, s.baseURL+"/", maxSearchBytes)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return crawler.SearchResult{}, fmt.Errorf("mangaread: parse search page: %w", err)
	}

	cards := doc.Find(".c-tabs-item__content")
	if cards.Length() == 0 {
		cards = doc.Find(".page-item-detail")
	}
	items := make([]crawler.Book, 0)
	seen := make(map[string]struct{})
	cards.Each(func(_ int, card *goquery.Selection) {
		if len(items) >= limit {
			return
		}
		titleLink := card.Find(".post-title h3 a, .post-title h4 a, .post-title a").First()
		if titleLink.Length() == 0 {
			titleLink = card.Find(`a[href*="/manga/"]`).First()
		}
		href := strings.TrimSpace(titleLink.AttrOr("href", ""))
		bookID := bookIDFromHref(href)
		if bookID == "" {
			return
		}
		if _, ok := seen[bookID]; ok {
			return
		}
		seen[bookID] = struct{}{}
		title := cleanText(titleLink.Text())
		if title == "" {
			title = cleanText(titleLink.AttrOr("title", ""))
		}
		if title == "" {
			title = bookID
		}
		cover := ""
		img := card.Find(".tab-thumb img, .item_thumb img, img").First()
		for _, attr := range []string{"data-src", "data-lazy-src", "src"} {
			if v := cleanImageURL(img.AttrOr(attr, "")); v != "" {
				cover = s.absURL(v)
				break
			}
		}
		if cover == "" {
			if srcset := strings.TrimSpace(img.AttrOr("srcset", "")); srcset != "" {
				first := strings.Fields(strings.Split(srcset, ",")[0])
				if len(first) > 0 {
					cover = s.absURL(cleanImageURL(first[0]))
				}
			}
		}
		items = append(items, crawler.Book{
			SourceID: s.id,
			ID:       bookID,
			Kind:     crawler.KindManga,
			Title:    title,
			Author:   extractAuthors(card),
			Language: "en",
			CoverURL: cover,
			URL:      s.baseURL + "/manga/" + bookID + "/",
		})
	})
	if len(items) > limit {
		items = items[:limit]
	}
	hasMore := false
	if len(items) > 0 {
		hasMore = doc.Find(".nav-previous a, a.next.page-numbers, .pagination .next").Length() > 0 || len(items) >= limit
	}
	return crawler.SearchResult{Items: items, Page: page, HasMore: hasMore}, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !slugRE.MatchString(bookID) {
		return nil, fmt.Errorf("%w: invalid mangaread comic id %q", crawler.ErrInvalidArgument, bookID)
	}
	pageURL := s.baseURL + "/manga/" + bookID + "/"
	body, err := s.fetchHTML(ctx, pageURL, s.baseURL+"/", maxBookBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("mangaread: parse book page: %w", err)
	}

	title := cleanText(doc.Find(".post-title h1").First().Text())
	if title == "" {
		title = cleanText(doc.Find("h1").First().Text())
	}
	if title == "" {
		title = bookID
	}
	cover := ""
	coverImg := doc.Find(".summary_image img").First()
	for _, attr := range []string{"data-src", "data-lazy-src", "src"} {
		if v := cleanImageURL(coverImg.AttrOr(attr, "")); v != "" && !isPlaceholderImage(v) {
			cover = s.absURL(v)
			break
		}
	}
	if cover == "" {
		if srcset := strings.TrimSpace(coverImg.AttrOr("srcset", "")); srcset != "" {
			first := strings.Fields(strings.Split(srcset, ",")[0])
			if len(first) > 0 {
				cover = s.absURL(cleanImageURL(first[0]))
			}
		}
	}
	cover = s.absURL(cover)
	author := extractAuthors(doc.Selection)
	status := ""
	doc.Find(".post-status .post-content_item").EachWithBreak(func(_ int, item *goquery.Selection) bool {
		heading := strings.ToLower(cleanText(item.Find(".summary-heading").First().Text()))
		if strings.Contains(heading, "status") {
			status = cleanText(item.Find(".summary-content").First().Text())
			return false
		}
		return true
	})
	description := cleanText(doc.Find(".description-summary .summary__content").First().Text())
	tags := make([]string, 0)
	seenTag := make(map[string]struct{})
	doc.Find(".genres-content a").Each(func(_ int, sel *goquery.Selection) {
		name := cleanText(sel.Text())
		if name == "" {
			return
		}
		lower := strings.ToLower(name)
		if _, ok := seenTag[lower]; ok {
			return
		}
		seenTag[lower] = struct{}{}
		tags = append(tags, name)
	})

	chapters := make([]crawler.Chapter, 0)
	seen := make(map[string]struct{})
	doc.Find("li.wp-manga-chapter a[href], .wp-manga-chapter > a[href]").Each(func(_ int, sel *goquery.Selection) {
		href := strings.TrimSpace(sel.AttrOr("href", ""))
		chapterID, ok := chapterSlugFromHref(href, bookID)
		if !ok {
			return
		}
		if _, ok := seen[chapterID]; ok {
			return
		}
		seen[chapterID] = struct{}{}
		name := cleanText(sel.Text())
		if name == "" {
			name = chapterID
		}
		chapters = append(chapters, crawler.Chapter{
			ID:     chapterID,
			Title:  name,
			Number: parseChapterNumber(name, chapterID),
			URL:    s.absURL(href),
		})
	})
	if len(chapters) == 0 {
		return nil, fmt.Errorf("%w: mangaread comic %q has no chapters", crawler.ErrNotFound, bookID)
	}
	// Pages normally list newest first; reverse to reading order and sort numbered chapters.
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
		Language:    "en",
		Description: description,
		CoverURL:    cover,
		URL:         pageURL,
		Status:      status,
		Tags:        tags,
		Chapters:    chapters,
	}, nil
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	pageURL := strings.TrimSpace(chapter.URL)
	if pageURL == "" {
		bookID := strings.TrimSpace(ref.BookID)
		if bookID == "" && strings.TrimSpace(ref.URL) != "" {
			if resolved, ok := s.ResolveURL(ref.URL); ok {
				bookID = resolved.BookID
			}
		}
		if !slugRE.MatchString(bookID) || !slugRE.MatchString(strings.TrimSpace(chapter.ID)) {
			return nil, fmt.Errorf("%w: invalid mangaread chapter id %q", crawler.ErrInvalidArgument, chapter.ID)
		}
		pageURL = s.baseURL + "/manga/" + bookID + "/" + strings.TrimSpace(chapter.ID) + "/"
	} else if resolved, ok := s.ResolveURL(pageURL); ok {
		pageURL = resolved.URL
	}
	body, err := s.fetchHTML(ctx, pageURL, s.baseURL+"/", maxChapterBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("mangaread: parse chapter page: %w", err)
	}
	pages := make([]crawler.Page, 0)
	seen := make(map[string]struct{})
	doc.Find("img.wp-manga-chapter-img").Each(func(_ int, sel *goquery.Selection) {
		raw := ""
		for _, attr := range []string{"data-src", "data-lazy-src", "src"} {
			if v := cleanImageURL(sel.AttrOr(attr, "")); v != "" {
				raw = v
				break
			}
		}
		if raw == "" {
			return
		}
		imageURL := s.absURL(raw)
		if imageURL == "" || !(strings.HasPrefix(imageURL, "http://") || strings.HasPrefix(imageURL, "https://")) {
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
		return nil, fmt.Errorf("%w: mangaread chapter %q has no pages", crawler.ErrNotFound, chapter.ID)
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = cleanText(doc.Find(".entry-title, h1").First().Text())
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
		return nil, fmt.Errorf("mangaread: empty page body: %s", page.URL)
	}
	head := strings.ToLower(strings.TrimSpace(string(resp.Body[:minInt(len(resp.Body), 128)])))
	if strings.HasPrefix(head, "<!doctype") || strings.HasPrefix(head, "<html") {
		return nil, fmt.Errorf("mangaread: page returned HTML instead of image: %s", page.URL)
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

func bookIDFromHref(href string) string {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return ""
	}
	m := bookURLRE.FindStringSubmatch(u.Path)
	if len(m) != 2 || !slugRE.MatchString(m[1]) {
		return ""
	}
	return m[1]
}

func chapterSlugFromHref(href, bookID string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "manga" || parts[1] != bookID {
		return "", false
	}
	slug := parts[2]
	if slug == "" || slug == "feed" || slug == "chapters" || !slugRE.MatchString(slug) {
		return "", false
	}
	return slug, true
}

func parseChapterNumber(title, slug string) float64 {
	if m := numberRE.FindStringSubmatch(title); len(m) == 2 {
		if n, err := strconv.ParseFloat(m[1], 64); err == nil {
			return n
		}
	}
	if m := chapterRE.FindStringSubmatch(slug); len(m) == 2 {
		raw := strings.NewReplacer("_", ".", "-", ".").Replace(m[1])
		if n, err := strconv.ParseFloat(raw, 64); err == nil {
			return n
		}
	}
	return 0
}

func extractAuthors(root *goquery.Selection) string {
	for _, selector := range []string{".author-content a", ".author-content", ".artist-content a", ".artist-content"} {
		if value := joinUniqueTexts(root, selector); value != "" {
			return value
		}
	}
	return ""
}

func joinUniqueTexts(root *goquery.Selection, selector string) string {
	values := make([]string, 0)
	seen := make(map[string]struct{})
	root.Find(selector).Each(func(_ int, sel *goquery.Selection) {
		name := cleanText(sel.Text())
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		values = append(values, name)
	})
	return strings.Join(values, ", ")
}

func cleanImageURL(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.Trim(raw, "\"'\\")
	raw = strings.ReplaceAll(raw, "\\/", "/")
	raw = strings.ReplaceAll(raw, "&amp;", "&")
	if raw == "" || strings.HasPrefix(strings.ToLower(raw), "data:") || strings.HasPrefix(strings.ToLower(raw), "javascript:") {
		return ""
	}
	return raw
}

func isPlaceholderImage(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.Contains(lower, "lazy") || strings.HasSuffix(lower, ".svg") || strings.Contains(lower, "placeholder")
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
