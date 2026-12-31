package crawler

import (
	"context"
	"errors"
)

var (
	ErrNotFound        = errors.New("crawler: not found")
	ErrUnsupported     = errors.New("crawler: unsupported")
	ErrInvalidArgument = errors.New("crawler: invalid argument")
)

// Source is the only interface an adapter needs to implement. A source can
// serve novels, manga, or both; Descriptor().Kind describes its primary kind.
type Source interface {
	Descriptor() Descriptor

	// ResolveURL returns a Ref when rawURL belongs to this source.
	ResolveURL(rawURL string) (Ref, bool)

	// Search returns books matching q. Return ErrUnsupported when the source
	// has no search endpoint.
	Search(ctx context.Context, q SearchQuery) (SearchResult, error)

	// Book returns metadata and the chapter list for ref. ref.URL may be used
	// when ref.BookID is empty.
	Book(ctx context.Context, ref Ref) (*Book, error)

	// Chapter returns the text or image pages of one chapter. The chapter value
	// normally comes from Book().Chapters, so the adapter does not need to
	// fetch the table of contents again.
	Chapter(ctx context.Context, ref Ref, chapter Chapter) (*ChapterContent, error)

	// FetchPage returns the bytes of one manga image.
	FetchPage(ctx context.Context, page Page) ([]byte, error)
}
