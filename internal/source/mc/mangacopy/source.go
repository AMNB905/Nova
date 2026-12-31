// Package mangacopy implements crawler.Source for www.mangacopy.com (拷贝漫画).
//
// The site exposes a JSON search API, a server-rendered comic detail page, and
// AES-128-CBC encrypted chapter lists / chapter image lists. The encryption key
// is published in each chapter page as `var cct = '...'`; the source remembers
// it and refreshes it from a chapter page when decryption fails.
package mangacopy

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultBaseURL    = "https://www.mangacopy.com"
	defaultSourceID   = "mangacopy"
	defaultSourceName = "拷贝漫画"
	defaultCCTKey     = "0pozzpvv.nnm.oop"
	browserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	maxSearchBytes  = 4 << 20
	maxBookBytes    = 8 << 20
	maxChapterBytes = 8 << 20
)

var (
	pathWordRE   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	cctRE        = regexp.MustCompile(`var\s+cct\s*=\s*['"]([^'"]+)['"]`)
	contentKeyRE = regexp.MustCompile(`var\s+contentKey\s*=\s*['"]([^'"]+)['"]`)
	numberRE     = regexp.MustCompile(`(\d+(?:\.\d+)?)`)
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

	cctMu sync.RWMutex
	cct   string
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
		return nil, fmt.Errorf("%w: invalid mangacopy base URL %q", crawler.ErrInvalidArgument, baseURL)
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
	for _, host := range []string{"mangacopy.com", "www.mangacopy.com", "m.mangacopy.com"} {
		if !containsFold(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return &Source{
		id:      opts.ID,
		name:    opts.Name,
		baseURL: baseURL,
		client:  opts.Client,
		cct:     defaultCCTKey,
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
	if len(parts) < 2 || parts[0] != "comic" || !pathWordRE.MatchString(parts[1]) {
		return crawler.Ref{}, false
	}
	bookID := parts[1]
	if len(parts) >= 5 && parts[2] == "chapter" && isUUID(parts[3]) {
		return crawler.Ref{
			SourceID:  s.id,
			BookID:    bookID,
			ChapterID: strings.ToLower(parts[3]),
			URL:       s.baseURL + "/comic/" + bookID + "/chapter/" + strings.ToLower(parts[3]),
		}, true
	}
	return crawler.Ref{
		SourceID: s.id,
		BookID:   bookID,
		URL:      s.baseURL + "/comic/" + bookID,
	}, true
}

type searchPayload struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Results struct {
		Total int `json:"total"`
		List  []struct {
			Name     string `json:"name"`
			Alias    string `json:"alias"`
			PathWord string `json:"path_word"`
			Cover    string `json:"cover"`
			Popular  int    `json:"popular"`
			Author   []struct {
				Name string `json:"name"`
			} `json:"author"`
		} `json:"list"`
	} `json:"results"`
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
	if limit > 30 {
		limit = 30
	}
	offset := (page - 1) * limit
	if offset < 0 {
		return crawler.SearchResult{}, fmt.Errorf("%w: page is too large", crawler.ErrInvalidArgument)
	}

	params := url.Values{}
	params.Set("offset", strconv.Itoa(offset))
	params.Set("platform", "2")
	params.Set("limit", strconv.Itoa(limit))
	params.Set("q", keyword)
	params.Set("q_type", "")
	rawURL := s.baseURL + "/api/kb/web/searchda/comics?" + params.Encode()
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: rawURL,
		Headers: map[string]string{
			"Accept":     "application/json, text/plain, */*",
			"Referer":    s.baseURL + "/",
			"User-Agent": browserUserAgent,
		},
	}, maxSearchBytes)
	if err != nil {
		return crawler.SearchResult{}, err
	}
	var payload searchPayload
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return crawler.SearchResult{}, fmt.Errorf("mangacopy: decode search payload: %w", err)
	}
	if payload.Code != 200 {
		msg := strings.TrimSpace(payload.Message)
		if msg == "" {
			msg = "unexpected code"
		}
		return crawler.SearchResult{}, fmt.Errorf("mangacopy: search failed (%d): %s", payload.Code, msg)
	}
	items := make([]crawler.Book, 0, len(payload.Results.List))
	for _, row := range payload.Results.List {
		pathWord := strings.TrimSpace(row.PathWord)
		if pathWord == "" {
			continue
		}
		var authors []string
		for _, a := range row.Author {
			if name := strings.TrimSpace(a.Name); name != "" {
				authors = append(authors, name)
			}
		}
		items = append(items, crawler.Book{
			SourceID: s.id,
			ID:       pathWord,
			Kind:     crawler.KindManga,
			Title:    strings.TrimSpace(row.Name),
			Author:   strings.Join(authors, ", "),
			CoverURL: s.absURL(row.Cover),
			URL:      s.baseURL + "/comic/" + pathWord,
			Language: "zh",
		})
	}
	total := payload.Results.Total
	if total == 0 {
		total = offset + len(items)
	}
	return crawler.SearchResult{
		Items:   items,
		Page:    page,
		HasMore: offset+len(items) < total,
	}, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	bookID := strings.TrimSpace(ref.BookID)
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if !pathWordRE.MatchString(bookID) {
		return nil, fmt.Errorf("%w: invalid mangacopy comic id %q", crawler.ErrInvalidArgument, bookID)
	}
	pageURL := s.baseURL + "/comic/" + bookID
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: pageURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    s.baseURL + "/",
			"User-Agent": browserUserAgent,
		},
	}, maxBookBytes)
	if err != nil {
		return nil, err
	}
	book, firstChapterURL, err := s.parseBookPage(resp.Body, bookID)
	if err != nil {
		return nil, err
	}
	chapters, err := s.fetchChapters(ctx, bookID, firstChapterURL)
	if err != nil {
		return nil, err
	}
	if len(chapters) == 0 {
		return nil, fmt.Errorf("%w: mangacopy comic %q has no chapters", crawler.ErrNotFound, bookID)
	}
	book.Chapters = chapters
	return book, nil
}

