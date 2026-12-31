package shuhaige

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func TestSearchBookAndChapter(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search.html", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("search method = %s", r.Method)
		}
		_ = r.ParseForm()
		if r.FormValue("searchkey") != "宿命之环" {
			t.Errorf("searchkey = %q", r.FormValue("searchkey"))
		}
		if !strings.Contains(r.Header.Get("Cookie"), "Hm_lpvt_") {
			t.Errorf("missing tracking cookie: %q", r.Header.Get("Cookie"))
		}
		_, _ = io.WriteString(w, `<div id="sitembox">
<dl>
  <dt><img src="https://img.shuhaige.net/16232/168394.jpg"></dt>
  <dd><h3><a href="/16232/">宿命之环</a></h3></dd>
  <dd class="book_other"><span>爱潜水的乌贼</span><span>连载</span><span>玄幻</span><span>100万字</span></dd>
  <dd class="book_des">诡秘世界第二部。</dd>
</dl>
</div>`)
	})
	mux.HandleFunc("/16232/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><head>
<meta property="og:title" content="宿命之环"/>
<meta property="og:image" content="https://img.shuhaige.net/16232/168394.jpg"/>
<meta property="og:novel:author" content="爱潜水的乌贼"/>
<meta property="og:novel:status" content="连载中"/>
<meta property="og:novel:category" content="玄幻"/>
</head><body>
<div id="intro"><p>诡秘世界第二部。</p><p>《宿命之环》小说推荐：<a href="/64596/">全职法师</a></p></div>
<div id="list"><dl>
  <dt>最新章节</dt>
  <dd><a href="/16232/85758631.html">第二章 出发</a></dd>
  <dd><a href="/16232/85758630.html">第一章 开始</a></dd>
</dl></div>
</body></html>`)
	})
	mux.HandleFunc("/16232/85758630.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>
<div class="bookname"><h1>第一章 开始</h1></div>
<div id="content"><p>这是第一章的正文内容，足够长可以阅读。</p><p>第二段正文。</p></div>
</body></html>`)
	})
	mux.HandleFunc("/16232/85758631.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>
<div class="bookname"><h1>第二章 出发</h1></div>
<div id="content"><p>这是第二章的正文内容。</p></div>
</body></html>`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	src, err := New(Options{
		BaseURL: server.URL,
		Client:  crawler.NewHTTPClient(crawler.HTTPClientOptions{MinInterval: 0, Retries: 0}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result, err := src.Search(ctx, crawler.SearchQuery{Keyword: "宿命之环", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 {
		t.Fatalf("search items = %+v", result.Items)
	}
	hit := result.Items[0]
	if hit.ID != "16232" || hit.Title != "宿命之环" || hit.Author != "爱潜水的乌贼" {
		t.Fatalf("unexpected hit: %+v", hit)
	}
	book, err := src.Book(ctx, crawler.Ref{BookID: "16232"})
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Chapters) != 2 || book.Chapters[0].ID != "85758630" || book.Chapters[1].ID != "85758631" {
		t.Fatalf("chapter order/count = %+v", book.Chapters)
	}
	if book.Description != "诡秘世界第二部。" {
		t.Fatalf("description = %q", book.Description)
	}
	content, err := src.Chapter(ctx, crawler.Ref{BookID: "16232"}, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content.Text, "第一章的正文内容") || !strings.Contains(content.Text, "第二段正文") {
		t.Fatalf("chapter text = %q", content.Text)
	}
	// Non-Chinese keywords should not hit the site.
	empty, err := src.Search(ctx, crawler.SearchQuery{Keyword: "Chainsaw Man"})
	if err != nil || len(empty.Items) != 0 {
		t.Fatalf("latin search = %+v, err=%v", empty, err)
	}
	if ref, ok := src.ResolveURL(server.URL + "/16232/85758630.html"); !ok || ref.BookID != "16232" || ref.ChapterID != "85758630" {
		t.Fatalf("ResolveURL = %+v, %v", ref, ok)
	}
}
