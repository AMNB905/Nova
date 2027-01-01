package mangaread

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func newTestSource(t *testing.T) (*Source, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("s") != "One Piece" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`<html><body><div class="c-tabs-item__content">
<div class="tab-thumb"><a href="/manga/one-piece/"><img data-src="/uploads/one-piece.jpg"></a></div>
<div class="tab-summary"><div class="post-title"><h3 class="h4"><a href="/manga/one-piece/">One Piece</a></h3></div><div class="author-content"><a>Oda Eiichiro</a></div></div>
</div><div class="nav-previous"><a href="?paged=2">Older</a></div></body></html>`))
	})
	mux.HandleFunc("/manga/one-piece/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><div class="post-title"><h1>One Piece</h1></div>
<div class="summary_image"><img src="/uploads/one-piece.jpg"></div>
<div class="summary_content"><div class="author-content"><a>Oda Eiichiro</a></div></div>
<div class="post-status"><div class="post-content_item"><div class="summary-heading"><h5>Status</h5></div><div class="summary-content">OnGoing</div></div></div>
<div class="description-summary"><div class="summary__content"><p>A pirate adventure.</p></div></div>
<div class="genres-content"><a>Action</a><a>Adventure</a></div>
<ul class="main version-chap"><li class="wp-manga-chapter"><a href="/manga/one-piece/chapter-3/">Chapter 3</a></li>
<li class="wp-manga-chapter"><a href="/manga/one-piece/chapter-2/">Chapter 2</a></li>
<li class="wp-manga-chapter"><a href="/manga/one-piece/chapter-1/"> Chapter 1 </a></li>
<li class="wp-manga-chapter"><a href="/manga/one-piece/feed/">Feed</a></li></ul>
</body></html>`))
	})
	mux.HandleFunc("/manga/one-piece/chapter-2/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><div class="reading-content">
<img id="image-0" src="
	/uploads/manga/001.jpeg" class="wp-manga-chapter-img">
<img id="image-1" data-src="/uploads/manga/002.jpeg" src="data:image/gif;base64,R0lGOD" class="wp-manga-chapter-img">
</div></body></html>`))
	})
	mux.HandleFunc("/uploads/manga/001.jpeg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("\xff\xd8\xff\xe0fake-jpeg-bytes"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	src, err := New(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	return src, server
}

func TestMangareadSearchBookChapter(t *testing.T) {
	src, server := newTestSource(t)
	res, err := src.Search(context.Background(), crawler.SearchQuery{Keyword: "One Piece", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != "one-piece" || res.Items[0].Title != "One Piece" || res.Items[0].Author != "Oda Eiichiro" {
		t.Fatalf("search = %+v", res.Items)
	}
	if !res.HasMore {
		t.Fatal("expected HasMore from pagination link")
	}
	if res.Items[0].CoverURL != server.URL+"/uploads/one-piece.jpg" {
		t.Fatalf("cover = %q", res.Items[0].CoverURL)
	}

	ref, ok := src.ResolveURL(server.URL + "/manga/one-piece/")
	if !ok || ref.BookID != "one-piece" || ref.ChapterID != "" {
		t.Fatalf("resolve book = %+v ok=%v", ref, ok)
	}
	book, err := src.Book(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "One Piece" || book.Author != "Oda Eiichiro" || book.Status != "OnGoing" || len(book.Tags) != 2 {
		t.Fatalf("book = %+v", book)
	}
	if len(book.Chapters) != 3 {
		t.Fatalf("chapters = %+v", book.Chapters)
	}
	if book.Chapters[0].Title != "Chapter 1" || book.Chapters[0].Number != 1 || book.Chapters[2].Title != "Chapter 3" || book.Chapters[2].Number != 3 {
		t.Fatalf("chapter order = %+v", book.Chapters)
	}
	ch := book.Chapters[1]
	content, err := src.Chapter(context.Background(), ref, ch)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Pages) != 2 {
		t.Fatalf("pages = %+v", content.Pages)
	}
	if content.Pages[0].URL != server.URL+"/uploads/manga/001.jpeg" || content.Pages[1].URL != server.URL+"/uploads/manga/002.jpeg" {
		t.Fatalf("page urls = %+v", content.Pages)
	}
	img, err := src.FetchPage(context.Background(), content.Pages[0])
	if err != nil || !strings.HasPrefix(string(img), "\xff\xd8") {
		t.Fatalf("fetch page err=%v bytes=%q", err, img)
	}
	chapterRef, ok := src.ResolveURL(server.URL + "/manga/one-piece/chapter-2/")
	if !ok || chapterRef.BookID != "one-piece" || chapterRef.ChapterID != "chapter-2" {
		t.Fatalf("resolve chapter = %+v ok=%v", chapterRef, ok)
	}
	if _, ok := src.ResolveURL(server.URL + "/manga/one-piece/feed/"); ok {
		t.Fatal("feed url should not resolve")
	}
}
