// Package gutenberg implements crawler.Source for Project Gutenberg.
//
// Project Gutenberg exposes catalog search and bibliographic records as HTML,
// and the complete text of an ebook as a single UTF-8 file. This adapter maps
// that model onto crawler.Source by downloading the text once, detecting
// chapter headings across common languages, and exposing each section as a
// crawler.Chapter.
package gutenberg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL     = "https://www.gutenberg.org"
	defaultSourceID    = "gutenberg"
	defaultSourceName  = "Project Gutenberg"
	sourceUserAgent    = "MediaCrawler/0.1 (Go; Project Gutenberg source)"
	pageSize           = 25
	maxTextBytes       = 64 << 20
	maxMetadataBytes   = 8 << 20
	defaultMaxCache    = 64 << 20
	minFrontMatterSize = 80
)

// Options configures a Project Gutenberg source. BaseURL is overridable for
// tests and local mirrors.
type Options struct {
	ID            string
	Name          string
	BaseURL       string
	Client        *crawler.HTTPClient
	MaxCachedText int64
	// SplitChapters enables the best-effort heading splitter. The default is
	// false: Gutenberg editions vary widely in how they mark chapters, so the
	// reliable unit is the complete UTF-8 book text.
	SplitChapters bool
}

type Source struct {
	id            string
	name          string
	baseURL       string
	client        *crawler.HTTPClient
	splitChapters bool
	descriptor    crawler.Descriptor

	mu          sync.Mutex
	cache       map[string]*textEntry
	cacheOrder  []string
	cacheBytes  int64
	maxCacheLen int64
}

type textEntry struct {
	text     string
	chapters []chapterSlice
}

type chapterSlice struct {
	chapter   crawler.Chapter
	bodyStart int
	bodyEnd   int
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
		return nil, fmt.Errorf("%w: invalid Gutenberg base URL %q", crawler.ErrInvalidArgument, baseURL)
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   sourceUserAgent,
			MinInterval: 250 * time.Millisecond,
			Retries:     2,
			Timeout:     180 * time.Second,
		})
	}
	if opts.MaxCachedText <= 0 {
		opts.MaxCachedText = defaultMaxCache
	}
	hosts := []string{parsed.Hostname()}
	for _, host := range []string{"www.gutenberg.org", "gutenberg.org"} {
		known := false
		for _, existing := range hosts {
			if strings.EqualFold(existing, host) {
				known = true
				break
			}
		}
		if !known {
			hosts = append(hosts, host)
		}
	}
	return &Source{
		id:            opts.ID,
		name:          opts.Name,
		baseURL:       baseURL,
		client:        opts.Client,
		splitChapters: opts.SplitChapters,
		maxCacheLen:   opts.MaxCachedText,
		cache:         make(map[string]*textEntry),
		descriptor: crawler.Descriptor{
			ID:      opts.ID,
			Name:    opts.Name,
			Kind:    crawler.KindNovel,
			BaseURL: baseURL,
			Hosts:   hosts,
			Capabilities: crawler.Capabilities{
				Search:     true,
				ResolveURL: true,
				Auth:       false,
			},
		},
	}, nil
}

func (s *Source) Descriptor() crawler.Descriptor { return s.descriptor }

func (s *Source) ResolveURL(rawURL string) (crawler.Ref, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return crawler.Ref{}, false
	}
	if !s.ownsHost(u.Hostname()) {
		return crawler.Ref{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	var id string
	switch {
	case len(parts) >= 2 && parts[0] == "ebooks":
		id = leadingDigits(parts[1])
	case len(parts) >= 4 && parts[0] == "cache" && parts[1] == "epub":
		id = leadingDigits(parts[2])
	}
	if !isDigits(id) {
		return crawler.Ref{}, false
	}
	return crawler.Ref{SourceID: s.id, BookID: id, URL: rawURL}, true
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
	params := url.Values{}
	params.Set("query", keyword)
	if page > 1 {
		params.Set("start_index", strconv.Itoa((page-1)*pageSize))
	}
	rawURL := s.baseURL + "/ebooks/search/?" + params.Encode()
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: rawURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
			"User-Agent": sourceUserAgent,
		},
	}, maxMetadataBytes)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return crawler.SearchResult{}, fmt.Errorf("gutenberg: parse search page: %w", err)
	}

	items := make([]crawler.Book, 0, pageSize)
	doc.Find("li.booklink").Each(func(_ int, sel *goquery.Selection) {
		href, ok := sel.Find("a.link").First().Attr("href")
		if !ok {
			return
		}
		id := leadingDigits(path.Base(strings.TrimRight(href, "/")))
		if !isDigits(id) {
			return
		}
		title := collapseSpace(sel.Find(".title").First().Text())
		if title == "" {
			return
		}
		items = append(items, crawler.Book{
			SourceID: s.id,
			ID:       id,
			Kind:     crawler.KindNovel,
			Title:    title,
			Author:   collapseSpace(sel.Find(".subtitle").First().Text()),
			URL:      s.baseURL + "/ebooks/" + id,
		})
	})

	total := parseIntAttr(doc, `meta[name="totalResults"]`, "content")
	start := parseIntAttr(doc, `meta[name="startIndex"]`, "content")
	if start <= 0 {
		start = (page-1)*pageSize + 1
	}
	// startIndex is one-based, while pageSize counts the items on this page.
	hasMore := total > 0 && start-1+len(items) < total
	if total == 0 && len(items) == pageSize {
		hasMore = true
	}
	return crawler.SearchResult{Items: items, Page: page, HasMore: hasMore}, nil
}

