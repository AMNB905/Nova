package bzmh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func newTestSource(t *testing.T) (*Source, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if q == "斗破" {
			_, _ = w.Write([]byte(`<html><body>
<a class="dm-card" href="/comic/104.html" title="斗破苍穹"><div class="dm-cover"><img src="https://img.example/cover.jpg"><span class="dm-badge">连载</span></div><h3>斗破苍穹</h3></a>
<a class="dm-card" href="/comic/999.html" title="推荐作品"><div class="dm-cover"><img src="https://img.example/other.jpg"></div><h3>推荐作品</h3></a>
</body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><body><a class="dm-card" href="/comic/999.html" title="推荐作品"><h3>推荐作品</h3></a></body></html>`))
	})
	mux.HandleFunc("/comic/104.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><article>
<div class="dm-detail"><div class="dm-cover"><img src="/storage/cover.jpg"></div><div class="dm-summary">
<h1>斗破苍穹</h1><div class="dm-facts"><span class="dm-status">连载中</span><a href="/tag/41.html">热血</a></div>
<p class="dm-meta">作者：任翔</p></div></div>
<div class="dm-desc"><h2>故事简介</h2><p>这里是属于斗气的世界。</p></div>
<div class="dm-chs" id="dmChapterList" data-order="desc">
<a href="/zhang/95/2064.html">第129话</a>
<a href="/zhang/95/2063.html">第128话</a>
<a href="/zhang/95/2063.html">第128话</a>
<a href="/zhang/95/1919.html">第1话</a>
</div></article></body></html>`))
	})
	mux.HandleFunc("/zhang/95/2064.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><main class="dm-rb-main"><h1>斗破苍穹 第129话</h1>
<img class="reader-img" src="/uploads/p1.jpg">
<img class="reader-img" data-src="/uploads/p2.jpg" src="data:image/gif;base64,R0lGOD">
<img class="reader-img" src="/uploads/p1.jpg">
</main></body></html>`))
	})
	mux.HandleFunc("/uploads/p1.jpg", func(w http.ResponseWriter, r *http.Request) {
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

func TestSearchFiltersRecommendations(t *testing.T) {
	src, _ := newTestSource(t)
	res, err := src.Search(context.Background(), crawler.SearchQuery{Keyword: "斗破"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != "104" || res.Items[0].Title != "斗破苍穹" {
		t.Fatalf("search items = %+v", res.Items)
	}
	empty, err := src.Search(context.Background(), crawler.SearchQuery{Keyword: "不存在的漫画"})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Items) != 0 {
		t.Fatalf("expected recommendations to be filtered, got %+v", empty.Items)
	}
}

func TestBookChaptersAndChapterPages(t *testing.T) {
	src, server := newTestSource(t)
	ref, ok := src.ResolveURL(server.URL + "/comic/104.html")
	if !ok || ref.BookID != "104" {
		t.Fatalf("resolve book = %+v ok=%v", ref, ok)
	}
	book, err := src.Book(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "斗破苍穹" || book.Author != "任翔" || book.Status != "连载中" {
		t.Fatalf("book = %+v", book)
	}
	if len(book.Tags) != 1 || book.Tags[0] != "热血" {
		t.Fatalf("tags = %v", book.Tags)
	}
	if !strings.HasPrefix(book.CoverURL, server.URL+"/storage/cover.jpg") {
		t.Fatalf("cover = %q", book.CoverURL)
	}
	if len(book.Chapters) != 3 {
		t.Fatalf("chapters = %+v", book.Chapters)
	}
	first, last := book.Chapters[0], book.Chapters[2]
	if first.Title != "第1话" || last.Title != "第129话" || last.ID != "95-2064" || last.URL != server.URL+"/zhang/95/2064.html" {
		t.Fatalf("chapter bounds first=%+v last=%+v", first, last)
	}

	content, err := src.Chapter(context.Background(), crawler.Ref{BookID: book.ID}, last)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Pages) != 2 {
		t.Fatalf("pages = %+v", content.Pages)
	}
	if content.Pages[0].URL != server.URL+"/uploads/p1.jpg" || content.Pages[1].URL != server.URL+"/uploads/p2.jpg" {
		t.Fatalf("page urls = %+v", content.Pages)
	}
	img, err := src.FetchPage(context.Background(), content.Pages[0])
	if err != nil || !strings.HasPrefix(string(img), "\xff\xd8") {
		t.Fatalf("fetch page: %q err=%v", img, err)
	}

	chapterRef, ok := src.ResolveURL(server.URL + "/zhang/95/2064.html")
	if !ok || chapterRef.ChapterID != "95-2064" || chapterRef.BookID != "" {
		t.Fatalf("resolve chapter = %+v ok=%v", chapterRef, ok)
	}
	if _, ok := src.ResolveURL("https://example.com/zhang/95/2064.html"); ok {
		t.Fatal("foreign host should not resolve")
	}
	if _, err := url.Parse(book.URL); err != nil {
		t.Fatal(err)
	}
}
