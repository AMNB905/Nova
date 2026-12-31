package gutenberg

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

const testBookID = "1342"

func newTestSource(t *testing.T) (*Source, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/ebooks/search/", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("query"); got != "Pride and Prejudice" {
			t.Errorf("query = %q", got)
		}
		_, _ = w.Write([]byte(`<!doctype html><html><head>
<meta name="totalResults" content="3"><meta name="startIndex" content="1"><meta name="itemsPerPage" content="25">
</head><body><ul class="results">
<li class="booklink"><a class="link" href="/ebooks/1342"><span class="content">
<span class="title">Pride and Prejudice</span><span class="subtitle">Jane Austen</span>
</span></a></li>
<li class="booklink"><a class="link" href="/ebooks/42671"><span class="content">
<span class="title">Pride and Prejudice</span><span class="subtitle">Jane Austen</span>
</span></a></li>
</ul></body></html>`))
	})
	mux.HandleFunc("/ebooks/1342", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><head>
<meta property="og:image" content="https://example.test/cover.jpg">
</head><body>
<h1 id="book_title">Pride and Prejudice by Jane Austen</h1>
<div class="summary-text-container"><span class="readmore-container">A classic novel.<span class="toggle-content"> More summary.</span><label>Read more</label></span></div>
<table id="about_book_table">
<tr><th>Author</th><td><a itemprop="creator">Austen, Jane, 1775-1817</a></td></tr>
<tr><th>Title</th><td>Pride and Prejudice</td></tr>
<tr property="dcterms:language" content="en"><th>Language</th><td>English</td></tr>
<tr property="dcterms:subject"><td><a class="block" href="/ebooks/subject/1">England -- Fiction</a></td></tr>
<tr property="dcterms:subject"><td><a class="block" href="/ebooks/subject/2">Love stories</a></td></tr>
</table></body></html>`))
	})
	mux.HandleFunc("/ebooks/1342.txt.utf-8", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("*** START OF THE PROJECT GUTENBERG EBOOK PRIDE AND PREJUDICE ***\n\n" +
			"Pride and Prejudice\nby Jane Austen\n\n" +
			"Chapter I\nIt is a truth universally acknowledged.\n\n" +
			"Chapter II\nMr. Bennet was among the earliest.\n\n" +
			"*** END OF THE PROJECT GUTENBERG EBOOK PRIDE AND PREJUDICE ***\n"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	src, err := New(Options{
		BaseURL:       server.URL,
		Client:        crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0}),
		SplitChapters: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return src, server
}

func TestGutenbergSearchBookAndChapter(t *testing.T) {
	src, _ := newTestSource(t)
	ctx := context.Background()

	descriptor := src.Descriptor()
	if descriptor.ID != "gutenberg" || descriptor.Kind != crawler.KindNovel || !descriptor.Capabilities.Search {
		t.Fatalf("descriptor = %+v", descriptor)
	}
	if ref, ok := src.ResolveURL("https://www.gutenberg.org/ebooks/1342"); !ok || ref.BookID != "1342" {
		t.Fatalf("resolve ebooks URL = %+v, %v", ref, ok)
	}
	if ref, ok := src.ResolveURL("https://www.gutenberg.org/cache/epub/1342/pg1342.txt"); !ok || ref.BookID != "1342" {
		t.Fatalf("resolve text URL = %+v, %v", ref, ok)
	}
	if _, ok := src.ResolveURL("https://example.com/ebooks/1342"); ok {
		t.Fatal("foreign host accepted")
	}

	search, err := src.Search(ctx, crawler.SearchQuery{Keyword: "Pride and Prejudice", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Items) != 2 || !search.HasMore {
		t.Fatalf("search = %+v", search)
	}
	if search.Items[0].ID != testBookID || search.Items[0].Title != "Pride and Prejudice" || search.Items[0].Author != "Jane Austen" {
		t.Fatalf("search item = %+v", search.Items[0])
	}

	book, err := src.Book(ctx, crawler.Ref{BookID: testBookID})
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "Pride and Prejudice" || book.Author != "Austen, Jane, 1775-1817" || book.Language != "en" {
		t.Fatalf("book = %+v", book)
	}
	if book.CoverURL != "https://example.test/cover.jpg" || len(book.Tags) != 2 {
		t.Fatalf("cover/tags = %+v", book)
	}
	if !strings.Contains(book.Description, "A classic novel.") || !strings.Contains(book.Description, "More summary.") || strings.Contains(book.Description, "Read more") {
		t.Fatalf("description = %q", book.Description)
	}
	if len(book.Chapters) != 2 {
		t.Fatalf("chapters = %d, want 2: %+v", len(book.Chapters), book.Chapters)
	}
	if book.Chapters[0].Title != "Chapter I" || book.Chapters[1].Title != "Chapter II" {
		t.Fatalf("chapter titles = %+v", book.Chapters)
	}

	content, err := src.Chapter(ctx, crawler.Ref{BookID: testBookID}, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content.Text, "Chapter I") || strings.Contains(content.Text, "PROJECT GUTENBERG") {
		t.Fatalf("chapter text leaked title/footer: %q", content.Text)
	}
	if !strings.Contains(content.Text, "truth universally acknowledged") {
		t.Fatalf("chapter text = %q", content.Text)
	}
	if _, err := src.FetchPage(ctx, crawler.Page{}); !errors.Is(err, crawler.ErrUnsupported) {
		t.Fatalf("FetchPage error = %v, want ErrUnsupported", err)
	}
	if _, err := src.Chapter(ctx, crawler.Ref{BookID: testBookID}, crawler.Chapter{ID: "missing"}); !errors.Is(err, crawler.ErrNotFound) {
		t.Fatalf("missing chapter error = %v", err)
	}
}

func TestGutenbergTextChapterSplitting(t *testing.T) {
	text := "Contents\nChapter I\nChapter II\n\nChapter I\nBody one with enough text to survive the minimum section size.\n\nChapter II\nBody two with enough text to survive the minimum section size.\n"
	entry := buildTextEntry(text)
	if len(entry.chapters) != 2 {
		t.Fatalf("table-of-contents duplicate was kept: %+v", entry.chapters)
	}
	if strings.Contains(entry.text[entry.chapters[0].bodyStart:entry.chapters[0].bodyEnd], "Chapter II") {
		t.Fatalf("first chapter overlaps the table of contents: %q", entry.text[:entry.chapters[0].bodyEnd])
	}
	if got := strings.TrimSpace(entry.text[entry.chapters[0].bodyStart:entry.chapters[0].bodyEnd]); got != "Body one with enough text to survive the minimum section size." {
		t.Fatalf("chapter one body = %q", got)
	}

	cjk := "第一回　甲\n正文一有足够的长度通过最小章节阈值，所以不会被当作空章节删除。\n第四回中既將此事表明。\n第三回\n正文三也有足够的长度通过最小章节阈值，所以不会被当作空章节删除。\n"
	entry = buildTextEntry(cjk)
	if len(entry.chapters) != 2 {
		t.Fatalf("CJK chapters = %d, want 2: %+v", len(entry.chapters), entry.chapters)
	}
	if entry.chapters[0].chapter.Title != "第一回　甲" || entry.chapters[1].chapter.Title != "第三回" {
		t.Fatalf("CJK titles = %+v", entry.chapters)
	}

	roman := "One morning, Gregor Samsa woke.\n\nI\n\nFirst section with enough text to survive the minimum section size.\n\nII\n\nSecond section with enough text to survive the minimum section size.\n\nIII\n\nThird section with enough text to survive the minimum section size.\n"
	entry = buildTextEntry(roman)
	if len(entry.chapters) != 3 {
		t.Fatalf("roman sections = %d, want 3: %+v", len(entry.chapters), entry.chapters)
	}

	plain := "A short story without any chapter heading."
	entry = buildTextEntry(plain)
	if len(entry.chapters) != 1 || entry.chapters[0].chapter.ID != "full" {
		t.Fatalf("fallback chapter = %+v", entry.chapters)
	}
}

func TestGutenbergBookWithoutExplicitMetadataFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ebooks/42":
			_, _ = w.Write([]byte(`<h1 id="book_title">Stand by Me by Test Author</h1>`))
		case "/ebooks/42.txt.utf-8":
			_, _ = w.Write([]byte("*** START OF THE PROJECT GUTENBERG EBOOK TEST ***\n\n" +
				"CHAPTER 1. Beginning\n\nThis is chapter one with enough prose to be kept as a section.\n\nCHAPTER 2. End\n\nThis is chapter two with enough prose to be kept as a section.\n\n" +
				"*** END OF THE PROJECT GUTENBERG EBOOK TEST ***\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	src, err := New(Options{
		BaseURL:       server.URL,
		Client:        crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0}),
		SplitChapters: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	book, err := src.Book(context.Background(), crawler.Ref{BookID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "Stand by Me" || book.Author != "Test Author" {
		t.Fatalf("fallback metadata = title %q author %q", book.Title, book.Author)
	}
	if len(book.Chapters) != 2 || book.Chapters[0].Title != "CHAPTER 1. Beginning" {
		t.Fatalf("chapters = %+v", book.Chapters)
	}

	full, err := New(Options{BaseURL: server.URL, Client: crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0})})
	if err != nil {
		t.Fatal(err)
	}
	fullBook, err := full.Book(context.Background(), crawler.Ref{BookID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fullBook.Chapters) != 1 || fullBook.Chapters[0].ID != "full" {
		t.Fatalf("default full-text chapters = %+v", fullBook.Chapters)
	}
	fullContent, err := full.Chapter(context.Background(), crawler.Ref{BookID: "42"}, fullBook.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fullContent.Text, "CHAPTER 1. Beginning") || !strings.Contains(fullContent.Text, "CHAPTER 2. End") {
		t.Fatalf("full-text chapter = %q", fullContent.Text)
	}
}