type metadata struct {
	title       string
	author      string
	language    string
	description string
	coverURL    string
	tags        []string
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	id, err := s.bookID(ref)
	if err != nil {
		return nil, err
	}
	meta, err := s.fetchMetadata(ctx, id)
	if err != nil {
		return nil, err
	}
	entry, err := s.getTextEntry(ctx, id)
	if err != nil {
		return nil, err
	}
	book := &crawler.Book{
		SourceID:    s.id,
		ID:          id,
		Kind:        crawler.KindNovel,
		Title:       meta.title,
		Author:      meta.author,
		Language:    meta.language,
		Description: meta.description,
		CoverURL:    meta.coverURL,
		URL:         s.baseURL + "/ebooks/" + id,
		Status:      "available",
		Tags:        meta.tags,
	}
	for _, section := range entry.chapters {
		book.Chapters = append(book.Chapters, section.chapter)
	}
	if len(book.Chapters) == 0 {
		return nil, fmt.Errorf("%w: Gutenberg book %s has no text", crawler.ErrNotFound, id)
	}
	return book, nil
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	id, err := s.bookID(ref)
	if err != nil {
		return nil, err
	}
	entry, err := s.getTextEntry(ctx, id)
	if err != nil {
		return nil, err
	}
	chapterID := strings.TrimSpace(chapter.ID)
	for _, section := range entry.chapters {
		if chapterID != "" {
			if section.chapter.ID != chapterID {
				continue
			}
		} else if !strings.EqualFold(section.chapter.Title, strings.TrimSpace(chapter.Title)) {
			continue
		}
		body := strings.TrimSpace(entry.text[section.bodyStart:section.bodyEnd])
		if body == "" {
			return nil, fmt.Errorf("%w: Gutenberg chapter %q has no text", crawler.ErrNotFound, section.chapter.ID)
		}
		return &crawler.ChapterContent{Chapter: section.chapter, Text: body}, nil
	}
	return nil, fmt.Errorf("%w: Gutenberg chapter %q in book %s", crawler.ErrNotFound, chapterID, id)
}

func (s *Source) FetchPage(context.Context, crawler.Page) ([]byte, error) {
	return nil, fmt.Errorf("%w: Project Gutenberg is a text-only source", crawler.ErrUnsupported)
}

func (s *Source) bookID(ref crawler.Ref) (string, error) {
	id := strings.TrimSpace(ref.BookID)
	if id == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			id = resolved.BookID
		}
	}
	if !isDigits(id) {
		return "", fmt.Errorf("%w: invalid Gutenberg book id %q", crawler.ErrInvalidArgument, id)
	}
	return id, nil
}

