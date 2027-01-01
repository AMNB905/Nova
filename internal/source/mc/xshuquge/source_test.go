package xshuquge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func TestSearchBookNormalizeAndChapter(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("searchkey") != "重生高考前99天" {
			t.Errorf("searchkey = %q", r.Form.Get("searchkey"))
		}
		_, _ = io.WriteString(w, `<div class="bookbox"><div class="bookinfo">
<h4 class="bookname"><a href="/txt/230782/index.html">重生高考前99天</a></h4>
<div class="cat">分类：都市言情</div>
<div class="author">作者：柳岸花又明</div>
<div class="update"><span>最新：</span><a href="/txt/230782/1008.html">年底通知</a></div>
</div></div>`)
	})
	mux.HandleFunc("/txt/230782/index.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><head>
<meta property="og:novel:book_name" content="重生高考前99天"/>
<meta property="og:novel:author" content="柳岸花又明"/>
<meta property="og:novel:status" content="连载"/>
<meta property="og:novel:category" content="都市言情"/>
<meta property="og:description" content="重生高考前的故事。"/>
<meta property="og:image" content="/files/article/image/230/230782/230782s.jpg"/>
</head><body><div class="listmain"><dl>
<dt>最新章节</dt>
<dd><a href="1008.html">年底通知</a></dd>
<dd><a href="1007.html">第56章 最新</a></dd>
<dt>正文卷</dt>
<dd><a href="1001.html">第1章 开始</a></dd>
<dd><a href="1002.html">第2章 继续</a></dd>
<dd><a href="1003.html">上架感言：从沈幼楚到俞弦</a></dd>
<dd><a href="1004.html">第53章 上架感言：从沈幼楚到俞弦</a></dd>
<dd><a href="1005.html">第54章 笨蛋美人</a></dd>
<dd><a href="1006.html">第55章 下一章</a></dd>
<dd><a href="1007.html">第56章 最新</a></dd>
<dd><a href="1008.html">年底通知</a></dd>
</dl></div></body></html>`)
	})
	mux.HandleFunc("/txt/230782/1005.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body><h1>第53章 笨蛋美人</h1>
<div id="content" class="showtxt"><div id="center_tip"><b>最新网址：www.xshuquge.info</b></div>
&nbsp;&nbsp;&nbsp;&nbsp;第一段正文内容。<br/><br/>
&nbsp;&nbsp;&nbsp;&nbsp;第二段正文内容。<br/>
http://www.xshuquge.info/txt/230782/1005.html<br/>
请记住本书首发域名：www.xshuquge.info。书趣阁手机版阅读网址：wap.xshuquge.info
</div></body></html>`)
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
	result, err := src.Search(ctx, crawler.SearchQuery{Keyword: "重生高考前99天", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Items[0].ID != "230782" || result.Items[0].Title != "重生高考前99天" || result.Items[0].Author != "柳岸花又明" {
		t.Fatalf("unexpected search result: %+v", result.Items)
	}
	if len(result.Items[0].Tags) != 1 || result.Items[0].Tags[0] != "都市言情" {
		t.Fatalf("unexpected tags: %+v", result.Items[0].Tags)
	}
	book, err := src.Book(ctx, crawler.Ref{BookID: "230782"})
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "重生高考前99天" || book.Author != "柳岸花又明" || book.CoverURL == "" {
		t.Fatalf("unexpected book: %+v", book)
	}
	if len(book.Chapters) != 5 {
		t.Fatalf("chapters = %d, want 5: %+v", len(book.Chapters), book.Chapters)
	}
	wantTitles := []string{"第1章 开始", "第2章 继续", "第53章 笨蛋美人", "第54章 下一章", "第55章 最新"}
	for i, want := range wantTitles {
		if book.Chapters[i].Title != want {
			t.Fatalf("chapter[%d] title = %q, want %q", i, book.Chapters[i].Title, want)
		}
		if book.Chapters[i].ID == "" || book.Chapters[i].URL == "" {
			t.Fatalf("chapter[%d] missing id/url: %+v", i, book.Chapters[i])
		}
	}
	content, err := src.Chapter(ctx, crawler.Ref{BookID: "230782"}, book.Chapters[2])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content.Text, "第一段正文内容") || !strings.Contains(content.Text, "第二段正文内容") {
		t.Fatalf("chapter text = %q", content.Text)
	}
	for _, bad := range []string{"最新网址", "请记住本书", "书趣阁手机版", "http://www.xshuquge"} {
		if strings.Contains(content.Text, bad) {
			t.Fatalf("chapter text not cleaned (%s): %q", bad, content.Text)
		}
	}
	empty, err := src.Search(ctx, crawler.SearchQuery{Keyword: "Chainsaw Man"})
	if err != nil || len(empty.Items) != 0 {
		t.Fatalf("latin search = %+v, err=%v", empty, err)
	}
	if ref, ok := src.ResolveURL(server.URL + "/txt/230782/1005.html"); !ok || ref.BookID != "230782" || ref.ChapterID != "1005" {
		t.Fatalf("ResolveURL chapter = %+v, %v", ref, ok)
	}
	if ref, ok := src.ResolveURL(server.URL + "/txt/230782/index.html"); !ok || ref.BookID != "230782" {
		t.Fatalf("ResolveURL book = %+v, %v", ref, ok)
	}
}

func TestNormalizeDropsUnnumberedNoticesWithoutRenumbering(t *testing.T) {
	entries := []chapterEntry{
		{id: "1", title: "第1章、开始"},
		{id: "2", title: "上架感言：从沈幼楚到俞弦"},
		{id: "3", title: "第2章、继续"},
		{id: "4", title: "年底常出差，但还是想更新两章"},
		{id: "5", title: "第3章、风云人物"},
	}
	got := normalizeChapterEntries(entries)
	if len(got) != 3 {
		t.Fatalf("normalize = %+v", got)
	}
	for i, want := range []string{"第1章、开始", "第2章、继续", "第3章、风云人物"} {
		if got[i].title != want {
			t.Fatalf("entry[%d] = %q, want %q", i, got[i].title, want)
		}
	}
}
