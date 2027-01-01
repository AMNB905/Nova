// Package mangadex implements crawler.Source for the public MangaDex HTTP API.
package mangadex

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/source/mc/crawler"
)

const (
	defaultAPIBase   = "https://api.mangadex.org"
	defaultSiteBase  = "https://mangadex.org"
	defaultCoverBase = "https://uploads.mangadex.org"
	apiUserAgent     = "MediaCrawler/0.1 (Go; MangaDex source)"
)

type Options struct {
	ID        string
	Name      string
	Language  string
	DataSaver bool
	APIBase   string
	SiteBase  string
	CoverBase string
	Client    *crawler.HTTPClient
}

type Source struct {
	id         string
	name       string
	language   string
	dataSaver  bool
	apiBase    string
	siteBase   string
	coverBase  string
	client     *crawler.HTTPClient
	descriptor crawler.Descriptor
}

var _ crawler.Source = (*Source)(nil)

func New(opts Options) (*Source, error) {
	if strings.TrimSpace(opts.ID) == "" {
		opts.ID = "mangadex"
	}
	if strings.TrimSpace(opts.Name) == "" {
		opts.Name = "MangaDex"
	}
	if strings.TrimSpace(opts.Language) == "" {
		opts.Language = "en"
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBase), "/")
	if apiBase == "" {
		apiBase = defaultAPIBase
	}
	siteBase := strings.TrimRight(strings.TrimSpace(opts.SiteBase), "/")
	if siteBase == "" {
		siteBase = defaultSiteBase
	}
	coverBase := strings.TrimRight(strings.TrimSpace(opts.CoverBase), "/")
	if coverBase == "" {
		coverBase = defaultCoverBase
	}
	for _, pair := range []struct{ name, value string }{
		{"api_base", apiBase},
		{"site_base", siteBase},
		{"cover_base", coverBase},
	} {
		if err := validateBaseURL(pair.value); err != nil {
			return nil, fmt.Errorf("mangadex: %s: %w", pair.name, err)
		}
	}
	if opts.Client == nil {
		opts.Client = crawler.NewHTTPClient(crawler.HTTPClientOptions{
			UserAgent:   apiUserAgent,
			MinInterval: 250 * time.Millisecond,
			Retries:     2,
		})
	}

	return &Source{
		id:        opts.ID,
		name:      opts.Name,
		language:  strings.ToLower(strings.TrimSpace(opts.Language)),
		dataSaver: opts.DataSaver,
		apiBase:   apiBase,
		siteBase:  siteBase,
		coverBase: coverBase,
		client:    opts.Client,
		descriptor: crawler.Descriptor{
			ID:      opts.ID,
			Name:    opts.Name + " (" + strings.ToLower(strings.TrimSpace(opts.Language)) + ")",
			Kind:    crawler.KindManga,
			BaseURL: siteBase,
			Hosts:   []string{mangadexHost(siteBase), "www.mangadex.org"},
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
	host := mangadexHost(s.siteBase)
	if !strings.EqualFold(u.Hostname(), host) && !strings.EqualFold(u.Hostname(), "www.mangadex.org") {
		return crawler.Ref{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "title" || !isUUID(parts[1]) {
		return crawler.Ref{}, false
	}
	return crawler.Ref{
		SourceID: s.id,
		BookID:   strings.ToLower(parts[1]),
		URL:      rawURL,
	}, true
}

type searchResponse struct {
	Result   string     `json:"result"`
	Response string     `json:"response"`
	Data     []mangaDTO `json:"data"`
	Limit    int        `json:"limit"`
	Offset   int        `json:"offset"`
	Total    int        `json:"total"`
}

type singleMangaResponse struct {
	Result   string   `json:"result"`
	Response string   `json:"response"`
	Data     mangaDTO `json:"data"`
}

type mangaDTO struct {
	ID         string `json:"id"`
	Attributes struct {
		Title       map[string]string   `json:"title"`
		AltTitles   []map[string]string `json:"altTitles"`
		Description map[string]string   `json:"description"`
		Status      string              `json:"status"`
		Year        *int                `json:"year"`
		Tags        []struct {
			Attributes struct {
				Name map[string]string `json:"name"`
			} `json:"attributes"`
		} `json:"tags"`
		ContentRating string `json:"contentRating"`
		UpdatedAt     string `json:"updatedAt"`
	} `json:"attributes"`
	Relationships []relationshipDTO `json:"relationships"`
}

type relationshipDTO struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes struct {
		Name     string `json:"name"`
		FileName string `json:"fileName"`
	} `json:"attributes"`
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
	if limit > 100 {
		limit = 100
	}
	offset := (page - 1) * limit
	if offset < 0 {
		return crawler.SearchResult{}, fmt.Errorf("%w: page is too large", crawler.ErrInvalidArgument)
	}

	params := url.Values{}
	params.Set("title", keyword)
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(offset))
	params.Add("includes[]", "cover_art")
	params.Add("includes[]", "author")
	params.Add("includes[]", "artist")
	params.Add("contentRating[]", "safe")
	params.Add("contentRating[]", "suggestive")
	params.Set("order[relevance]", "desc")

	var response searchResponse
	if err := s.getJSON(ctx, s.endpoint("/manga", params), &response); err != nil {
		return crawler.SearchResult{}, err
	}
	if response.Result != "" && response.Result != "ok" {
		return crawler.SearchResult{}, fmt.Errorf("mangadex: search result %q", response.Result)
	}
	items := make([]crawler.Book, 0, len(response.Data))
	for _, dto := range response.Data {
		items = append(items, s.bookFromDTO(dto))
	}
	total := response.Total
	if total == 0 {
		total = response.Offset + len(items)
	}
	return crawler.SearchResult{
		Items:   items,
		Page:    page,
		HasMore: offset+len(items) < total,
	}, nil
}

func (s *Source) Book(ctx context.Context, ref crawler.Ref) (*crawler.Book, error) {
	mangaID := strings.ToLower(strings.TrimSpace(ref.BookID))
	if mangaID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := s.ResolveURL(ref.URL); ok {
			mangaID = resolved.BookID
		}
	}
	if !isUUID(mangaID) {
		return nil, fmt.Errorf("%w: invalid MangaDex manga id %q", crawler.ErrInvalidArgument, mangaID)
	}

	params := url.Values{}
	params.Add("includes[]", "cover_art")
	params.Add("includes[]", "author")
	params.Add("includes[]", "artist")
	var response singleMangaResponse
	if err := s.getJSON(ctx, s.endpoint("/manga/"+mangaID, params), &response); err != nil {
		return nil, err
	}
	if response.Result != "" && response.Result != "ok" {
		return nil, fmt.Errorf("mangadex: manga result %q", response.Result)
	}
	if response.Data.ID == "" {
		return nil, fmt.Errorf("%w: MangaDex manga %q", crawler.ErrNotFound, mangaID)
	}
	book := s.bookFromDTO(response.Data)
	chapters, err := s.fetchChapters(ctx, mangaID)
	if err != nil {
		return nil, err
	}
	if len(chapters) == 0 {
		return nil, fmt.Errorf("%w: MangaDex manga %q has no readable chapters in language %q", crawler.ErrNotFound, mangaID, s.language)
	}
	book.Chapters = chapters
	return &book, nil
}