func (s *Source) fetchMetadata(ctx context.Context, id string) (*metadata, error) {
	rawURL := s.baseURL + "/ebooks/" + id
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: rawURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
			"User-Agent": sourceUserAgent,
		},
	}, maxMetadataBytes)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		return nil, fmt.Errorf("gutenberg: parse book page: %w", err)
	}

	meta := &metadata{}
	doc.Find("table#about_book_table tr").Each(func(_ int, row *goquery.Selection) {
		label := strings.ToLower(collapseSpace(row.Find("th").First().Text()))
		switch label {
		case "title":
			if meta.title == "" {
				meta.title = collapseSpace(row.Find("td").First().Text())
			}
		case "language":
			if meta.language == "" {
				meta.language = strings.TrimSpace(row.AttrOr("content", doc.Find("tr[property='dcterms:language']").First().AttrOr("content", "")))
			}
		}
	})
	if meta.language == "" {
		meta.language = strings.TrimSpace(doc.Find("tr[property='dcterms:language']").First().AttrOr("content", ""))
	}
	meta.author = collapseSpace(doc.Find("a[itemprop='creator']").First().Text())
	if meta.title == "" || meta.author == "" {
		heading := collapseSpace(doc.Find("#book_title").First().Text())
		title, author := splitHeading(heading)
		if meta.title == "" {
			meta.title = title
		}
		if meta.author == "" {
			meta.author = author
		}
	}
	if meta.title == "" {
		meta.title = collapseSpace(doc.Find("meta[name='title']").First().AttrOr("content", ""))
		meta.title, _ = splitHeading(meta.title)
	}
	if meta.title == "" {
		return nil, fmt.Errorf("%w: Gutenberg book %s has no title", crawler.ErrNotFound, id)
	}

	summary := doc.Find(".summary-text-container .readmore-container").First().Clone()
	summary.Find("label,input").Remove()
	meta.description = truncateRunes(collapseSpace(summary.Text()), 1000)

	meta.coverURL = strings.TrimSpace(doc.Find("meta[property='og:image']").First().AttrOr("content", ""))
	if strings.HasPrefix(meta.coverURL, "/") {
		meta.coverURL = s.baseURL + meta.coverURL
	}
	doc.Find("tr[property='dcterms:subject'] a.block").Each(func(_ int, tag *goquery.Selection) {
		if len(meta.tags) >= 8 {
			return
		}
		if value := collapseSpace(tag.Text()); value != "" {
			meta.tags = append(meta.tags, value)
		}
	})
	return meta, nil
}

func (s *Source) getTextEntry(ctx context.Context, id string) (*textEntry, error) {
	s.mu.Lock()
	if entry, ok := s.cache[id]; ok {
		s.mu.Unlock()
		return entry, nil
	}
	s.mu.Unlock()

	rawURLs := []string{
		s.baseURL + "/cache/epub/" + id + "/pg" + id + ".txt",
		s.baseURL + "/ebooks/" + id + ".txt.utf-8",
	}
	var body []byte
	var lastErr error
	for _, rawURL := range rawURLs {
		resp, err := s.client.Fetch(ctx, crawler.Request{
			URL: rawURL,
			Headers: map[string]string{
				"Accept":     "text/plain; charset=utf-8",
				"User-Agent": sourceUserAgent,
			},
		}, maxTextBytes)
		if err != nil {
			lastErr = err
			if errors.Is(err, context.Canceled) || (errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil) {
				return nil, err
			}
			continue
		}
		if !utf8.Valid(resp.Body) {
			lastErr = fmt.Errorf("gutenberg: book %s text at %s is not valid UTF-8", id, rawURL)
			continue
		}
		body = resp.Body
		break
	}
	if body == nil {
		return nil, lastErr
	}
	text := stripBoilerplate(body)
	entry := &textEntry{text: text}
	if s.splitChapters {
		entry = buildTextEntry(text)
	} else {
		entry.chapters = []chapterSlice{{
			chapter:   crawler.Chapter{ID: "full", Title: "Full text"},
			bodyStart: 0,
			bodyEnd:   len(text),
		}}
	}
	if strings.TrimSpace(entry.text) == "" {
		return nil, fmt.Errorf("%w: Gutenberg book %s has an empty text", crawler.ErrNotFound, id)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.cache[id]; ok {
		return existing, nil
	}
	size := int64(len(entry.text))
	if size <= s.maxCacheLen {
		for s.cacheBytes+size > s.maxCacheLen && len(s.cacheOrder) > 0 {
			oldest := s.cacheOrder[0]
			s.cacheOrder = s.cacheOrder[1:]
			if old, ok := s.cache[oldest]; ok {
				s.cacheBytes -= int64(len(old.text))
				delete(s.cache, oldest)
			}
		}
		s.cache[id] = entry
		s.cacheOrder = append(s.cacheOrder, id)
		s.cacheBytes += size
	}
	return entry, nil
}

func stripBoilerplate(raw []byte) string {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if loc := startMarkerRE.FindStringIndex(text); loc != nil {
		text = text[loc[1]:]
	}
	if loc := endMarkerRE.FindStringIndex(text); loc != nil {
		text = text[:loc[0]]
	}
	return strings.TrimSpace(text)
}

func buildTextEntry(text string) *textEntry {
	entry := &textEntry{text: text}
	headings := dropEmptyHeadings(text, findHeadings(text))
	if len(headings) == 0 {
		entry.chapters = []chapterSlice{{
			chapter:   crawler.Chapter{ID: "full", Title: "Full text"},
			bodyStart: 0,
			bodyEnd:   len(text),
		}}
		return entry
	}

	if first := headings[0]; first.start > 0 {
		front := text[:first.start]
		if utf8.RuneCountInString(strings.TrimSpace(front)) >= minFrontMatterSize {
			entry.chapters = append(entry.chapters, chapterSlice{
				chapter:   crawler.Chapter{ID: "front-matter", Title: "Front matter"},
				bodyStart: 0,
				bodyEnd:   first.start,
			})
		}
	}
	for i, h := range headings {
		end := len(text)
		if i+1 < len(headings) {
			end = headings[i+1].start
		}
		entry.chapters = append(entry.chapters, chapterSlice{
			chapter: crawler.Chapter{
				ID:    fmt.Sprintf("section-%04d", i+1),
				Title: h.title,
			},
			bodyStart: h.bodyStart,
			bodyEnd:   end,
		})
	}
	return entry
}

type headingMatch struct {
	start     int
	bodyStart int
	title     string
}

func findHeadings(text string) []headingMatch {
	var matches []headingMatch
	seenStarts := make(map[int]struct{})
	add := func(start, end int) {
		if _, ok := seenStarts[start]; ok {
			return
		}
		title := strings.TrimSpace(text[start:end])
		if title == "" || utf8.RuneCountInString(title) > 120 {
			return
		}
		seenStarts[start] = struct{}{}
		matches = append(matches, headingMatch{start: start, bodyStart: lineEnd(text, end), title: title})
	}
	for _, re := range headingPatterns {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			add(loc[0], loc[1])
		}
	}
	// Some Gutenberg editions use bare roman numerals ("I", "II", "III")
	// rather than the word "Chapter". Select the longest consecutive run from
	// I, which avoids treating a lone line containing "I" as a heading.
	for _, m := range romanHeadings(text) {
		if _, ok := seenStarts[m.start]; ok {
			continue
		}
		seenStarts[m.start] = struct{}{}
		matches = append(matches, m)
	}
	if len(matches) == 0 {
		return nil
	}

	sort.Slice(matches, func(i, j int) bool { return matches[i].start < matches[j].start })
	return matches
}

