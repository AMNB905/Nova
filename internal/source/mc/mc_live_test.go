package mc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/security"
	"ammusic/internal/source/mc/crawler"
)

// TestLiveHTTP 用真实网络源验证并入后的 /mc/api 接口：
// 热门网络小说（笔趣阁345）、热门漫画（MangaDex）与公版小说（Gutenberg）
// 都能返回可阅读的正文 / 漫画页面。运行：MC_LIVE=1 go test ./internal/source/mc -run TestLiveHTTP -v
func TestLiveHTTP(t *testing.T) {
	if os.Getenv("MC_LIVE") != "1" {
		t.Skip("set MC_LIVE=1 to hit the live sources")
	}
	cfg := config.Default()
	cfg.RedisAddr = ""
	cfg.DataDir = t.TempDir()
	kv := cache.NewMemory()
	guard := security.NewGuard(cfg.Security, kv)
	d := &deps.Deps{Cfg: cfg, KV: kv, Guard: guard}
	mux := http.NewServeMux()
	Register(mux, d)
	ticket, sessionKey, _ := guard.IssueTicket(context.Background(), "devhash", "k1", security.Ticket{})
	e := &testEnv{mux: mux, cfg: cfg, ticket: ticket, sessionKey: sessionKey}

	// 1. sources 列表
	rec := e.do(t, http.MethodGet, "/mc/api/sources", nil, true)
	var srcList struct {
		Sources []crawler.Descriptor `json:"sources"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, rec), &srcList); err != nil {
		t.Fatalf("sources: %v", err)
	}
	ids := make([]string, 0, len(srcList.Sources))
	for _, s := range srcList.Sources {
		ids = append(ids, s.ID)
	}
	t.Logf("sources: %s", strings.Join(ids, ", "))
	for _, want := range []string{"mangadex-en", "mangadex-zh-hk", "gutenberg", "biquge345", "mangacopy", "bzmh", "mangaread", "shuhaige", "biquge5", "xshuquge", "sudugu"} {
		found := false
		for _, id := range ids {
			if id == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("source %q missing from %v", want, ids)
		}
	}

	// 2. 热门网络小说：笔趣阁345
	t.Run("biquge345", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "我不是戏神", "sources": []string{"biquge345"}, "limit": 5, "total_limit": 5,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("biquge345 search returned no items, errors=%v", search.Errors)
		}
		bookHit := search.Items[0]
		t.Logf("search hit: id=%s title=%s author=%s tags=%v", bookHit.ID, bookHit.Title, bookHit.Author, bookHit.Tags)

		rec = e.do(t, http.MethodGet, "/mc/api/book?source=biquge345&book_id="+url.QueryEscape(bookHit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) == 0 || book.Title == "" {
			t.Fatalf("book has no chapters: %+v", book)
		}
		t.Logf("book: %s chapters=%d status=%s", book.Title, len(book.Chapters), book.Status)

		chapter := book.Chapters[0]
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=biquge345&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(chapter.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		text := strings.TrimSpace(content.Text)
		cjk := countHan(text)
		if len([]rune(text)) < 200 || cjk < 100 {
			t.Fatalf("chapter text not readable: runes=%d han=%d text=%q", len([]rune(text)), cjk, trimText(text, 120))
		}
		t.Logf("chapter: %s runes=%d han=%d preview=%q", content.Chapter.Title, len([]rune(text)), cjk, trimText(text, 60))
	})

	// 3. 热门漫画：MangaDex（英文源，章节最多）
	t.Run("mangadex", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "Chainsaw Man", "sources": []string{"mangadex-en"}, "limit": 5, "total_limit": 5,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("mangadex search returned no items, errors=%v", search.Errors)
		}
		mangaHit := search.Items[0]
		t.Logf("search hit: id=%s title=%s author=%s status=%s", mangaHit.ID, mangaHit.Title, mangaHit.Author, mangaHit.Status)

		start := time.Now()
		rec = e.do(t, http.MethodGet, "/mc/api/book?source=mangadex-en&book_id="+url.QueryEscape(mangaHit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) == 0 {
			t.Fatalf("manga book has no chapters: %+v", book)
		}
		t.Logf("manga: %s chapters=%d (%.1fs)", book.Title, len(book.Chapters), time.Since(start).Seconds())

		// 取中间章节，避免最新章可能刚上传尚未就绪
		chapter := book.Chapters[len(book.Chapters)/2]
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=mangadex-en&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(chapter.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		if len(content.Pages) == 0 {
			t.Fatalf("manga chapter has no pages: %+v", content.Chapter)
		}
		t.Logf("manga chapter: %s pages=%d first=%s", content.Chapter.Title, len(content.Pages), content.Pages[0].URL)

		// 实际拉取第一页图片，确认可解码为图片而不是占位/错误页
		liveSvc := buildService(cfg.MC)
		src, err := liveSvc.Registry.Get("mangadex-en")
		if err != nil {
			t.Fatalf("get source: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		img, err := src.FetchPage(ctx, content.Pages[0])
		if err != nil {
			t.Fatalf("fetch page: %v", err)
		}
		kind := http.DetectContentType(img)
		if !strings.HasPrefix(kind, "image/") || len(img) < 4096 {
			t.Fatalf("page payload not an image: %s %d bytes", kind, len(img))
		}
		t.Logf("first page image: %s %d bytes", kind, len(img))
	})

	// 4. 公版小说：Project Gutenberg
	t.Run("gutenberg", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "Pride and Prejudice", "sources": []string{"gutenberg"}, "limit": 5, "total_limit": 3,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("gutenberg search returned no items, errors=%v", search.Errors)
		}
		hit := search.Items[0]
		rec = e.do(t, http.MethodGet, "/mc/api/book?source=gutenberg&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) == 0 {
			t.Fatalf("gutenberg book has no chapters: %+v", book)
		}
		ch := book.Chapters[0]
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=gutenberg&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(ch.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		text := strings.TrimSpace(content.Text)
		if len(text) < 1000 {
			t.Fatalf("gutenberg text too short: %d runes", len([]rune(text)))
		}
		t.Logf("gutenberg: %s (%s) chapter=%s runes=%d", book.Title, book.Author, content.Chapter.Title, len([]rune(text)))
	})

	// 5. 角色别名搜索：错别字/角色名解析为作品名，返回可阅读的漫画
	t.Run("alias", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "水源千鹤", "limit": 10, "total_limit": 20,
		})
		start := time.Now()
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("alias search returned no items, errors=%v", search.Errors)
		}
		found := false
		for _, item := range search.Items {
			if strings.Contains(item.Title, "租借女友") || strings.Contains(strings.ToLower(item.Title), "kanojo") {
				found = true
				break
			}
		}
		if !found {
			top := search.Items
			if len(top) > 5 {
				top = top[:5]
			}
			t.Fatalf("alias search did not surface 租借女友: %+v", top)
		}
		t.Logf("alias search: items=%d in %.2fs", len(search.Items), time.Since(start).Seconds())
	})

	// 5b. 出版名/网文名别名搜索：《重生高考99天》原名《都重生了谁考公务员啊》
	t.Run("alias_novel", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "重生高考99天", "limit": 10, "total_limit": 20,
		})
		start := time.Now()
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		var hit *crawler.Book
		for i := range search.Items {
			item := &search.Items[i]
			if strings.Contains(item.Title, "都重生了谁考公务员啊") || strings.Contains(item.Title, "重生高考99天") {
				hit = item
				break
			}
		}
		if hit == nil {
			t.Fatalf("alias_novel search did not surface 都重生了谁考公务员啊: %+v", search.Items)
		}
		t.Logf("alias_novel hit: source=%s id=%s title=%s author=%s (%.2fs)", hit.SourceID, hit.ID, hit.Title, hit.Author, time.Since(start).Seconds())

		rec = e.do(t, http.MethodGet, "/mc/api/book?source="+url.QueryEscape(hit.SourceID)+"&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) == 0 {
			t.Fatalf("book has no chapters: %+v", book)
		}
		ch := book.Chapters[0]
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source="+url.QueryEscape(hit.SourceID)+"&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(ch.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		text := strings.TrimSpace(content.Text)
		if len([]rune(text)) < 200 || countHan(text) < 100 {
			t.Fatalf("chapter text not readable: runes=%d han=%d text=%q", len([]rune(text)), countHan(text), trimText(text, 120))
		}
		t.Logf("alias_novel: %s chapters=%d chapter=%s runes=%d preview=%q", book.Title, len(book.Chapters), content.Chapter.Title, len([]rune(text)), trimText(text, 60))
	})

	// 5c. 书趣阁：完整目录补齐《重生高考前99天》第 1–918 章
	t.Run("xshuquge", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "重生高考前99天", "sources": []string{"xshuquge"}, "limit": 5, "total_limit": 5,
		})
		start := time.Now()
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("xshuquge search returned no items, errors=%v", search.Errors)
		}
		hit := search.Items[0]
		if hit.SourceID != "xshuquge" || hit.ID != "230782" || hit.Author != "柳岸花又明" {
			t.Fatalf("unexpected xshuquge hit: %+v", hit)
		}
		rec = e.do(t, http.MethodGet, "/mc/api/book?source=xshuquge&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) < 918 {
			t.Fatalf("xshuquge chapters = %d, want >= 918", len(book.Chapters))
		}
		first := book.Chapters[0]
		targetIdx := -1
		for i := range book.Chapters {
			if strings.Contains(book.Chapters[i].Title, "第918章") && strings.Contains(book.Chapters[i].Title, "风云人物") {
				targetIdx = i
				break
			}
		}
		if !strings.Contains(first.Title, "第1章") || targetIdx < 0 {
			t.Fatalf("unexpected chapter bounds: first=%q chapters=%d missing 918 风云人物", first.Title, len(book.Chapters))
		}
		last := book.Chapters[targetIdx]
		t.Logf("xshuquge: %s (%s) chapters=%d first=%q target=%q last=%q (%.2fs)", book.Title, book.Author, len(book.Chapters), first.Title, last.Title, book.Chapters[len(book.Chapters)-1].Title, time.Since(start).Seconds())

		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=xshuquge&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(first.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		text := strings.TrimSpace(content.Text)
		if len([]rune(text)) < 200 || countHan(text) < 100 {
			t.Fatalf("xshuquge chapter text not readable: runes=%d han=%d text=%q", len([]rune(text)), countHan(text), trimText(text, 120))
		}
		if strings.Contains(text, "最新网址") || strings.Contains(text, "请记住本书") {
			t.Fatalf("xshuquge chapter text not cleaned: %q", trimText(text, 120))
		}
		t.Logf("xshuquge chapter: %s runes=%d preview=%q", content.Chapter.Title, len([]rune(text)), trimText(text, 60))
	})

	// 6. 书海阁网络小说
	t.Run("shuhaige", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "宿命之环", "sources": []string{"shuhaige"}, "limit": 5, "total_limit": 5,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("shuhaige search returned no items, errors=%v", search.Errors)
		}
		hit := search.Items[0]
		rec = e.do(t, http.MethodGet, "/mc/api/book?source=shuhaige&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) == 0 {
			t.Fatalf("shuhaige book has no chapters: %+v", book)
		}
		ch := book.Chapters[0]
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=shuhaige&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(ch.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		text := strings.TrimSpace(content.Text)
		if len([]rune(text)) < 200 || countHan(text) < 100 {
			t.Fatalf("shuhaige chapter not readable: runes=%d han=%d", len([]rune(text)), countHan(text))
		}
		t.Logf("shuhaige: %s chapters=%d chapter=%s runes=%d", book.Title, len(book.Chapters), content.Chapter.Title, len([]rune(text)))
	})

	// 7. CopyManga 漫画
	t.Run("mangacopy", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "海贼王", "sources": []string{"mangacopy"}, "limit": 3, "total_limit": 3,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("mangacopy search returned no items, errors=%v", search.Errors)
		}
		hit := search.Items[0]
		rec = e.do(t, http.MethodGet, "/mc/api/book?source=mangacopy&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) == 0 {
			t.Fatalf("mangacopy book has no chapters: %+v", book)
		}
		ch := book.Chapters[0]
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=mangacopy&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(ch.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		if len(content.Pages) == 0 {
			t.Fatalf("mangacopy chapter has no pages: %+v", content.Chapter)
		}
		liveSvc := buildService(cfg.MC)
		src, err := liveSvc.Registry.Get("mangacopy")
		if err != nil {
			t.Fatalf("get source: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		img, err := src.FetchPage(ctx, content.Pages[0])
		if err != nil {
			t.Fatalf("fetch page: %v", err)
		}
		kind := http.DetectContentType(img)
		if !strings.HasPrefix(kind, "image/") || len(img) < 4096 {
			t.Fatalf("mangacopy page not an image: %s %d bytes", kind, len(img))
		}
		t.Logf("mangacopy: %s chapters=%d chapter=%s pages=%d first=%s %d bytes", book.Title, len(book.Chapters), content.Chapter.Title, len(content.Pages), kind, len(img))
	})

	// 7b. 包子漫画：中文热门作品、完整目录与真实图片
	t.Run("bzmh", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "斗破苍穹", "sources": []string{"bzmh"}, "limit": 3, "total_limit": 3,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("bzmh search returned no items, errors=%v", search.Errors)
		}
		hit := search.Items[0]
		if hit.Title == "" || hit.ID == "" {
			t.Fatalf("unexpected bzmh hit: %+v", hit)
		}
		t.Logf("bzmh search hit: id=%s title=%s cover=%s", hit.ID, hit.Title, hit.CoverURL)

		rec = e.do(t, http.MethodGet, "/mc/api/book?source=bzmh&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) < 50 {
			t.Fatalf("bzmh book has too few chapters: %d", len(book.Chapters))
		}
		ch := book.Chapters[len(book.Chapters)-1]
		t.Logf("bzmh book: %s author=%s status=%s chapters=%d last=%q url=%s", book.Title, book.Author, book.Status, len(book.Chapters), ch.Title, ch.URL)

		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=bzmh&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(ch.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		if len(content.Pages) == 0 {
			t.Fatalf("bzmh chapter has no pages: %+v", content.Chapter)
		}
		liveSvc := buildService(cfg.MC)
		src, err := liveSvc.Registry.Get("bzmh")
		if err != nil {
			t.Fatalf("get source: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		img, err := src.FetchPage(ctx, content.Pages[0])
		if err != nil {
			t.Fatalf("fetch page: %v", err)
		}
		kind := http.DetectContentType(img)
		if !strings.HasPrefix(kind, "image/") || len(img) < 4096 {
			t.Fatalf("bzmh page not an image: %s %d bytes", kind, len(img))
		}
		t.Logf("bzmh chapter: %s pages=%d first=%s %d bytes", content.Chapter.Title, len(content.Pages), kind, len(img))
	})

	// 7c. MangaReader：英文大目录、千章级完整目录与真实图片
	t.Run("mangaread", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "One Piece", "sources": []string{"mangaread"}, "limit": 10, "total_limit": 10,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("mangaread search returned no items, errors=%v", search.Errors)
		}
		var hit *crawler.Book
		for i := range search.Items {
			if strings.EqualFold(strings.TrimSpace(search.Items[i].Title), "One Piece") || search.Items[i].ID == "one-piece" {
				hit = &search.Items[i]
				break
			}
		}
		if hit == nil {
			hit = &search.Items[0]
		}
		t.Logf("mangaread search hit: id=%s title=%s", hit.ID, hit.Title)

		rec = e.do(t, http.MethodGet, "/mc/api/book?source=mangaread&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		if len(book.Chapters) < 100 {
			t.Fatalf("mangaread book has too few chapters: %d (%s)", len(book.Chapters), book.Title)
		}
		first := book.Chapters[0]
		last := book.Chapters[len(book.Chapters)-1]
		t.Logf("mangaread book: %s author=%s status=%s chapters=%d first=%q last=%q", book.Title, book.Author, book.Status, len(book.Chapters), first.Title, last.Title)
		ch := book.Chapters[len(book.Chapters)/2]

		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=mangaread&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(ch.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		if len(content.Pages) == 0 {
			t.Fatalf("mangaread chapter has no pages: %+v", content.Chapter)
		}
		liveSvc := buildService(cfg.MC)
		src, err := liveSvc.Registry.Get("mangaread")
		if err != nil {
			t.Fatalf("get source: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		img, err := src.FetchPage(ctx, content.Pages[0])
		if err != nil {
			t.Fatalf("fetch page: %v", err)
		}
		kind := http.DetectContentType(img)
		if !strings.HasPrefix(kind, "image/") || len(img) < 4096 {
			t.Fatalf("mangaread page not an image: %s %d bytes", kind, len(img))
		}
		t.Logf("mangaread chapter: %s pages=%d first=%s %d bytes", content.Chapter.Title, len(content.Pages), kind, len(img))
	})

	// 8. 速读谷：多页分页章节合并为完整正文
	t.Run("sudugu", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"keyword": "重生高考前99天", "sources": []string{"sudugu"}, "limit": 5, "total_limit": 5,
		})
		rec := e.do(t, http.MethodPost, "/mc/api/search", body, true)
		var search crawler.SearchResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(search.Items) == 0 {
			t.Fatalf("sudugu search returned no items, errors=%v", search.Errors)
		}
		hit := search.Items[0]
		rec = e.do(t, http.MethodGet, "/mc/api/book?source=sudugu&book_id="+url.QueryEscape(hit.ID), nil, true)
		var book crawler.Book
		if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil {
			t.Fatalf("book: %v", err)
		}
		var target crawler.Chapter
		for _, ch := range book.Chapters {
			if strings.Contains(ch.Title, "选调生") {
				target = ch
				break
			}
		}
		if target.ID == "" {
			t.Fatalf("sudugu book %s (%d chapters) missing 选调生 chapter", book.Title, len(book.Chapters))
		}
		rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=sudugu&book_id="+url.QueryEscape(book.ID)+"&chapter_id="+url.QueryEscape(target.ID), nil, true)
		var content crawler.ChapterContent
		if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil {
			t.Fatalf("chapter: %v", err)
		}
		text := strings.TrimSpace(content.Text)
		if len([]rune(text)) < 2500 || !strings.Contains(text, "柚米2的手机发布会") {
			t.Fatalf("sudugu merged chapter not complete: runes=%d preview=%q", len([]rune(text)), trimText(text, 160))
		}
		for _, junk := range []string{"朱元璋", "周启良", "洛零", "花轻言", "陈祖义"} {
			if strings.Contains(text, junk) {
				t.Fatalf("sudugu chapter contains anti-theft junk %q", junk)
			}
		}
		t.Logf("sudugu: %s chapters=%d chapter=%s runes=%d tail=%q", book.Title, len(book.Chapters), content.Chapter.Title, len([]rune(text)), trimText(text[len(text)-90:], 90))
	})

	// 9. 热门聚合：中英文热门漫画应来自多个源
	t.Run("hot", func(t *testing.T) {
		start := time.Now()
		rec := e.do(t, http.MethodGet, "/mc/api/hot", nil, true)
		var hot hotResponse
		if err := json.Unmarshal(decodeEnvelope(t, rec), &hot); err != nil {
			t.Fatalf("hot: %v", err)
		}
		if len(hot.Novels) == 0 || len(hot.Manga) < 8 {
			t.Fatalf("hot too sparse: novels=%d manga=%d", len(hot.Novels), len(hot.Manga))
		}
		sources := make(map[string]int)
		for _, book := range hot.Manga {
			sources[book.SourceID]++
			t.Logf("hot manga: %-12s %s %s", book.SourceID, book.ID, book.Title)
		}
		if len(sources) < 2 {
			t.Fatalf("hot manga only from %v", sources)
		}
		t.Logf("hot: novels=%d manga=%d sources=%v (%.2fs)", len(hot.Novels), len(hot.Manga), sources, time.Since(start).Seconds())
	})
}

func countHan(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			n++
		}
	}
	return n
}

func trimText(s string, max int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " / ")
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}