func (s *Source) Chapter(ctx context.Context, _ crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	chapterID := strings.ToLower(strings.TrimSpace(chapter.ID))
	if !isUUID(chapterID) {
		return nil, fmt.Errorf("%w: invalid MangaDex chapter id %q", crawler.ErrInvalidArgument, chapter.ID)
	}
	var response atHomeResponse
	if err := s.getJSON(ctx, s.endpoint("/at-home/server/"+chapterID, nil), &response); err != nil {
		return nil, err
	}
	if response.Result != "" && response.Result != "ok" {
		return nil, fmt.Errorf("mangadex: at-home result %q", response.Result)
	}
	if strings.TrimSpace(response.BaseURL) == "" || strings.TrimSpace(response.Chapter.Hash) == "" {
		return nil, fmt.Errorf("mangadex: empty at-home payload for chapter %s", chapterID)
	}
	if err := validateBaseURL(response.BaseURL); err != nil {
		return nil, fmt.Errorf("mangadex: invalid at-home baseUrl: %w", err)
	}

	files := response.Chapter.Data
	mode := "data"
	if s.dataSaver && len(response.Chapter.DataSaver) > 0 {
		files = response.Chapter.DataSaver
		mode = "data-saver"
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%w: chapter %s has no pages", crawler.ErrNotFound, chapterID)
	}

	pages := make([]crawler.Page, 0, len(files))
	base := strings.TrimRight(response.BaseURL, "/")
	for i, name := range files {
		pageURL := base + "/" + mode + "/" + url.PathEscape(response.Chapter.Hash) + "/" + url.PathEscape(name)
		pages = append(pages, crawler.Page{
			Index:    i + 1,
			URL:      pageURL,
			Referer:  s.siteBase + "/",
			Filename: name,
		})
	}
	if strings.TrimSpace(chapter.Title) == "" {
		chapter.Title = "Chapter " + chapter.ID
	}
	return &crawler.ChapterContent{Chapter: chapter, Pages: pages}, nil
}