// dropEmptyHeadings removes table-of-contents entries: each contents heading
// is followed immediately by the next heading, so its body contains no prose.
// A real chapter heading followed by a short epigraph or a tiny scene is kept.
func dropEmptyHeadings(text string, headings []headingMatch) []headingMatch {
	kept := make([]headingMatch, 0, len(headings))
	for i, heading := range headings {
		end := len(text)
		if i+1 < len(headings) {
			end = headings[i+1].start
		}
		if utf8.RuneCountInString(strings.TrimSpace(text[heading.bodyStart:end])) >= 20 {
			kept = append(kept, heading)
		}
	}
	return kept
}

func romanHeadings(text string) []headingMatch {
	locations := romanSectionRE.FindAllStringSubmatchIndex(text, -1)
	if len(locations) < 2 {
		return nil
	}
	type romanCandidate struct {
		start int
		end   int
		value int
	}
	candidates := make([]romanCandidate, 0, len(locations))
	for _, loc := range locations {
		value := parseRoman(text[loc[2]:loc[3]])
		if value <= 0 {
			continue
		}
		candidates = append(candidates, romanCandidate{start: loc[0], end: loc[1], value: value})
	}
	bestStart, bestLen := -1, 0
	for i := range candidates {
		if candidates[i].value != 1 {
			continue
		}
		run := 1
		for j := i + 1; j < len(candidates); j++ {
			if candidates[j].value != candidates[j-1].value+1 {
				break
			}
			run++
		}
		if run > bestLen {
			bestStart, bestLen = i, run
		}
	}
	if bestLen < 2 {
		return nil
	}
	out := make([]headingMatch, 0, bestLen)
	for i := bestStart; i < bestStart+bestLen; i++ {
		candidate := candidates[i]
		title := strings.TrimSpace(text[candidate.start:candidate.end])
		out = append(out, headingMatch{
			start:     candidate.start,
			bodyStart: lineEnd(text, candidate.end),
			title:     title,
		})
	}
	return out
}

