package rulesource

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

// Source is a configurable HTML adapter implementing crawler.Source.
type Source struct {
	cfg    Config
	desc   crawler.Descriptor
	base   *url.URL
	hosts  map[string]struct{}
	client *crawler.HTTPClient
}

var _ crawler.Source = (*Source)(nil)

func New(cfg Config, client *crawler.HTTPClient) (*Source, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = crawler.NewHTTPClient(crawler.HTTPClientOptions{})
	}
	hosts := make(map[string]struct{}, len(cfg.Hosts))
	for _, host := range cfg.Hosts {
		if h := normalizeHost(host); h != "" {
			hosts[h] = struct{}{}
		}
	}
	desc := crawler.Descriptor{
		ID:      cfg.ID,
		Name:    cfg.Name,
		Kind:    crawler.Kind(cfg.Kind),
		BaseURL: cfg.BaseURL,
		Hosts:   append([]string(nil), cfg.Hosts...),
		Capabilities: crawler.Capabilities{
			Search:     cfg.Search != nil,
			ResolveURL: true,
		},
	}
	return &Source{cfg: cfg, desc: desc, base: base, hosts: hosts, client: client}, nil
}

func (s *Source) Descriptor() crawler.Descriptor { return s.desc }

func (s *Source) ResolveURL(rawURL string) (crawler.Ref, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return crawler.Ref{}, false
	}
	if _, ok := s.hosts[normalizeHost(u.Host)]; !ok {
		return crawler.Ref{}, false
	}
	if len(s.cfg.PathPrefixes) > 0 {
		matched := false
		for _, prefix := range s.cfg.PathPrefixes {
			prefix = "/" + strings.Trim(strings.TrimSpace(prefix), "/")
			if prefix == "/" || strings.HasPrefix(u.Path, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			return crawler.Ref{}, false
		}
	}
	return crawler.Ref{SourceID: s.cfg.ID, BookID: deriveID(rawURL), URL: rawURL}, true
}

