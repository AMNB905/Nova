package biquge5

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func TestSearchBookAndPagedChapter(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search.php", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "宿命之环" {
			t.Errorf("q = %q", r.URL.Query().Get("q"))
		}
		_, _ = io.WriteString(w, `<div><dl>
<dt><a href="/0_107/"><img src="/images/0/107/107s.jpg" alt="宿命之环"></a></dt>
<dd><h3><a href="/0_107/">[玄幻]宿命之环</a></h3></dd>
<dd class="book_other">作者：<span>爱潜水的乌贼</span></dd>
<dd class="book_other">状态：连载</dd>
<dd class="book_other">最新章节：<a href="/0_107/1628093.html">第二章</a></dd>
</dl></div>`)
	})
	mux.HandleFunc("/0_107/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><head>
<meta property="og:novel:book_name" content="宿命之环"/>
<meta property="og:novel:author" content="爱潜水的乌贼"/>
<meta property="og:novel:category" content="玄幻小说"/>
<meta property="og:description" content="诡秘世界第二部。"/>
<meta property="og:image" content="//www.biquge5.com/images/0/107/107s.jpg"/>
</head><body>
<a href="/0_107/1628092.html">第一章 开始</a>
<a href="/0_107/index_2.html">下一页</a>
</body></html>`)
	})
	mux.HandleFunc("/0_107/index_2.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>
<a href="/0_107/1628093.html">第二章 出发</a>
<a href="/0_107/1628092.html">第一章 开始</a>
</body></html>`)
	})
	mux.HandleFunc("/0_107/1628092.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body><h1>第一章 开始</h1>
<article class="font_max"><br>&nbsp;&nbsp;第(1/2)页<br>&nbsp;&nbsp;第一页正文内容。<br></article>
</body></html>`)
	})
	mux.HandleFunc("/0_107/1628092_2.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body><h1>第一章 开始</h1>
<article class="font_max"><br>&nbsp;&nbsp;第(2/2)页<br>&nbsp;&nbsp;第二页正文内容。<br></article>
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
	if len(result.Items) != 1 || result.Items[0].ID != "0_107" || result.Items[0].Title != "宿命之环" || result.Items[0].Author != "爱潜水的乌贼" {
		t.Fatalf("unexpected search result: %+v", result.Items)
	}
	book, err := src.Book(ctx, crawler.Ref{BookID: "0_107"})
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Chapters) != 2 || book.Chapters[0].ID != "1628092" || book.Chapters[1].ID != "1628093" {
		t.Fatalf("unexpected chapters: %+v", book.Chapters)
	}
	content, err := src.Chapter(ctx, crawler.Ref{BookID: "0_107"}, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content.Text, "第一页正文内容") || !strings.Contains(content.Text, "第二页正文内容") {
		t.Fatalf("chapter text = %q", content.Text)
	}
	if strings.Contains(content.Text, "第(1/2)页") || strings.Contains(content.Text, "第(2/2)页") {
		t.Fatalf("page marker not cleaned: %q", content.Text)
	}
	empty, err := src.Search(ctx, crawler.SearchQuery{Keyword: "Chainsaw Man"})
	if err != nil || len(empty.Items) != 0 {
		t.Fatalf("latin search = %+v, err=%v", empty, err)
	}
	if ref, ok := src.ResolveURL(server.URL + "/0_107/1628092.html"); !ok || ref.BookID != "0_107" || ref.ChapterID != "1628092" {
		t.Fatalf("ResolveURL = %+v, %v", ref, ok)
	}
}