func parseRoman(raw string) int {
	values := map[byte]int{'I': 1, 'V': 5, 'X': 10, 'L': 50, 'C': 100, 'D': 500, 'M': 1000}
	if raw == "" {
		return 0
	}
	total := 0
	for i := 0; i < len(raw); i++ {
		value, ok := values[raw[i]]
		if !ok {
			return 0
		}
		if i+1 < len(raw) {
			if next, ok := values[raw[i+1]]; ok && value < next {
				total -= value
				continue
			}
		}
		total += value
	}
	return total
}

func lineEnd(text string, offset int) int {
	if offset >= len(text) {
		return len(text)
	}
	if text[offset] == '\n' {
		return offset + 1
	}
	if next := strings.IndexByte(text[offset:], '\n'); next >= 0 {
		return offset + next + 1
	}
	return len(text)
}

func splitHeading(heading string) (string, string) {
	heading = collapseSpace(heading)
	if i := strings.LastIndex(heading, " by "); i > 0 {
		return strings.TrimSpace(heading[:i]), strings.TrimSpace(heading[i+4:])
	}
	return heading, ""
}

func collapseSpace(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func truncateRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

func leadingDigits(value string) string {
	i := 0
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
	}
	return value[:i]
}

func isDigits(value string) bool {
	return value != "" && leadingDigits(value) == value
}

func parseIntAttr(doc *goquery.Document, selector, attr string) int {
	raw := strings.TrimSpace(doc.Find(selector).First().AttrOr(attr, ""))
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

var (
	startMarkerRE = regexp.MustCompile(`(?m)^[ \t]*\*\*\*[ \t]+START OF (?:THIS|THE) PROJECT GUTENBERG EBOOK.*?\*\*\*[ \t]*$`)
	endMarkerRE   = regexp.MustCompile(`(?m)^[ \t]*\*\*\*[ \t]+END OF (?:THIS|THE) PROJECT GUTENBERG EBOOK.*?\*\*\*[ \t]*$`)

	headingPatterns = []*regexp.Regexp{
		// Chapter 12, CHAPTER IV, Chapitre 3, Kapitel 7, Capítulo 2,
		// Capitolo 9, Hoofdstuk 4, Глава 1, Part II, Tome I. The keyword is
		// case-insensitive, but a roman numeral must be uppercase: this stops
		// prose such as "part de primes" or "livre d'appointements" from being
		// mistaken for a heading.
		regexp.MustCompile(`(?m)^[ \t]*(?i:chapter|chapitre|kapitel|cap[ií]tulo|capitolo|hoofdstuk|глава|part|book|volume|livre|tome|teil|parte|libro)[ \t]+(?:[0-9]+|(?-i:[IVXLCDM]+))(?:[ \t]*[.:\-–—][ \t]*.*|[ \t]+.{1,100})?[ \t]*$`),
		// Standalone Prologue, Introduction, Préface, Vorwort, Epílogo...
		// The case-sensitive alternatives keep ordinary prose lines beginning
		// with "introduction at Rosings..." out of the chapter list.
		regexp.MustCompile(`(?m)^[ \t]*(?:PROLOGUE|Prologue|EPILOGUE|Epilogue|INTRODUCTION|Introduction|PREFACE|Preface|AFTERWORD|Afterword|AVANT-PROPOS|Avant-propos|PRÉFACE|Préface|EPÍLOGO|Epílogo|PRÓLOGO|Prólogo|VORWORT|Vorwort|NACHWORT|Nachwort|PROLOGO|Prologo|EPILOGO|Epilogo|VOORWOORD|Voorwoord|NAWOORD|Nawoord|ПРЕДИСЛОВИЕ|Предисловие|ЭПИЛОГ|Эпилог)[ \t]*[.:\-–—]?[ \t]*$`),
		// Chinese/Japanese numbered chapters, e.g. 第一回　甄士隱...
		regexp.MustCompile(`(?m)^[ \t　]*第[0-9零〇一二三四五六七八九十百千万萬两兩]+[回章节節卷篇話话](?:[ \t　]+.{0,80}|)$`),
	}
	// Plain roman-numeral sections are recognized as a consecutive I, II, ...
	// sequence. This keeps a stray line containing "I" from splitting prose.
	romanSectionRE = regexp.MustCompile(`(?m)^[ \t]*([IVXLCDM]+)[.)]?[ \t]*$`)
)
