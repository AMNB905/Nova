package crawler

import "time"

type Kind string

const (
	KindNovel Kind = "novel"
	KindManga Kind = "manga"
)

func (k Kind) Valid() bool { return k == KindNovel || k == KindManga }

type Capabilities struct {
	Search     bool `json:"search"`
	ResolveURL bool `json:"resolve_url"`
	Browser    bool `json:"browser"`
	Auth       bool `json:"auth"`
}

type Descriptor struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Kind         Kind         `json:"kind"`
	BaseURL      string       `json:"base_url,omitempty"`
	Hosts        []string     `json:"hosts,omitempty"`
	Capabilities Capabilities `json:"capabilities"`
}

// Ref identifies a book, a chapter, or an unresolved source URL.
type Ref struct {
	SourceID  string `json:"source_id,omitempty"`
	BookID    string `json:"book_id,omitempty"`
	ChapterID string `json:"chapter_id,omitempty"`
	URL       string `json:"url,omitempty"`
}

type Book struct {
	SourceID    string     `json:"source_id"`
	ID          string     `json:"id"`
	Kind        Kind       `json:"kind"`
	Title       string     `json:"title"`
	Author      string     `json:"author,omitempty"`
	Language    string     `json:"language,omitempty"`
	Description string     `json:"description,omitempty"`
	CoverURL    string     `json:"cover_url,omitempty"`
	URL         string     `json:"url,omitempty"`
	Status      string     `json:"status,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	Chapters    []Chapter  `json:"chapters,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

type Chapter struct {
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Volume string  `json:"volume,omitempty"`
	Number float64 `json:"number,omitempty"`
	URL    string  `json:"url,omitempty"`
	Locked bool    `json:"locked,omitempty"`
}

// Page is one image of a manga chapter. FetchPage receives this value so the
// source can attach its own auth headers, referer, or decryption.
type Page struct {
	Index    int    `json:"index"`
	URL      string `json:"url"`
	Referer  string `json:"referer,omitempty"`
	Filename string `json:"filename,omitempty"`
}

// ChapterContent is the payload of a chapter: Text for novels, Pages for manga.
type ChapterContent struct {
	Chapter Chapter `json:"chapter"`
	Text    string  `json:"text,omitempty"`
	Pages   []Page  `json:"pages,omitempty"`
}

type SearchQuery struct {
	Keyword string            `json:"keyword"`
	Page    int               `json:"page,omitempty"`
	Limit   int               `json:"limit,omitempty"`
	Filters map[string]string `json:"filters,omitempty"`
}

type SearchResult struct {
	Items   []Book `json:"items"`
	Page    int    `json:"page"`
	HasMore bool   `json:"has_more"`
}

type SearchResponse struct {
	Items  []Book   `json:"items"`
	Errors []string `json:"errors,omitempty"`
}

type SearchOptions struct {
	Sources     []string `json:"sources,omitempty"`
	TotalLimit  int      `json:"total_limit,omitempty"`
	Concurrency int      `json:"concurrency,omitempty"`
}

type DownloadOptions struct {
	OutDir        string   `json:"out_dir,omitempty"`
	Format        string   `json:"format,omitempty"` // auto, txt, cbz, images
	ChapterIDs    []string `json:"chapter_ids,omitempty"`
	Workers       int      `json:"workers,omitempty"`
	IncludeLocked bool     `json:"include_locked,omitempty"`
	SkipExisting  bool     `json:"skip_existing,omitempty"`
}

type DownloadResult struct {
	Book    *Book             `json:"book,omitempty"`
	Files   []string          `json:"files,omitempty"`
	Skipped []string          `json:"skipped,omitempty"`
	Failed  map[string]string `json:"failed,omitempty"`
}
