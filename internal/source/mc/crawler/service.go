package crawler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultSourceSearchTimeout = 5 * time.Second
	bookCacheTTL               = 15 * time.Minute
	bookCacheMaxEntries        = 256
)

// Service is the application-facing Go API. It resolves refs, fans out
// searches, and attaches the downloader.
type Service struct {
	Registry   *Registry
	Downloader *Downloader

	bookMu    sync.Mutex
	bookCache map[string]bookCacheEntry
}

type bookCacheEntry struct {
	book    *Book
	expires time.Time
}

func NewService(registry *Registry) *Service {
	return &Service{Registry: registry, Downloader: NewDownloader(registry), bookCache: make(map[string]bookCacheEntry)}
}

func (s *Service) Sources() []Descriptor {
	return s.Registry.Sources()
}

func (s *Service) Resolve(rawURL string) (Ref, error) {
	_, ref, err := s.Registry.Resolve(rawURL)
	return ref, err
}

func (s *Service) Search(ctx context.Context, q SearchQuery, opts SearchOptions) (SearchResponse, error) {
	if strings.TrimSpace(q.Keyword) == "" {
		return SearchResponse{}, fmt.Errorf("%w: keyword is empty", ErrInvalidArgument)
	}
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.Limit <= 0 {
		q.Limit = 20
	}

	sources := opts.Sources
	if len(sources) == 0 {
		sources = s.Registry.IDs()
	}
	if len(sources) == 0 {
		return SearchResponse{}, fmt.Errorf("%w: no sources registered", ErrNotFound)
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 8
	}
	if opts.Concurrency > 16 {
		opts.Concurrency = 16
	}

	type sourceResult struct {
		id     string
		result SearchResult
		err    error
	}
	results := make([]sourceResult, len(sources))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, opts.Concurrency)
	var wg sync.WaitGroup

	for i, id := range sources {
		src, err := s.Registry.Get(id)
		if err != nil {
			results[i] = sourceResult{id: id, err: err}
			continue
		}
		wg.Add(1)
		go func(i int, id string, src Source) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-runCtx.Done():
				results[i] = sourceResult{id: id, err: runCtx.Err()}
				return
			}
			searchCtx, searchCancel := context.WithTimeout(runCtx, defaultSourceSearchTimeout)
			defer searchCancel()
			res, err := src.Search(searchCtx, q)
			results[i] = sourceResult{id: id, result: res, err: err}
		}(i, id, src)
	}
	wg.Wait()

	response := SearchResponse{Items: make([]Book, 0)}
	var errs []error
	successes := 0
	sourceLists := make([][]Book, 0, len(results))
	maxLen := 0
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.id, r.err))
			continue
		}
		successes++
		items := make([]Book, 0, len(r.result.Items))
		for _, book := range r.result.Items {
			if book.SourceID == "" {
				book.SourceID = r.id
			}
			items = append(items, book)
		}
		if len(items) > maxLen {
			maxLen = len(items)
		}
		sourceLists = append(sourceLists, items)
	}

	// Interleave results from every source so a small TotalLimit still samples
	// all providers instead of filling up with whichever source answered first.
	seen := make(map[string]struct{})
collect:
	for idx := 0; idx < maxLen; idx++ {
		for _, items := range sourceLists {
			if idx >= len(items) {
				continue
			}
			book := items[idx]
			key := book.SourceID + "\x00" + book.ID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			response.Items = append(response.Items, book)
			if opts.TotalLimit > 0 && len(response.Items) >= opts.TotalLimit {
				break collect
			}
		}
	}
	for _, err := range errs {
		response.Errors = append(response.Errors, err.Error())
	}
	if successes == 0 && len(errs) > 0 {
		return response, errors.Join(errs...)
	}
	return response, nil
}

func (s *Service) Book(ctx context.Context, ref Ref) (*Book, error) {
	src, ref, err := s.resolveRef(ref)
	if err != nil {
		return nil, err
	}
	cacheKey := bookCacheKey(ref)
	if cached := s.cachedBook(cacheKey); cached != nil {
		return cached, nil
	}
	book, err := src.Book(ctx, ref)
	if err != nil {
		return nil, err
	}
	if book == nil {
		return nil, fmt.Errorf("%w: source %q returned a nil book", ErrNotFound, ref.SourceID)
	}
	if book.SourceID == "" {
		book.SourceID = ref.SourceID
	}
	if book.Kind == "" {
		book.Kind = src.Descriptor().Kind
	}
	s.storeBook(cacheKey, book)
	return cloneBook(book), nil
}