func (s *Source) parseBookPage(body []byte, bookID string) (*crawler.Book, string, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, "", fmt.Errorf("mangacopy: parse detail page: %w", err)
	}
	title := strings.TrimSpace(doc.Find("h6[title]").First().AttrOr("title", ""))
	if title == "" {
		title = cleanText(doc.Find("h6").First().Text())
	}
	if title == "" {
		title = strings.TrimSpace(doc.Find(`meta[property="og:title"]`).First().AttrOr("content", ""))
	}
	if title == "" {
		title = bookID
	}
	cover := ""
	img := doc.Find(".comicParticulars-left-img img").First()
	for _, attr := range []string{"data-src", "src"} {
		if v := strings.TrimSpace(img.AttrOr(attr, "")); v != "" {
			cover = s.absURL(v)
			break
		}
	}
	var authors []string
	seenAuthor := make(map[string]struct{})
	doc.Find(`a[href^="/author/"]`).Each(func(_ int, sel *goquery.Selection) {
		name := cleanText(sel.Text())
		if name == "" {
			return
		}
		if _, ok := seenAuthor[name]; ok {
			return
		}
		seenAuthor[name] = struct{}{}
		authors = append(authors, name)
	})
	description := cleanText(doc.Find(".comicParticulars-synopsis p.intro").First().Text())
	if description == "" {
		description = cleanText(doc.Find(".comicParticulars-synopsis .theBoxModel-comic-detail-content").First().Text())
	}
	firstChapterURL := ""
	doc.Find(`a[href*="/chapter/"]`).EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		href := strings.TrimSpace(sel.AttrOr("href", ""))
		if strings.Contains(href, "/comic/"+bookID+"/chapter/") {
			firstChapterURL = s.absURL(href)
			return false
		}
		return true
	})
	return &crawler.Book{
		SourceID:    s.id,
		ID:          bookID,
		Kind:        crawler.KindManga,
		Title:       title,
		Author:      strings.Join(authors, ", "),
		Language:    "zh",
		Description: description,
		CoverURL:    cover,
		URL:         s.baseURL + "/comic/" + bookID,
	}, firstChapterURL, nil
}

type chapterListPayload struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Results string `json:"results"`
}