func (s *Source) FetchPage(ctx context.Context, page crawler.Page) ([]byte, error) {
	referer := page.Referer
	if referer == "" {
		referer = s.siteBase + "/"
	}
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: page.URL,
		Headers: map[string]string{
			"Accept":     "image/avif,image/webp,image/png,image/*,*/*;q=0.8",
			"Referer":    referer,
			"User-Agent": apiUserAgent,
		},
	}, 64<<20)
	if err != nil {
		return nil, err
	}
	if len(resp.Body) == 0 {
		return nil, fmt.Errorf("mangadex: empty page body: %s", page.URL)
	}
	return resp.Body, nil
}

func (s *Source) fetchChapters(ctx context.Context, mangaID string) ([]crawler.Chapter, error) {
	const limit = 100
	var chapters []crawler.Chapter
	seen := make(map[string]struct{})
	offset := 0
	for page := 0; page < 100; page++ {
		params := url.Values{}
		params.Set("limit", strconv.Itoa(limit))
		params.Set("offset", strconv.Itoa(offset))
		params.Set("includeExternalUrl", "0")
		params.Set("order[volume]", "asc")
		params.Set("order[chapter]", "asc")
		if s.language != "all" {
			params.Add("translatedLanguage[]", s.language)
		}
		params.Add("contentRating[]", "safe")
		params.Add("contentRating[]", "suggestive")
		params.Add("includes[]", "scanlation_group")

		var response feedResponse
		if err := s.getJSON(ctx, s.endpoint("/manga/"+mangaID+"/feed", params), &response); err != nil {
			return nil, err
		}
		if response.Result != "" && response.Result != "ok" {
			return nil, fmt.Errorf("mangadex: feed result %q", response.Result)
		}
		for _, dto := range response.Data {
			if dto.Attributes.ExternalURL != "" || dto.Attributes.Pages <= 0 {
				continue
			}
			if _, ok := seen[dto.ID]; ok {
				continue
			}
			seen[dto.ID] = struct{}{}
			chapters = append(chapters, s.chapterFromDTO(dto))
		}
		if len(response.Data) == 0 {
			break
		}
		offset += len(response.Data)
		if response.Total > 0 && offset >= response.Total {
			break
		}
	}
	sort.SliceStable(chapters, func(i, j int) bool {
		vi, vj := parseOrderNumber(chapters[i].Volume), parseOrderNumber(chapters[j].Volume)
		if vi != vj {
			return vi < vj
		}
		if chapters[i].Number != chapters[j].Number {
			return chapters[i].Number < chapters[j].Number
		}
		return chapters[i].ID < chapters[j].ID
	})
	return chapters, nil
}

type feedResponse struct {
	Result   string       `json:"result"`
	Response string       `json:"response"`
	Data     []chapterDTO `json:"data"`
	Limit    int          `json:"limit"`
	Offset   int          `json:"offset"`
	Total    int          `json:"total"`
}

type chapterDTO struct {
	ID         string `json:"id"`
	Attributes struct {
		Volume             string `json:"volume"`
		Chapter            string `json:"chapter"`
		Title              string `json:"title"`
		TranslatedLanguage string `json:"translatedLanguage"`
		Pages              int    `json:"pages"`
		ExternalURL        string `json:"externalUrl"`
	} `json:"attributes"`
	Relationships []relationshipDTO `json:"relationships"`
}

type atHomeResponse struct {
	Result   string `json:"result"`
	Response string `json:"response"`
	BaseURL  string `json:"baseUrl"`
	Chapter  struct {
		Hash      string   `json:"hash"`
		Data      []string `json:"data"`
		DataSaver []string `json:"dataSaver"`
	} `json:"chapter"`
}