func (s *Service) Chapter(ctx context.Context, ref Ref, chapterID string) (*ChapterContent, error) {
	src, ref, err := s.resolveRef(ref)
	if err != nil {
		return nil, err
	}
	if chapterID == "" {
		chapterID = ref.ChapterID
	}
	if chapterID == "" {
		return nil, fmt.Errorf("%w: chapter id is empty", ErrInvalidArgument)
	}
	// Use the service-level book cache so opening multiple chapters of a long
	// novel does not refetch the whole table of contents each time.
	book, err := s.Book(ctx, ref)
	if err != nil {
		return nil, err
	}
	// Re-resolve the source: s.Book may have resolved a URL-only ref.
	resolvedSrc, resolvedRef, resolveErr := s.resolveRef(ref)
	if resolveErr == nil {
		src = resolvedSrc
		ref = resolvedRef
	}
	for _, ch := range book.Chapters {
		if ch.ID != chapterID {
			continue
		}
		content, err := src.Chapter(ctx, ref, ch)
		if err != nil {
			return nil, err
		}
		if content == nil {
			return nil, fmt.Errorf("%w: source %q returned nil chapter content", ErrNotFound, ref.SourceID)
		}
		if content.Chapter.ID == "" {
			content.Chapter = ch
		}
		return content, nil
	}
	return nil, fmt.Errorf("%w: chapter %q in book %q", ErrNotFound, chapterID, ref.BookID)
}

func (s *Service) Download(ctx context.Context, ref Ref, opts DownloadOptions) (*DownloadResult, error) {
	return s.Downloader.Download(ctx, ref, opts)
}

func bookCacheKey(ref Ref) string {
	if strings.TrimSpace(ref.BookID) != "" {
		return ref.SourceID + "\x00" + ref.BookID
	}
	return ref.SourceID + "\x00url:" + ref.URL
}

func (s *Service) cachedBook(key string) *Book {
	if s == nil || key == "" {
		return nil
	}
	s.bookMu.Lock()
	defer s.bookMu.Unlock()
	entry, ok := s.bookCache[key]
	if !ok {
		return nil
	}
	if time.Now().After(entry.expires) {
		delete(s.bookCache, key)
		return nil
	}
	return cloneBook(entry.book)
}

func (s *Service) storeBook(key string, book *Book) {
	if s == nil || key == "" || book == nil {
		return
	}
	s.bookMu.Lock()
	defer s.bookMu.Unlock()
	if s.bookCache == nil {
		s.bookCache = make(map[string]bookCacheEntry)
	}
	if len(s.bookCache) >= bookCacheMaxEntries {
		now := time.Now()
		for k, entry := range s.bookCache {
			if now.After(entry.expires) {
				delete(s.bookCache, k)
			}
		}
		if len(s.bookCache) >= bookCacheMaxEntries {
			for k := range s.bookCache {
				delete(s.bookCache, k)
				break
			}
		}
	}
	s.bookCache[key] = bookCacheEntry{book: cloneBook(book), expires: time.Now().Add(bookCacheTTL)}
}

func cloneBook(book *Book) *Book {
	if book == nil {
		return nil
	}
	cp := *book
	if book.Tags != nil {
		cp.Tags = append([]string(nil), book.Tags...)
	}
	if book.Chapters != nil {
		cp.Chapters = append([]Chapter(nil), book.Chapters...)
	}
	if book.UpdatedAt != nil {
		t := *book.UpdatedAt
		cp.UpdatedAt = &t
	}
	return &cp
}

func (s *Service) resolveRef(ref Ref) (Source, Ref, error) {
	if ref.SourceID == "" {
		if strings.TrimSpace(ref.URL) == "" {
			return nil, ref, fmt.Errorf("%w: source_id or url is required", ErrInvalidArgument)
		}
		src, resolved, err := s.Registry.Resolve(ref.URL)
		if err != nil {
			return nil, ref, err
		}
		ref.SourceID = src.Descriptor().ID
		if ref.BookID == "" {
			ref.BookID = resolved.BookID
		}
		if ref.ChapterID == "" {
			ref.ChapterID = resolved.ChapterID
		}
		return src, ref, nil
	}

	src, err := s.Registry.Get(ref.SourceID)
	if err != nil {
		return nil, ref, err
	}
	if ref.BookID == "" && strings.TrimSpace(ref.URL) != "" {
		if resolved, ok := src.ResolveURL(ref.URL); ok {
			ref.BookID = resolved.BookID
			if ref.ChapterID == "" {
				ref.ChapterID = resolved.ChapterID
			}
		}
	}
	if strings.TrimSpace(ref.BookID) == "" && strings.TrimSpace(ref.URL) == "" {
		return nil, ref, fmt.Errorf("%w: book_id or url is required", ErrInvalidArgument)
	}
	return src, ref, nil
}