type chapterList struct {
	Build struct {
		PathWord string `json:"path_word"`
		Type     []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"type"`
	} `json:"build"`
	Groups map[string]struct {
		PathWord string `json:"path_word"`
		Count    int    `json:"count"`
		Name     string `json:"name"`
		Chapters []struct {
			Type int    `json:"type"`
			Name string `json:"name"`
			ID   string `json:"id"`
		} `json:"chapters"`
	} `json:"groups"`
}

func (s *Source) fetchChapters(ctx context.Context, bookID, firstChapterURL string) ([]crawler.Chapter, error) {
	apiURL := s.baseURL + "/comicdetail/" + bookID + "/chapters"
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: apiURL,
		Headers: map[string]string{
			"Accept":     "application/json, text/plain, */*",
			"Referer":    s.baseURL + "/comic/" + bookID,
			"User-Agent": browserUserAgent,
		},
	}, maxBookBytes)
	if err != nil {
		return nil, err
	}
	var payload chapterListPayload
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("mangacopy: decode chapter list: %w", err)
	}
	if payload.Code != 200 {
		return nil, fmt.Errorf("mangacopy: chapter list failed (%d): %s", payload.Code, strings.TrimSpace(payload.Message))
	}
	plain, err := s.decryptPayload(payload.Results, s.getCCT())
	if err != nil {
		if firstChapterURL == "" {
			return nil, fmt.Errorf("mangacopy: decrypt chapter list: %w", err)
		}
		key, keyErr := s.fetchCCT(ctx, firstChapterURL)
		if keyErr != nil {
			return nil, fmt.Errorf("mangacopy: decrypt chapter list: %v (refresh key: %v)", err, keyErr)
		}
		s.setCCT(key)
		plain, err = s.decryptPayload(payload.Results, key)
		if err != nil {
			return nil, fmt.Errorf("mangacopy: decrypt chapter list with refreshed key: %w", err)
		}
	}
	var data chapterList
	if err := json.Unmarshal(plain, &data); err != nil {
		return nil, fmt.Errorf("mangacopy: decode chapter list json: %w", err)
	}
	groupKeys := make([]string, 0, len(data.Groups))
	if _, ok := data.Groups["default"]; ok {
		groupKeys = append(groupKeys, "default")
	}
	others := make([]string, 0, len(data.Groups))
	for key := range data.Groups {
		if key != "default" {
			others = append(others, key)
		}
	}
	sort.Strings(others)
	groupKeys = append(groupKeys, others...)

	chapters := make([]crawler.Chapter, 0)
	seen := make(map[string]struct{})
	for _, groupKey := range groupKeys {
		group := data.Groups[groupKey]
		for _, item := range group.Chapters {
			id := strings.ToLower(strings.TrimSpace(item.ID))
			if !isUUID(id) {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			title := cleanText(item.Name)
			if title == "" {
				title = "第" + strconv.Itoa(len(chapters)+1) + "话"
			}
			number := parseNumber(title)
			if number == 0 {
				number = float64(len(chapters) + 1)
			}
			chapters = append(chapters, crawler.Chapter{
				ID:     id,
				Title:  title,
				Number: number,
				URL:    s.baseURL + "/comic/" + bookID + "/chapter/" + id,
			})
		}
	}
	return chapters, nil
}

func (s *Source) fetchCCT(ctx context.Context, chapterURL string) (string, error) {
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: chapterURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    s.baseURL + "/",
			"User-Agent": browserUserAgent,
		},
	}, maxChapterBytes)
	if err != nil {
		return "", err
	}
	if m := cctRE.FindSubmatch(resp.Body); len(m) == 2 {
		key := string(m[1])
		if len(key) == 16 {
			return key, nil
		}
	}
	return "", fmt.Errorf("cct key not found in chapter page")
}

func (s *Source) Chapter(ctx context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	chapterID := strings.ToLower(strings.TrimSpace(chapter.ID))
	if !isUUID(chapterID) {
		return nil, fmt.Errorf("%w: invalid mangacopy chapter id %q", crawler.ErrInvalidArgument, chapter.ID)
	}
	bookID := ""
	if strings.TrimSpace(chapter.URL) != "" {
		if resolved, ok := s.ResolveURL(chapter.URL); ok {
			bookID = resolved.BookID
		}
	}
	if bookID == "" {
		bookID = strings.TrimSpace(ref.BookID)
	}
	if bookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			bookID = resolved.BookID
		}
	}
	if bookID == "" {
		return nil, fmt.Errorf("%w: mangacopy chapter book id is missing", crawler.ErrInvalidArgument)
	}
	pageURL := s.baseURL + "/comic/" + bookID + "/chapter/" + chapterID
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: pageURL,
		Headers: map[string]string{
			"Accept":     "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Referer":    s.baseURL + "/comic/" + bookID,
			"User-Agent": browserUserAgent,
		},
	}, maxChapterBytes)
	if err != nil {
		return nil, err
	}
	key := s.getCCT()
	if m := cctRE.FindSubmatch(resp.Body); len(m) == 2 && len(m[1]) == 16 {
		key = string(m[1])
		s.setCCT(key)
	}
	keyMatch := contentKeyRE.FindSubmatch(resp.Body)
	if len(keyMatch) != 2 || strings.TrimSpace(string(keyMatch[1])) == "" {
		return nil, fmt.Errorf("%w: mangacopy chapter %q has no content key (may require unlock)", crawler.ErrNotFound, chapterID)
	}
	plain, err := s.decryptPayload(string(keyMatch[1]), key)
	if err != nil {
		return nil, fmt.Errorf("mangacopy: decrypt chapter pages: %w", err)
	}
	var rawPages []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(plain, &rawPages); err != nil {
		return nil, fmt.Errorf("mangacopy: decode chapter pages: %w", err)
	}
	pages := make([]crawler.Page, 0, len(rawPages))
	for _, raw := range rawPages {
		pageURL := s.absURL(raw.URL)
		if pageURL == "" {
			continue
		}
		pages = append(pages, crawler.Page{
			Index:    len(pages) + 1,
			URL:      pageURL,
			Referer:  s.baseURL + "/",
			Filename: fmt.Sprintf("%03d.jpg", len(pages)+1),
		})
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("%w: mangacopy chapter %q has no pages", crawler.ErrNotFound, chapterID)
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
		return nil, fmt.Errorf("mangacopy: empty page body: %s", page.URL)
	}
	return resp.Body, nil
}

func (s *Source) getCCT() string {
	s.cctMu.RLock()
	defer s.cctMu.RUnlock()
	if len(s.cct) == 16 {
		return s.cct
	}
	return defaultCCTKey
}

func (s *Source) setCCT(key string) {
	if len(key) != 16 {
		return
	}
	s.cctMu.Lock()
	s.cct = key
	s.cctMu.Unlock()
}

// decryptPayload decrypts the CopyManga encrypted payload format: a 16-byte
// ASCII IV followed by hex-encoded AES-128-CBC ciphertext (PKCS#7 padded).
func (s *Source) decryptPayload(payload, key string) ([]byte, error) {
	payload = strings.TrimSpace(payload)
	if len(payload) < 16+32 {
		return nil, fmt.Errorf("encrypted payload too short")
	}
	if len(key) != 16 {
		return nil, fmt.Errorf("invalid key length %d", len(key))
	}
	iv := []byte(payload[:16])
	ciphertext, err := hex.DecodeString(payload[16:])
	if err != nil {
		return nil, fmt.Errorf("invalid ciphertext hex: %w", err)
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid ciphertext length %d", len(ciphertext))
	}
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	return pkcs7Unpad(plain, aes.BlockSize)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, fmt.Errorf("invalid padded plaintext")
	}
	pad := int(data[len(data)-1])
	if pad <= 0 || pad > blockSize || pad > len(data) {
		return nil, fmt.Errorf("invalid padding")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, fmt.Errorf("invalid padding")
		}
	}
	return data[:len(data)-pad], nil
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
		if n, err := strconv.ParseFloat(m[1], 64); err == nil {
			return n
		}
	}
	return 0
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

func isUUID(raw string) bool {
	if len(raw) != 36 {
		return false
	}
	for i, ch := range raw {
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
				return false
			}
		}
	}
	return true
}