func (s *Source) Search(ctx context.Context, q crawler.SearchQuery) (crawler.SearchResult, error) {
	sc := s.cfg.Search
	if sc == nil {
		return crawler.SearchResult{}, fmt.Errorf("%w: source %q has no search", crawler.ErrUnsupported, s.cfg.ID)
	}
	page := q.Page
	if page <= 0 {
		page = 1
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	raw := strings.NewReplacer(
		"{query}", url.QueryEscape(strings.TrimSpace(q.Keyword)),
		"{page}", strconv.Itoa(page),
		"{limit}", strconv.Itoa(limit),
	).Replace(sc.URLTemplate)
	pageURL := absURL(s.base.String(), raw)

	doc, finalURL, err := s.getDocument(ctx, pageURL)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	items := doc.Find(sc.Item)
	books := make([]crawler.Book, 0, min(limit, items.Length()))
	hasMore := false
	items.EachWithBreak(func(i int, sel *goquery.Selection) bool {
		if len(books) >= limit {
			hasMore = true
			return false
		}
		bookURL := absURL(finalURL, s.linkValue(sel, sc.URL))
		title := itemTextValue(sel, sc.Title)
		if title == "" {
			return true
		}
		id := textValue(sel, sc.ID)
		if id == "" {
			id = deriveID(bookURL)
		}
		if id == "" {
			id = deriveID(title)
		}
		book := crawler.Book{
			SourceID:    s.cfg.ID,
			ID:          id,
			Kind:        crawler.Kind(s.cfg.Kind),
			Title:       title,
			Author:      textValue(sel, sc.Author),
			Description: textValue(sel, sc.Description),
			CoverURL:    absURL(finalURL, textValue(sel, sc.Cover)),
			URL:         bookURL,
		}
		books = append(books, book)
		return true
	})

	return crawler.SearchResult{Items: books, Page: page, HasMore: hasMore}, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookURL := absURL(s.base.String(), strings.TrimSpace(ref.URL))
	if bookURL == "" {
		if strings.TrimSpace(s.cfg.Book.URLTemplate) == "" {
			return nil, fmt.Errorf("%w: book url or book.url_template is required", crawler.ErrInvalidArgument)
		}
		bookURL = strings.NewReplacer(
			"{id}", url.PathEscape(ref.BookID),
			"{book_id}", url.PathEscape(ref.BookID),
		).Replace(s.cfg.Book.URLTemplate)
		bookURL = absURL(s.base.String(), bookURL)
	}

	maxPages := s.cfg.Book.MaxPages
	if maxPages <= 0 {
		if strings.TrimSpace(s.cfg.Book.Chapters.Next) != "" {
			maxPages = 20
		} else {
			maxPages = 1
		}
	}

	book := &crawler.Book{
		SourceID: s.cfg.ID,
		Kind:     crawler.Kind(s.cfg.Kind),
	}
	visited := make(map[string]struct{})
	nextURL := bookURL
	seenChapters := make(map[string]struct{})
	for pageNo := 0; pageNo < maxPages && nextURL != ""; pageNo++ {
		if _, ok := visited[nextURL]; ok {
			break
		}
		visited[nextURL] = struct{}{}

		doc, finalURL, err := s.getDocument(ctx, nextURL)
		if err != nil {
			return nil, err
		}
		if pageNo == 0 {
			book.URL = finalURL
			book.ID = textValue(doc.Selection, s.cfg.Book.ID)
			if book.ID == "" {
				book.ID = ref.BookID
			}
			if book.ID == "" {
				book.ID = deriveID(finalURL)
			}
			book.Title = textValue(doc.Selection, s.cfg.Book.Title)
			if book.Title == "" {
				return nil, fmt.Errorf("%w: book title not found at %s", crawler.ErrNotFound, finalURL)
			}
			book.Author = textValue(doc.Selection, s.cfg.Book.Author)
			book.Description = textValue(doc.Selection, s.cfg.Book.Description)
			book.CoverURL = absURL(finalURL, textValue(doc.Selection, s.cfg.Book.Cover))
			book.Status = textValue(doc.Selection, s.cfg.Book.Status)
			book.Tags = allText(doc.Selection, s.cfg.Book.Tags)
		}

		chapterItems := doc.Find(s.cfg.Book.Chapters.Item)
		chapterItems.Each(func(_ int, sel *goquery.Selection) {
			chURL := absURL(finalURL, s.linkValue(sel, s.cfg.Book.Chapters.URL))
			if chURL == "" {
				return
			}
			title := itemTextValue(sel, s.cfg.Book.Chapters.Title)
			number := parseNumber(textValue(sel, s.cfg.Book.Chapters.Number))
			if number == 0 {
				number = parseNumber(title)
			}
			if title == "" {
				title = fmt.Sprintf("Chapter %g", number)
			}
			id := textValue(sel, s.cfg.Book.Chapters.ID)
			if id == "" {
				id = deriveID(chURL)
			}
			if id == "" {
				id = deriveID(title + "\x00" + chURL)
			}
			if _, exists := seenChapters[id]; exists {
				return
			}
			seenChapters[id] = struct{}{}
			ch := crawler.Chapter{
				ID:     id,
				Title:  title,
				Volume: textValue(sel, s.cfg.Book.Chapters.Volume),
				Number: number,
				URL:    chURL,
				Locked: has(sel, s.cfg.Book.Chapters.Locked),
			}
			book.Chapters = append(book.Chapters, ch)
		})

		if strings.TrimSpace(s.cfg.Book.Chapters.Next) == "" {
			break
		}
		next := s.linkValue(doc.Selection, s.cfg.Book.Chapters.Next)
		nextURL = absURL(finalURL, next)
	}

	return book, nil
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	chURL := absURL(s.base.String(), strings.TrimSpace(chapter.URL))
	if chURL == "" {
		if strings.TrimSpace(s.cfg.Chapter.URLTemplate) == "" {
			return nil, fmt.Errorf("%w: chapter url or chapter.url_template is required", crawler.ErrInvalidArgument)
		}
		chURL = strings.NewReplacer(
			"{id}", url.PathEscape(chapter.ID),
			"{chapter_id}", url.PathEscape(chapter.ID),
			"{book_id}", url.PathEscape(ref.BookID),
		).Replace(s.cfg.Chapter.URLTemplate)
		chURL = absURL(s.base.String(), chURL)
	}

	maxPages := s.cfg.Chapter.MaxPages
	if maxPages <= 0 {
		if strings.TrimSpace(s.cfg.Chapter.Next) != "" {
			maxPages = 20
		} else {
			maxPages = 1
		}
	}

	var textPages []string
	var pages []crawler.Page
	visited := make(map[string]struct{})
	nextURL := chURL
	finalTitle := chapter.Title
	for pageNo := 0; pageNo < maxPages && nextURL != ""; pageNo++ {
		if _, ok := visited[nextURL]; ok {
			break
		}
		visited[nextURL] = struct{}{}

		doc, finalURL, err := s.getDocument(ctx, nextURL)
		if err != nil {
			return nil, err
		}
		if pageNo == 0 {
			if title := textValue(doc.Selection, s.cfg.Chapter.Title); title != "" {
				finalTitle = title
			}
		}
		if s.cfg.Chapter.Text != "" {
			if content := doc.Find(s.cfg.Chapter.Text).First(); content.Length() > 0 {
				if text := nodeText(content.Nodes[0]); text != "" {
					textPages = append(textPages, text)
				}
			}
		}
		if s.cfg.Chapter.Pages != "" {
			doc.Find(s.cfg.Chapter.Pages).Each(func(_ int, sel *goquery.Selection) {
				src := pageSource(sel, s.cfg.Chapter.PageAttr)
				if src == "" {
					return
				}
				pageURL := absURL(finalURL, src)
				if pageURL == "" {
					return
				}
				pages = append(pages, crawler.Page{
					Index:    len(pages) + 1,
					URL:      pageURL,
					Referer:  finalURL,
					Filename: pageName(pageURL, len(pages)+1),
				})
			})
		}

		if strings.TrimSpace(s.cfg.Chapter.Next) == "" {
			break
		}
		next := s.linkValue(doc.Selection, s.cfg.Chapter.Next)
		nextURL = absURL(finalURL, next)
	}

	content := &crawler.ChapterContent{
		Chapter: chapter,
		Text:    strings.TrimSpace(strings.Join(textPages, "\n\n")),
		Pages:   pages,
	}
	content.Chapter.Title = finalTitle
	if content.Text == "" && len(content.Pages) == 0 {
		return nil, fmt.Errorf("%w: chapter %q has no text or pages at %s", crawler.ErrNotFound, chapter.ID, chURL)
	}
	return content, nil
}

func (s *Source) FetchPage(ctx context.Context, page crawler.Page) ([]byte, error) {
	headers := make(map[string]string, len(s.cfg.Headers)+2)
	for k, v := range s.cfg.Headers {
		headers[k] = v
	}
	if page.Referer != "" {
		headers["Referer"] = page.Referer
	}
	headers["Accept"] = "image/avif,image/webp,image/png,image/*,*/*;q=0.8"
	resp, err := s.client.Fetch(ctx, crawler.Request{URL: page.URL, Headers: headers}, 64<<20)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (s *Source) getDocument(ctx context.Context, rawURL string) (*goquery.Document, string, error) {
	resp, err := s.client.Fetch(ctx, crawler.Request{URL: rawURL, Headers: s.cfg.Headers}, 16<<20)
	if err != nil {
		return nil, "", err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return nil, "", fmt.Errorf("parse html %s: %w", resp.URL, err)
	}
	finalURL := resp.URL
	if finalURL == "" {
		finalURL = rawURL
	}
	return doc, finalURL, nil
}

func (s *Source) linkValue(sel *goquery.Selection, expr string) string {
	expr = strings.TrimSpace(expr)
	if expr != "" {
		return textValue(sel, expr)
	}
	if href := attrValue(sel, "href"); href != "" {
		return href
	}
	return textValue(sel, "a@href")
}

// itemTextValue reads an item's text when expr is empty, which is useful for
// list fields such as search titles and chapter titles.
func itemTextValue(sel *goquery.Selection, expr string) string {
	if strings.TrimSpace(expr) == "" {
		if sel == nil || sel.Nodes == nil {
			return ""
		}
		return nodeText(sel.Nodes[0])
	}
	return textValue(sel, expr)
}

func textValue(sel *goquery.Selection, expr string) string {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return ""
	}
	target, attr, hasAttr := pick(sel, expr)
	if target == nil || target.Length() == 0 {
		return ""
	}
	target = target.First()
	if !hasAttr || attr == "text" {
		return nodeText(target.Nodes[0])
	}
	value, _ := target.Attr(attr)
	return strings.TrimSpace(value)
}

func attrValue(sel *goquery.Selection, attr string) string {
	value, _ := sel.Attr(attr)
	return strings.TrimSpace(value)
}

func pick(sel *goquery.Selection, expr string) (*goquery.Selection, string, bool) {
	selector, attr, hasAttr := splitAttr(expr)
	if selector == "" {
		return sel, attr, hasAttr
	}
	return sel.Find(selector), attr, hasAttr
}

func splitAttr(expr string) (selector, attr string, hasAttr bool) {
	expr = strings.TrimSpace(expr)
	idx := strings.LastIndex(expr, "@")
	if idx < 0 {
		return expr, "", false
	}
	return strings.TrimSpace(expr[:idx]), strings.TrimSpace(expr[idx+1:]), true
}

func has(sel *goquery.Selection, expr string) bool {
	if strings.TrimSpace(expr) == "" {
		return false
	}
	target, attr, hasAttr := pick(sel, expr)
	if target == nil || target.Length() == 0 {
		return false
	}
	if hasAttr {
		v, ok := target.First().Attr(attr)
		return ok && strings.TrimSpace(v) != ""
	}
	return true
}

func allText(sel *goquery.Selection, expr string) []string {
	if strings.TrimSpace(expr) == "" {
		return nil
	}
	var out []string
	sel.Find(expr).Each(func(_ int, s *goquery.Selection) {
		if s.Nodes != nil {
			if text := nodeText(s.Nodes[0]); text != "" {
				out = append(out, text)
			}
		}
	})
	return out
}

func pageSource(sel *goquery.Selection, preferred string) string {
	if attr := strings.TrimSpace(preferred); attr != "" {
		return attrValue(sel, attr)
	}
	attrs := []string{"data-src", "data-original", "data-lazy-src", "src", "data-url"}
	for _, attr := range attrs {
		if v := attrValue(sel, attr); v != "" {
			return v
		}
	}
	return ""
}

func pageName(rawURL string, index int) string {
	ext := ".jpg"
	if u, err := url.Parse(rawURL); err == nil {
		if candidate := strings.ToLower(path.Ext(u.Path)); candidate != "" && len(candidate) <= 6 {
			ext = candidate
		}
	}
	return fmt.Sprintf("%03d%s", index, ext)
}

func nodeText(node *html.Node) string {
	if node == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n == nil {
			return
		}
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
		case html.ElementNode:
			tag := strings.ToLower(n.Data)
			switch tag {
			case "script", "style", "noscript":
				return
			case "br":
				b.WriteByte('\n')
				return
			case "p", "div", "li", "blockquote", "section", "article", "h1", "h2", "h3", "h4", "h5", "h6", "tr":
				newline(&b)
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					walk(c)
				}
				newline(&b)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(node)
	return normalizeText(b.String())
}

func newline(b *strings.Builder) {
	if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
		b.WriteByte('\n')
	}
}

func normalizeText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		out = append(out, line)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var numberRe = regexp.MustCompile(`\d+(?:\.\d+)?`)

func parseNumber(s string) float64 {
	match := numberRe.FindString(s)
	if match == "" {
		return 0
	}
	n, err := strconv.ParseFloat(match, 64)
	if err != nil {
		return 0
	}
	return n
}

func absURL(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	if u.IsAbs() {
		if u.Scheme == "http" || u.Scheme == "https" {
			return u.String()
		}
		return ""
	}
	if strings.TrimSpace(base) == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	resolved := b.ResolveReference(u)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return ""
	}
	return resolved.String()
}

func deriveID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err == nil && u.Path != "" && u.Path != "/" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		p := parts[len(parts)-1]
		if unescaped, err := url.PathUnescape(p); err == nil {
			p = unescaped
		}
		p = strings.TrimSuffix(p, path.Ext(p))
		rs := []rune(p)
		if len(rs) > 120 {
			p = string(rs[len(rs)-120:])
		}
		if p != "" {
			return p
		}
	}
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:6])
}

func normalizeHost(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			raw = u.Host
		}
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	return strings.TrimSuffix(raw, ".")
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
