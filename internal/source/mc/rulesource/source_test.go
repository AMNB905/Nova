package rulesource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func TestRuleSourceSearchBookChapter(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("q"); got != "星" {
			t.Errorf("query = %q, want 星", got)
		}
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<div class="book-item">
				<a class="title" href="/book/1">星海</a>
				<span class="author">甲</span>
				<img class="cover" src="/cover/1.jpg">
				<p class="intro">第一本书</p>
			</div>
			<div class="book-item">
				<a class="title" href="/book/2">星河</a>
				<span class="author">乙</span>
				<img class="cover" src="/cover/2.jpg">
				<p class="intro">第二本书</p>
			</div>
		</body></html>`))
	})
	mux.HandleFunc("/book/1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<h1>星海</h1>
			<span class="author">甲</span>
			<div class="intro">简介正文</div>
			<img class="cover" src="/cover/1.jpg">
			<span class="status">连载</span>
			<div class="tags"><a>科幻</a><a>冒险</a></div>
			<ul id="chapters">
				<li><a href="/read/1/1">第1章 起航</a></li>
				<li><a href="/read/1/2">第2章 星门</a></li>
			</ul>
		</body></html>`))
	})
	mux.HandleFunc("/read/1/1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<h1>第1章 起航</h1>
			<div id="content"><p>第一段。</p><p>第二段。<br>换行</p></div>
			<a class="next" href="/read/1/2">下一页</a>
		</body></html>`))
	})
	mux.HandleFunc("/read/1/2", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<h1>第1章 起航</h1>
			<div id="content"><p>第三段。</p></div>
		</body></html>`))
	})
	mux.HandleFunc("/page.png", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fake-png-bytes"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	src := newTestRuleSource(t, server.URL)

	results, err := src.Search(context.Background(), crawler.SearchQuery{Keyword: "星", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(results.Items) != 1 {
		t.Fatalf("search items = %d, want 1", len(results.Items))
	}
	if !results.HasMore {
		t.Fatalf("HasMore = false, want true")
	}
	first := results.Items[0]
	if first.Title != "星海" || first.Author != "甲" {
		t.Fatalf("unexpected book: %+v", first)
	}
	if first.URL != server.URL+"/book/1" {
		t.Fatalf("book URL = %q", first.URL)
	}
	if first.CoverURL != server.URL+"/cover/1.jpg" {
		t.Fatalf("cover URL = %q", first.CoverURL)
	}
	if first.ID != "1" {
		t.Fatalf("book ID = %q, want 1", first.ID)
	}

	ref := crawler.Ref{SourceID: "test_novel", BookID: "1", URL: server.URL + "/book/1"}
	book, err := src.Book(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "星海" || book.Author != "甲" || book.Status != "连载" {
		t.Fatalf("unexpected book metadata: %+v", book)
	}
	if len(book.Tags) != 2 || book.Tags[0] != "科幻" {
		t.Fatalf("tags = %#v", book.Tags)
	}
	if len(book.Chapters) != 2 {
		t.Fatalf("chapters = %d, want 2", len(book.Chapters))
	}
	if book.Chapters[0].Number != 1 || book.Chapters[1].Number != 2 {
		t.Fatalf("chapter numbers = %v, %v", book.Chapters[0].Number, book.Chapters[1].Number)
	}
	if book.Chapters[0].URL != server.URL+"/read/1/1" {
		t.Fatalf("chapter URL = %q", book.Chapters[0].URL)
	}

	content, err := src.Chapter(context.Background(), ref, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"第一段", "第二段", "换行", "第三段"} {
		if !strings.Contains(content.Text, want) {
			t.Fatalf("chapter text missing %q: %q", want, content.Text)
		}
	}
	if content.Chapter.Title != "第1章 起航" {
		t.Fatalf("chapter title = %q", content.Chapter.Title)
	}

	data, err := src.FetchPage(context.Background(), crawler.Page{URL: server.URL + "/page.png"})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "fake-png-bytes" {
		t.Fatalf("page bytes = %q", data)
	}
}

func TestRuleSourceMangaPages(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/comic/9", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<h1>星图</h1>
			<ul id="chapters"><li><a href="/comic/9/1">第1话</a></li></ul>
		</body></html>`))
	})
	mux.HandleFunc("/comic/9/1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<h1>第1话 起点</h1>
			<div id="images">
				<img data-src="/img/1.webp" src="/placeholder.gif">
				<img data-src="/img/2.png" src="/placeholder.gif">
			</div>
		</body></html>`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	cfg := Config{
		ID: "test_manga", Name: "Test Manga", Kind: "manga", BaseURL: server.URL,
		Hosts: []string{"127.0.0.1"},
		Book: BookConfig{
			Title:    "h1",
			Chapters: ChapterListConfig{Item: "#chapters li", Title: "a", URL: "a@href"},
		},
		Chapter: ChapterConfig{Title: "h1", Pages: "#images img", PageAttr: "data-src"},
	}
	src, err := New(cfg, testClient())
	if err != nil {
		t.Fatal(err)
	}
	ref := crawler.Ref{SourceID: cfg.ID, BookID: "comic:9", URL: server.URL + "/comic/9"}
	book, err := src.Book(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	content, err := src.Chapter(context.Background(), ref, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Pages) != 2 {
		t.Fatalf("pages = %d, want 2", len(content.Pages))
	}
	if content.Pages[0].URL != server.URL+"/img/1.webp" || content.Pages[0].Filename != "001.webp" {
		t.Fatalf("page[0] = %+v", content.Pages[0])
	}
	if content.Pages[1].Filename != "002.png" {
		t.Fatalf("page[1] = %+v", content.Pages[1])
	}
}

func TestExampleConfigsAndPathPrefixes(t *testing.T) {
	configs, err := LoadConfigs("testdata/sources.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 2 {
		t.Fatalf("configs = %d, want 2", len(configs))
	}
	novel, err := New(configs[0], testClient())
	if err != nil {
		t.Fatal(err)
	}
	manga, err := New(configs[1], testClient())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := novel.ResolveURL("https://example.com/comic/1"); ok {
		t.Fatalf("novel source claimed a comic URL")
	}
	ref, ok := novel.ResolveURL("https://example.com/book/1")
	if !ok || ref.BookID != "1" {
		t.Fatalf("novel resolve = %+v, %v", ref, ok)
	}
	if _, ok := manga.ResolveURL("https://example.com/book/1"); ok {
		t.Fatalf("manga source claimed a book URL")
	}
	if _, ok := manga.ResolveURL("https://example.com/comic/1"); !ok {
		t.Fatalf("manga source did not claim /comic/1")
	}
}

func newTestRuleSource(t *testing.T, baseURL string) *Source {
	t.Helper()
	cfg := Config{
		ID: "test_novel", Name: "Test Novel", Kind: "novel", BaseURL: baseURL,
		Hosts: []string{"127.0.0.1"},
		Search: &SearchConfig{
			URLTemplate: "/search?q={query}&page={page}",
			Item:        ".book-item",
			Title:       "a.title",
			URL:         "a.title@href",
			Author:      ".author",
			Cover:       "img.cover@src",
			Description: ".intro",
		},
		Book: BookConfig{
			Title:       "h1",
			Author:      ".author",
			Description: ".intro",
			Cover:       "img.cover@src",
			Status:      ".status",
			Tags:        ".tags a",
			Chapters:    ChapterListConfig{Item: "#chapters li", Title: "a", URL: "a@href"},
		},
		Chapter: ChapterConfig{Title: "h1", Text: "#content", Next: "a.next@href"},
	}
	src, err := New(cfg, testClient())
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func testClient() *crawler.HTTPClient {
	return crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0})
}
