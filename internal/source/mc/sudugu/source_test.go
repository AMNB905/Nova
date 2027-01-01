package sudugu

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
	mux.HandleFunc("/modules/article/search.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("searchkey") != "重生高考前99天" || r.Form.Get("searchtype") != "articlename" {
			t.Errorf("form = %v", r.Form)
		}
		_, _ = io.WriteString(w, `<div class="item clear"><div class="itemtxt">
<h3><a href="https://www.sudugu.cc/1577/">重生高考前99天</a></h3>
<ul><li>作者：柳岸花又明</li><li>阅读量：100</li></ul>
<p>简介：省直公务员陈着意外重生自己高三的那一年。</p>
</div></div>`)
	})
	mux.HandleFunc("/1577/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>
<div class="item"><img src="/files/article/image/1/1577/1577s.jpg"/>
<div class="itemtxt">
<h1><a href="/1577/">重生高考前99天</a></h1>
<p><span>连载</span><span>都市小说</span></p>
<a href="/authorarticle/1/1/">作者：柳岸花又明</a>
<p>最新三章节</p><ul>
<li><a href="/1577/4591498.html">第918章 所谓「选调生」</a></li>
<li><a href="/1577/4591497.html">第917章 「光」</a></li>
</ul>
</div></div>
<div class="des">省直公务员陈着重生高三。</div>
<div id="list" class="dir clear"><ul>
<li><a href="/1577/4591497.html">第917章 「光」</a></li>
</ul></div></body></html>`)
	})
	mux.HandleFunc("/1577/4591498.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>
<div class="submenu"><h1><a href="/1577/">重生高考前99天</a> &gt; 第918章 所谓「选调生」（1 / 2）</h1></div>
<div class="con">
&emsp;&emsp;第918章 所谓「选调生」<br /><br />
&emsp;&emsp;第一页正文第一段。<br /><br />
&emsp;&emsp;第一页正文第二段。<br />
https://www.sudugu.cc/1577/4591498.html
</div>
<div class="prenext"><span><a href="/1577/4591497.html">上一章</a></span>
<a href="/1577/">目录</a><span><a href="/1577/4591498_2.html">下一页</a></span></div>
</body></html>`)
	})
	mux.HandleFunc("/1577/4591498_2.html", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>
<div class="submenu"><h1><a href="/1577/">重生高考前99天</a> &gt; 第918章 所谓「选调生」（2 / 2）</h1></div>
<div class="con">
&emsp;&emsp;第二页正文第一段。<br /><br />
&emsp;&emsp;第二页正文第二段。<br />
</div>
<div class="prenext"><span><a href="/1577/4591498.html">上一页</a></span>
<a href="/1577/">目录</a><span><a href="/1577/4591499.html">下一章</a></span></div>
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

	result, err := src.Search(ctx, crawler.SearchQuery{Keyword: "重生高考前99天", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Items[0].ID != "1577" || result.Items[0].Title != "重生高考前99天" || result.Items[0].Author != "柳岸花又明" {
		t.Fatalf("search result = %+v", result.Items)
	}

	book, err := src.Book(ctx, crawler.Ref{BookID: "1577"})
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "重生高考前99天" || book.Author != "柳岸花又明" || book.CoverURL != server.URL+"/files/article/image/1/1577/1577s.jpg" {
		t.Fatalf("book = %+v", book)
	}
	if len(book.Chapters) != 2 || book.Chapters[0].ID != "4591497" || book.Chapters[1].Title != "第918章 所谓「选调生」" {
		t.Fatalf("chapters = %+v", book.Chapters)
	}
	if book.Chapters[1].URL != server.URL+"/1577/4591498.html" {
		t.Fatalf("chapter url = %s", book.Chapters[1].URL)
	}

	content, err := src.Chapter(ctx, crawler.Ref{BookID: "1577"}, book.Chapters[1])
	if err != nil {
		t.Fatal(err)
	}
	want := "第一页正文第一段。\n第一页正文第二段。\n第二页正文第一段。\n第二页正文第二段。"
	if content.Text != want {
		t.Fatalf("text = %q, want %q", content.Text, want)
	}
	if strings.Contains(content.Text, "所谓「选调生」") || strings.Contains(content.Text, "sudugu.cc") {
		t.Fatalf("text contains heading or junk: %q", content.Text)
	}
}

func TestResolveURL(t *testing.T) {
	src, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := src.ResolveURL("https://www.sudugu.cc/1577/4591498_2.html")
	if !ok || ref.BookID != "1577" || ref.ChapterID != "4591498" || ref.URL != "https://www.sudugu.cc/1577/4591498.html" {
		t.Fatalf("chapter ref = %+v ok=%v", ref, ok)
	}
	ref, ok = src.ResolveURL("https://www.suduguu.com/6253/")
	if !ok || ref.BookID != "6253" || ref.URL != "https://www.sudugu.cc/6253/" {
		t.Fatalf("book ref = %+v ok=%v", ref, ok)
	}
	if _, ok := src.ResolveURL("https://example.com/1577/"); ok {
		t.Fatal("foreign host should not resolve")
	}
}