func (s *Source) chapterFromDTO(dto chapterDTO) crawler.Chapter {
	number := parseOrderNumber(dto.Attributes.Chapter)
	title := strings.TrimSpace(dto.Attributes.Title)
	numberLabel := strings.TrimSpace(dto.Attributes.Chapter)
	label := "Chapter " + dto.ID
	if numberLabel != "" {
		label = "Chapter " + numberLabel
	}
	if title != "" {
		label += " - " + title
	}
	group := ""
	for _, rel := range dto.Relationships {
		if rel.Type == "scanlation_group" && strings.TrimSpace(rel.Attributes.Name) != "" {
			group = strings.TrimSpace(rel.Attributes.Name)
			break
		}
	}
	if group != "" {
		label += " [" + group + "]"
	}
	if s.language == "all" && dto.Attributes.TranslatedLanguage != "" {
		label += " (" + dto.Attributes.TranslatedLanguage + ")"
	}
	return crawler.Chapter{
		ID:     dto.ID,
		Title:  label,
		Volume: strings.TrimSpace(dto.Attributes.Volume),
		Number: number,
		URL:    s.siteBase + "/chapter/" + dto.ID,
	}
}

func (s *Source) bookFromDTO(dto mangaDTO) crawler.Book {
	language := s.language
	if language == "all" {
		language = ""
	}
	book := crawler.Book{
		SourceID:    s.id,
		ID:          dto.ID,
		Kind:        crawler.KindManga,
		Title:       s.pickLocalized(dto.Attributes.Title, dto.Attributes.AltTitles),
		Language:    language,
		Author:      authorNames(dto.Relationships),
		Description: s.pickLocalized(dto.Attributes.Description, nil),
		URL:         s.siteBase + "/title/" + dto.ID,
		Status:      dto.Attributes.Status,
	}
	for _, rel := range dto.Relationships {
		if rel.Type == "cover_art" && strings.TrimSpace(rel.Attributes.FileName) != "" {
			book.CoverURL = s.coverBase + "/covers/" + url.PathEscape(dto.ID) + "/" + url.PathEscape(rel.Attributes.FileName) + ".512.jpg"
			break
		}
	}
	for _, tag := range dto.Attributes.Tags {
		if name := s.localizedValue(tag.Attributes.Name); name != "" {
			book.Tags = append(book.Tags, name)
		}
	}
	if dto.Attributes.UpdatedAt != "" {
		if t, err := time.Parse(time.RFC3339, dto.Attributes.UpdatedAt); err == nil {
			book.UpdatedAt = &t
		}
	}
	return book
}

func (s *Source) pickLocalized(title map[string]string, alt []map[string]string) string {
	if value := s.localizedValue(title); value != "" {
		return value
	}
	for _, altTitle := range alt {
		if value := s.localizedValue(altTitle); value != "" {
			return value
		}
	}
	return ""
}

func (s *Source) localizedValue(values map[string]string) string {
	if len(values) == 0 {
		return ""
	}
	preferences := []string{"zh", "zh-hk", "zh-hans", "zh-hant", "en", "ja-ro", "ja", s.language}
	for _, lang := range preferences {
		if lang == "" {
			continue
		}
		if value := strings.TrimSpace(values[lang]); value != "" {
			return value
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if value := strings.TrimSpace(values[key]); value != "" {
			return value
		}
	}
	return ""
}

func authorNames(relationships []relationshipDTO) string {
	var authors, artists []string
	seenAuthors := make(map[string]struct{})
	seenArtists := make(map[string]struct{})
	for _, rel := range relationships {
		name := strings.TrimSpace(rel.Attributes.Name)
		if name == "" {
			continue
		}
		switch rel.Type {
		case "author":
			if _, ok := seenAuthors[name]; !ok {
				seenAuthors[name] = struct{}{}
				authors = append(authors, name)
			}
		case "artist":
			if _, ok := seenArtists[name]; !ok {
				seenArtists[name] = struct{}{}
				artists = append(artists, name)
			}
		}
	}
	if len(authors) > 0 {
		return strings.Join(authors, ", ")
	}
	return strings.Join(artists, ", ")
}

func (s *Source) endpoint(path string, params url.Values) string {
	raw := s.apiBase + path
	if len(params) > 0 {
		raw += "?" + params.Encode()
	}
	return raw
}

func (s *Source) getJSON(ctx context.Context, rawURL string, dst any) error {
	resp, err := s.client.Fetch(ctx, crawler.Request{
		URL: rawURL,
		Headers: map[string]string{
			"Accept":     "application/json",
			"User-Agent": apiUserAgent,
		},
	}, 16<<20)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp.Body, dst); err != nil {
		return fmt.Errorf("mangadex: decode %s: %w", rawURL, err)
	}
	return nil
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: %q", crawler.ErrInvalidArgument, raw)
	}
	return nil
}

func mangadexHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func parseOrderNumber(raw string) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(n) {
		return 0
	}
	return n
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
