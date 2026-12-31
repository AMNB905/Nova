package biquge345

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ammusic/internal/source/mc/crawler"
)

const testBookID = "157651"

func newTestSource(t *testing.T, handler http.Handler) *Source {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	src, err := New(Options{
		BaseURL:          server.URL,
		Client:           crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0, Timeout: 5 * time.Second}),
		SearchAttempts:   1,
		SearchRetryDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func testHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/s.php":
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			_, _ = w.Write([]byte(`<html><body><ul class="search">
<li><span class="lei"><a href="/sort/3_1/">[都市言情]</a></span><span class="name"><a href="/book/157651/" title="我不是戏神文章列表">我不是戏神</a></span><span class="jie"><a href="/chapter/157651/187684811.html">完本感言。</a></span><span class="zuo"><a href="/author/1">三九音域</a></span></li>
<li><span class="name"><a href="/book/999/">其他</a></span><span class="zuo"><a href="/author/2">作者二</a></span></li>
</ul></body></html>`))
		case "/book/" + testBookID + "/":
			_, _ = w.Write([]byte(`<html><head>
<meta property="og:novel:book_name" content="我不是戏神">
<meta property="og:novel:author" content="三九音域">
<meta property="og:description" content="  赤色流星划过天际。 ">
<meta property="og:image" content="https://example.test/cover.jpg">
<meta property="og:novel:status" content="完结">
<meta property="og:novel:category" content="都市言情">
</head><body>
<ul class="xinchapter"><li><a href="/chapter/157651/999.html">最新九章</a></li></ul>
<ul class="info">
<li><a href="/chapter/157651/111.html" title="第1章 开始">第1章 开始</a></li>
<li><a href="/chapter/157651/222.html">第2章 继续</a></li>
<li><a href="/chapter/157651/222.html">第2章 重复</a></li>
</ul></body></html>`))
		case "/chapter/" + testBookID + "/111.html":
			_, _ = w.Write([]byte(`<html><body><div id="neirong"><h1>第1章 开始</h1></div>
<div id="txt" class="txt"><p style="font-weight:bold">一秒记住【笔趣阁小说网】xbiquge345.com，更新快，无弹窗！</p><br>
第1章 开始<br/>&nbsp;&nbsp;正文第一段。≯<br/>&nbsp;&nbsp;第二段 &amp; 内容。M..coM<br/></div></body></html>`))
		default:
			http.NotFound(w, r)
		}
	})
}

func TestSearchBookAndChapter(t *testing.T) {
	src := newTestSource(t, testHandler())
	ctx := context.Background()

	result, err := src.Search(ctx, crawler.SearchQuery{Keyword: "我不是戏神", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("search results = %+v", result.Items)
	}
	first := result.Items[0]
	if first.ID != testBookID || first.Title != "我不是戏神" || first.Author != "三九音域" || first.Language != "zh" {
		t.Fatalf("first result = %+v", first)
	}
	if len(first.Tags) != 1 || first.Tags[0] != "都市言情" {
		t.Fatalf("first tags = %+v", first.Tags)
	}

	book, err := src.Book(ctx, crawler.Ref{BookID: testBookID})
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "我不是戏神" || book.Author != "三九音域" || book.Description != "赤色流星划过天际。" {
		t.Fatalf("book = %+v", book)
	}
	if book.CoverURL != "https://example.test/cover.jpg" || book.Status != "完结" || book.Kind != crawler.KindNovel {
		t.Fatalf("book metadata = %+v", book)
	}
	if len(book.Chapters) != 2 {
		t.Fatalf("chapters = %+v", book.Chapters)
	}
	if book.Chapters[0].ID != "111" || book.Chapters[0].Title != "第1章 开始" {
		t.Fatalf("chapter[0] = %+v", book.Chapters[0])
	}
	if book.Chapters[1].ID != "222" || book.Chapters[1].Number != 2 {
		t.Fatalf("chapter[1] = %+v", book.Chapters[1])
	}
	if !strings.HasSuffix(book.Chapters[0].URL, "/chapter/157651/111.html") {
		t.Fatalf("chapter URL = %q", book.Chapters[0].URL)
	}

	content, err := src.Chapter(ctx, crawler.Ref{BookID: testBookID}, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if content.Chapter.Title != "第1章 开始" {
		t.Fatalf("chapter title = %q", content.Chapter.Title)
	}
	if content.Text != "正文第一段。\n第二段 & 内容。" {
		t.Fatalf("chapter text = %q", content.Text)
	}
	if _, err := src.FetchPage(ctx, crawler.Page{}); !errors.Is(err, crawler.ErrUnsupported) {
		t.Fatalf("FetchPage error = %v", err)
	}
}

func TestResolveURL(t *testing.T) {
	src, err := New(Options{BaseURL: "https://www.xbiquge345.com"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		raw       string
		bookID    string
		chapterID string
		ok        bool
	}{
		{"https://www.xbiquge345.com/book/157651/", "157651", "", true},
		{"https://www.xbiquge345.com/shu/157651/", "157651", "", true},
		{"https://www.xbiquge345.com/chapter/157651/08848848.html", "157651", "08848848", true},
		{"https://www.xbiquge345.com/chapter/157651/08848848_2.html", "157651", "08848848", true},
		{"https://example.com/book/157651/", "", "", false},
		{"https://www.xbiquge345.com/author/1", "", "", false},
	}
	for _, tc := range cases {
		ref, ok := src.ResolveURL(tc.raw)
		if ok != tc.ok || ref.BookID != tc.bookID || ref.ChapterID != tc.chapterID {
			t.Fatalf("ResolveURL(%q) = %+v, %v", tc.raw, ref, ok)
		}
	}
}

func TestStripTrailingScrapeNoise(t *testing.T) {
	cases := map[string]string{
		"教室中。&":        "教室中。",
		"网吧外。u":        "网吧外。",
		"2008年，4月5日。≯": "2008年，4月5日。",
		"第一段。☆":        "第一段。",
		"“好。”":         "“好。”",
		"省略号……":        "省略号……",
		"第二段 & 内容。":    "第二段 & 内容。",
		"Version 1.0u": "Version 1.0u",
	}
	for input, want := range cases {
		if got := stripTrailingScrapeNoise(input); got != want {
			t.Errorf("stripTrailingScrapeNoise(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSearchRetriesEmptyResult(t *testing.T) {
	var attempts atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/s.php" {
			http.NotFound(w, r)
			return
		}
		if attempts.Add(1) == 1 {
			_, _ = w.Write([]byte(`<html><body><ul class="search"></ul></body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><body><ul class="search">
<li><span class="name"><a href="/book/157651/">我不是戏神</a></span><span class="zuo"><a>三九音域</a></span></li>
</ul></body></html>`))
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	src, err := New(Options{
		BaseURL:          server.URL,
		Client:           crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0, Timeout: 5 * time.Second}),
		SearchAttempts:   2,
		SearchRetryDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := src.Search(context.Background(), crawler.SearchQuery{Keyword: "我不是戏神"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || attempts.Load() != 2 {
		t.Fatalf("result = %+v, attempts = %d", result.Items, attempts.Load())
	}
}
