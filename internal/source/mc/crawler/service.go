package crawler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Service is the application-facing Go API. It resolves refs, fans out
// searches, and attaches the downloader.
type Service struct {
	Registry   *Registry
	Downloader *Downloader
}

func NewService(registry *Registry) *Service {
	return &Service{Registry: registry, Downloader: NewDownloader(registry)}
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
		opts.Concurrency = 4
	}
	if opts.Concurrency > 16 {
		opts.Concurrency = 16
	}

	type sourceResult struct {
		id     string
		result SearchResult
		err    error
		ok     bool
	}
	results := make([]sourceResult, len(sources))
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
			case <-ctx.Done():
				results[i] = sourceResult{id: id, err: ctx.Err()}
				return
			}
			res, err := src.Search(ctx, q)
			results[i] = sourceResult{id: id, result: res, err: err, ok: err == nil}
		}(i, id, src)
	}
	wg.Wait()

	response := SearchResponse{Items: make([]Book, 0)}
	var errs []error
	successes := 0
	seen := make(map[string]struct{})

	for _, r := range results {
		if r.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.id, r.err))
			continue
		}
		successes++
		for _, book := range r.result.Items {
			if opts.TotalLimit > 0 && len(response.Items) >= opts.TotalLimit {
				break
			}
			if book.SourceID == "" {
				book.SourceID = r.id
			}
			key := book.SourceID + "\x00" + book.ID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			response.Items = append(response.Items, book)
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
	return book, nil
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
	book, err := src.Book(ctx, ref)
	if err != nil {
		return nil, err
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
