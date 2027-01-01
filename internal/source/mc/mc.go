// Package mc 把网络小说 / 漫画抓取接口（原 C:\漫画小说 独立服务）并入 Nova 后端。
//
// 路由前缀 /mc/api/，除 /mc/api/health 外都需要设备凭证（与 ac、qq 等模块一致）。
// 抓取源：MangaDex / CopyManga（漫画）、Project Gutenberg（公版小说）、
// 笔趣阁345 / 书海阁 / 笔趣阁5 / 书趣阁 / 速读谷（网络小说）、可选的 JSON 规则源，以及仅供测试的 demo 源。
//
// 端点：
//
//	GET  /mc/api/health                      服务状态（无需凭证）
//	GET  /mc/api/sources                     已注册的源列表
//	GET  /mc/api/hot                         热门推荐（热门网络小说 + 热门漫画，缓存 12 小时）
//	GET|POST /mc/api/search                  聚合搜索（keyword, sources, page, limit, total_limit, concurrency）
//	GET|POST /mc/api/resolve                 把来源站 URL 解析为 Ref（url）
//	GET  /mc/api/book                        书籍详情与目录（source, book_id, url）
//	GET  /mc/api/chapter                     章节目录 / 正文 / 漫画页面（source, book_id, chapter_id, url）
//	POST /mc/api/download                    同步下载到服务器 <dataDir>/mc/downloads（单次最多 30 章）
package mc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
	"ammusic/internal/source/mc/alias"
	"ammusic/internal/source/mc/biquge345"
	"ammusic/internal/source/mc/biquge5"
	"ammusic/internal/source/mc/bzmh"
	"ammusic/internal/source/mc/crawler"
	"ammusic/internal/source/mc/demo"
	"ammusic/internal/source/mc/gutenberg"
	"ammusic/internal/source/mc/mangacopy"
	"ammusic/internal/source/mc/mangadex"
	"ammusic/internal/source/mc/mangaread"
	"ammusic/internal/source/mc/rulesource"
	"ammusic/internal/source/mc/shuhaige"
	"ammusic/internal/source/mc/sudugu"
	"ammusic/internal/source/mc/xshuquge"
	"golang.org/x/sync/singleflight"
)

const (
	mcMaxCacheLen     = 4 << 20
	mcSearchTTL       = 10 * time.Minute
	mcBookTTL         = 30 * time.Minute
	mcChapterTTL      = 30 * time.Minute
	mcLoadTimeout     = 75 * time.Second
	mcMaxSyncChapters = 30
	mcMaxBodyBytes    = 1 << 20
)

type server struct {
	cfg     *config.Config
	d       *deps.Deps
	svc     *crawler.Service
	aliases *alias.Resolver
	outDir  string
	flight  singleflight.Group
}

// Register mounts the media crawler module under /mc/api/.
func Register(mux *http.ServeMux, d *deps.Deps) {
	if d == nil {
		d = &deps.Deps{}
	}
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.Default()
	}
	svc := buildService(cfg.MC)
	outDir := strings.TrimSpace(cfg.MC.DownloadDir)
	if outDir == "" {
		dataDir := strings.TrimSpace(cfg.DataDir)
		if dataDir == "" {
			dataDir = "data"
		}
		outDir = filepath.Join(dataDir, "mc", "downloads")
	}
	s := &server{cfg: cfg, d: d, svc: svc, outDir: outDir}
	if cfg.MC.QueryAlias {
		s.aliases = alias.New(alias.Options{})
	}
	slog.Info("mc module ready", "sources", len(svc.Sources()), "downloadDir", outDir)
	mux.HandleFunc("/mc/api/", s.serve)
	mux.HandleFunc("/mc/api", func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, http.StatusNotFound, "not found")
	})
}

// NewService 根据配置构建抓取服务，供 Register 与测试复用。
func buildService(mc config.MediaCrawlerConfig) *crawler.Service {
	client := crawler.NewHTTPClient(crawler.HTTPClientOptions{
		MinInterval: 200 * time.Millisecond,
		Retries:     2,
		Timeout:     180 * time.Second,
	})
	registry := crawler.NewRegistry()
	register := func(src crawler.Source) {
		if err := registry.Register(src); err != nil {
			slog.Warn("mc source register failed", "source", src.Descriptor().ID, "err", err)
		}
	}

	if mc.Demo {
		register(demo.New())
	}
	languages := config.NormalizeLanguages(mc.MangaDexLanguages)
	for _, language := range languages {
		id := "mangadex"
		if len(languages) > 1 {
			id = "mangadex-" + sourceIDPart(language)
		} else if language != "all" && language != "en" {
			id = "mangadex-" + sourceIDPart(language)
		}
		src, err := mangadex.New(mangadex.Options{
			ID:        id,
			Language:  language,
			DataSaver: mc.MangaDexDataSaver,
			Client:    client,
		})
		if err != nil {
			slog.Warn("mc source build failed", "source", id, "err", err)
			continue
		}
		register(src)
	}
	if mc.Gutenberg {
		src, err := gutenberg.New(gutenberg.Options{Client: client, SplitChapters: mc.GutenbergSplitChapters})
		if err != nil {
			slog.Warn("mc source build failed", "source", "gutenberg", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Biquge345 {
		src, err := biquge345.New(biquge345.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "biquge345", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Mangacopy {
		src, err := mangacopy.New(mangacopy.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "mangacopy", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Bzmh {
		src, err := bzmh.New(bzmh.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "bzmh", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Mangaread {
		src, err := mangaread.New(mangaread.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "mangaread", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Shuhaige {
		src, err := shuhaige.New(shuhaige.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "shuhaige", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Biquge5 {
		src, err := biquge5.New(biquge5.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "biquge5", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Xshuquge {
		src, err := xshuquge.New(xshuquge.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "xshuquge", "err", err)
		} else {
			register(src)
		}
	}
	if mc.Sudugu {
		src, err := sudugu.New(sudugu.Options{Client: client})
		if err != nil {
			slog.Warn("mc source build failed", "source", "sudugu", "err", err)
		} else {
			register(src)
		}
	}
	if path := strings.TrimSpace(mc.RulesFile); path != "" {
		configs, err := rulesource.LoadConfigs(path)
		switch {
		case err == nil:
			for i := range configs {
				src, err := rulesource.New(configs[i], client)
				if err != nil {
					slog.Warn("mc rules source build failed", "source", configs[i].ID, "err", err)
					continue
				}
				register(src)
			}
		case errors.Is(err, os.ErrNotExist):
			slog.Warn("mc rules file not found", "path", path)
		default:
			slog.Warn("mc rules file invalid", "path", path, "err", err)
		}
	}
	return crawler.NewService(registry)
}

func (s *server) serve(w http.ResponseWriter, r *http.Request) {
	method := strings.ToUpper(r.Method)
	if method == http.MethodHead {
		method = http.MethodGet
	}
	p := strings.TrimPrefix(r.URL.Path, "/mc")
	if !strings.HasPrefix(p, "/api/") {
		httpx.Fail(w, http.StatusNotFound, "not found")
		return
	}
	sub := strings.TrimPrefix(p, "/api/")

	if sub == "health" {
		if method != http.MethodGet {
			httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		httpx.OK0(w, map[string]any{"ok": true, "sources": len(s.svc.Sources())})
		return
	}

	if s.d.Guard == nil {
		security.Reject(w, &security.Result{Code: 401, Msg: "缺少设备凭证"})
		return
	}
	if res := s.d.Guard.Verify(r, security.Options{Require: "device", Bucket: "mc"}); res == nil || !res.OK {
		security.Reject(w, res)
		return
	}

	switch sub {
	case "sources":
		if method != http.MethodGet {
			httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		httpx.OK0(w, map[string]any{"sources": s.svc.Sources()})
	case "hot":
		s.handleHot(w, r, method)
	case "search":
		s.handleSearch(w, r, method)
	case "resolve":
		s.handleResolve(w, r, method)
	case "book":
		s.handleBook(w, r, method)
	case "chapter":
		s.handleChapter(w, r, method)
	case "download":
		s.handleDownload(w, r, method)
	default:
		httpx.Fail(w, http.StatusNotFound, "unknown endpoint")
	}
}

type searchRequest struct {
	Keyword     string   `json:"keyword"`
	Sources     []string `json:"sources,omitempty"`
	Page        int      `json:"page,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	TotalLimit  int      `json:"total_limit,omitempty"`
	Concurrency int      `json:"concurrency,omitempty"`
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request, method string) {
	var req searchRequest
	switch method {
	case http.MethodPost:
		if err := decodeBody(r, &req); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求参数无效："+err.Error())
			return
		}
	case http.MethodGet:
		q := r.URL.Query()
		req.Keyword = strings.TrimSpace(q.Get("keyword"))
		for _, raw := range q["sources"] {
			for _, part := range strings.Split(raw, ",") {
				if part = strings.TrimSpace(part); part != "" {
					req.Sources = append(req.Sources, part)
				}
			}
		}
		req.Page = httpx.Int(r, "page", 0)
		req.Limit = httpx.Int(r, "limit", 0)
		req.TotalLimit = httpx.Int(r, "total_limit", 0)
		req.Concurrency = httpx.Int(r, "concurrency", 0)
	default:
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	req.Keyword = strings.TrimSpace(req.Keyword)
	if req.Keyword == "" {
		httpx.Fail(w, http.StatusBadRequest, "keyword 不能为空")
		return
	}
	if req.Page <= 0 {
		req.Page = 1
	}
	if req.Limit <= 0 {
		req.Limit = 20
	}
	if req.Limit > 50 {
		req.Limit = 50
	}
	if req.TotalLimit <= 0 {
		req.TotalLimit = 100
	}
	if req.TotalLimit > 200 {
		req.TotalLimit = 200
	}
	if req.Concurrency <= 0 {
		req.Concurrency = 12
	}
	if req.Concurrency > 16 {
		req.Concurrency = 16
	}

	params := url.Values{
		"keyword":     {req.Keyword},
		"sources":     {strings.Join(req.Sources, ",")},
		"page":        {strconv.Itoa(req.Page)},
		"limit":       {strconv.Itoa(req.Limit)},
		"total_limit": {strconv.Itoa(req.TotalLimit)},
		"concurrency": {strconv.Itoa(req.Concurrency)},
	}
	s.cached(w, r, "search", params, mcSearchTTL, func(v any) bool {
		resp, ok := v.(crawler.SearchResponse)
		return ok && len(resp.Errors) == 0
	}, func(ctx context.Context) (any, error) {
		return s.searchWithAliases(ctx, req, crawler.SearchOptions{
			Sources:     req.Sources,
			TotalLimit:  req.TotalLimit,
			Concurrency: req.Concurrency,
		})
	})
}

func (s *server) searchWithAliases(ctx context.Context, req searchRequest, opts crawler.SearchOptions) (crawler.SearchResponse, error) {
	var aliasCh chan []string
	if s.aliases != nil {
		aliasCh = make(chan []string, 1)
		go func() {
			aliasCh <- s.aliases.Expand(ctx, req.Keyword)
		}()
	}
	base, baseErr := s.svc.Search(ctx, crawler.SearchQuery{
		Keyword: req.Keyword,
		Page:    req.Page,
		Limit:   req.Limit,
	}, opts)

	var aliases []string
	if aliasCh != nil {
		select {
		case aliases = <-aliasCh:
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
	}
	aliasKeywords := pickAliasKeywords(aliases, req.Keyword)
	if len(aliasKeywords) == 0 || hasExactTitleMatch(base.Items, req.Keyword) {
		if baseErr != nil {
			return base, baseErr
		}
		return rankSearchResponse(base, req.Keyword, nil), nil
	}

	type aliasResult struct {
		resp crawler.SearchResponse
		err  error
	}
	aliasTotalLimit := opts.TotalLimit
	if aliasTotalLimit <= 0 || aliasTotalLimit > req.Limit*2 {
		aliasTotalLimit = req.Limit * 2
	}
	aliasOpts := opts
	aliasOpts.TotalLimit = aliasTotalLimit
	if aliasOpts.TotalLimit < 20 {
		aliasOpts.TotalLimit = 20
	}
	results := make(chan aliasResult, len(aliasKeywords))
	for _, kw := range aliasKeywords {
		go func(kw string) {
			aCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			resp, err := s.svc.Search(aCtx, crawler.SearchQuery{
				Keyword: kw,
				Page:    1,
				Limit:   req.Limit,
			}, aliasOpts)
			results <- aliasResult{resp: resp, err: err}
		}(kw)
	}
	merged := crawler.SearchResponse{Items: append([]crawler.Book(nil), base.Items...)}
	if len(base.Errors) > 0 {
		merged.Errors = append(merged.Errors, base.Errors...)
	}
	seen := make(map[string]struct{}, len(merged.Items))
	for _, book := range merged.Items {
		seen[book.SourceID+"\x00"+book.ID] = struct{}{}
	}
	for range aliasKeywords {
		result := <-results
		if result.err != nil {
			continue
		}
		for _, book := range result.resp.Items {
			key := book.SourceID + "\x00" + book.ID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			merged.Items = append(merged.Items, book)
		}
	}
	merged = rankSearchResponse(merged, req.Keyword, aliasKeywords)
	if opts.TotalLimit > 0 && len(merged.Items) > opts.TotalLimit {
		merged.Items = merged.Items[:opts.TotalLimit]
	}
	if len(merged.Items) == 0 && baseErr != nil {
		return merged, baseErr
	}
	return merged, nil
}

func pickAliasKeywords(aliases []string, original string) []string {
	seen := map[string]struct{}{compactKey(original): {}}
	out := make([]string, 0, 2)
	for _, item := range aliases {
		item = strings.TrimSpace(item)
		key := compactKey(item)
		if key == "" || len([]rune(key)) < 2 {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
		if len(out) >= 2 {
			break
		}
	}
	return out
}

func hasExactTitleMatch(items []crawler.Book, keyword string) bool {
	target := compactKey(keyword)
	if target == "" {
		return false
	}
	for _, book := range items {
		if compactKey(book.Title) == target {
			return true
		}
	}
	return false
}

func rankSearchResponse(resp crawler.SearchResponse, original string, aliases []string) crawler.SearchResponse {
	if len(resp.Items) < 2 {
		return resp
	}
	type scoredBook struct {
		book  crawler.Book
		score int
	}
	scored := make([]scoredBook, 0, len(resp.Items))
	for _, book := range resp.Items {
		score := bookRelevanceScore(book, original, aliases)
		scored = append(scored, scoredBook{book: book, score: score})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return sourceTieBreak(scored[i].book.SourceID) > sourceTieBreak(scored[j].book.SourceID)
	})
	for i := range scored {
		resp.Items[i] = scored[i].book
	}
	return resp
}

// sourceTieBreak orders equally relevant results. 速读谷 has clean, complete
// multi-page chapter text for the newest serials; 书趣阁 keeps complete numbered
// catalogs for long serials whose mirrors lose chapters.
func sourceTieBreak(sourceID string) int {
	switch sourceID {
	case "sudugu":
		return 30
	case "xshuquge":
		return 20
	case "bzmh":
		return 25
	case "mangacopy":
		return 20
	case "mangaread":
		return 15
	case "mangadex-en", "mangadex-zh-hk", "mangadex":
		return 10
	default:
		return 0
	}
}

func bookRelevanceScore(book crawler.Book, original string, aliases []string) int {
	title := compactKey(book.Title)
	if title == "" {
		return 0
	}
	bestTitle := 0
	for _, needle := range append([]string{original}, aliases...) {
		n := compactKey(needle)
		if n == "" {
			continue
		}
		score := 0
		switch {
		case title == n:
			score = 100
		case strings.HasPrefix(title, n):
			score = 95
		case strings.Contains(title, n):
			score = 85
		case len([]rune(title)) >= 2 && strings.Contains(n, title):
			score = 70
		}
		if score > 0 && needle == original {
			score += 10
		}
		if score > bestTitle {
			bestTitle = score
		}
	}
	if bestTitle > 0 {
		return bestTitle
	}
	author := compactKey(book.Author)
	for _, needle := range append([]string{original}, aliases...) {
		n := compactKey(needle)
		if n != "" && strings.Contains(author, n) {
			return 30
		}
	}
	return 0
}

func compactKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type resolveRequest struct {
	URL string `json:"url"`
}

func (s *server) handleResolve(w http.ResponseWriter, r *http.Request, method string) {
	var req resolveRequest
	switch method {
	case http.MethodPost:
		if err := decodeBody(r, &req); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求参数无效："+err.Error())
			return
		}
	case http.MethodGet:
		req.URL = strings.TrimSpace(r.URL.Query().Get("url"))
	default:
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ref, err := s.svc.Resolve(req.URL)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	httpx.OK0(w, ref)
}

func (s *server) handleBook(w http.ResponseWriter, r *http.Request, method string) {
	if method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	ref := crawler.Ref{
		SourceID: strings.TrimSpace(q.Get("source")),
		BookID:   strings.TrimSpace(q.Get("book_id")),
		URL:      strings.TrimSpace(q.Get("url")),
	}
	params := url.Values{"source": {ref.SourceID}, "book_id": {ref.BookID}, "url": {ref.URL}}
	s.cached(w, r, "book", params, mcBookTTL, func(v any) bool {
		book, ok := v.(*crawler.Book)
		return ok && book != nil && len(book.Chapters) > 0
	}, func(ctx context.Context) (any, error) {
		return s.svc.Book(ctx, ref)
	})
}

func (s *server) handleChapter(w http.ResponseWriter, r *http.Request, method string) {
	if method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	ref := crawler.Ref{
		SourceID: strings.TrimSpace(q.Get("source")),
		BookID:   strings.TrimSpace(q.Get("book_id")),
		URL:      strings.TrimSpace(q.Get("url")),
	}
	chapterID := strings.TrimSpace(q.Get("chapter_id"))
	params := url.Values{
		"source":     {ref.SourceID},
		"book_id":    {ref.BookID},
		"chapter_id": {chapterID},
		"url":        {ref.URL},
	}
	s.cached(w, r, "chapter", params, mcChapterTTL, func(v any) bool {
		content, ok := v.(*crawler.ChapterContent)
		return ok && content != nil && (strings.TrimSpace(content.Text) != "" || len(content.Pages) > 0)
	}, func(ctx context.Context) (any, error) {
		return s.svc.Chapter(ctx, ref, chapterID)
	})
}

type downloadRequest struct {
	SourceID      string   `json:"source_id"`
	BookID        string   `json:"book_id,omitempty"`
	URL           string   `json:"url,omitempty"`
	Format        string   `json:"format,omitempty"`
	ChapterIDs    []string `json:"chapter_ids,omitempty"`
	Workers       int      `json:"workers,omitempty"`
	IncludeLocked bool     `json:"include_locked,omitempty"`
	SkipExisting  bool     `json:"skip_existing,omitempty"`
}

func (s *server) handleDownload(w http.ResponseWriter, r *http.Request, method string) {
	if method != http.MethodPost {
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req downloadRequest
	if err := decodeBody(r, &req); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求参数无效："+err.Error())
		return
	}
	req.SourceID = strings.TrimSpace(req.SourceID)
	req.BookID = strings.TrimSpace(req.BookID)
	req.URL = strings.TrimSpace(req.URL)
	if req.SourceID == "" && req.URL == "" {
		httpx.Fail(w, http.StatusBadRequest, "source_id 或 url 必须填写其一")
		return
	}
	if len(req.ChapterIDs) > mcMaxSyncChapters {
		httpx.Fail(w, http.StatusBadRequest, fmt.Sprintf("单次同步下载最多 %d 章，请用 chapter_ids 分批下载", mcMaxSyncChapters))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
	defer cancel()

	ref := crawler.Ref{SourceID: req.SourceID, BookID: req.BookID, URL: req.URL}
	if len(req.ChapterIDs) == 0 {
		// 先查目录，避免通过同步接口触发整本上千章的长时间抓取。
		book, err := s.svc.Book(ctx, ref)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if len(book.Chapters) > mcMaxSyncChapters {
			httpx.Fail(w, http.StatusBadRequest, fmt.Sprintf("整本同步下载最多支持 %d 章（该书共 %d 章），请用 chapter_ids 分批下载", mcMaxSyncChapters, len(book.Chapters)))
			return
		}
	}
	result, err := s.svc.Download(ctx, ref, crawler.DownloadOptions{
		OutDir:        s.outDir,
		Format:        req.Format,
		ChapterIDs:    req.ChapterIDs,
		Workers:       req.Workers,
		IncludeLocked: req.IncludeLocked,
		SkipExisting:  req.SkipExisting,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	httpx.OK0(w, result)
}

// cached serves a JSON payload through the shared KV cache and collapses
// concurrent misses for the same key into one upstream load.
func (s *server) cached(w http.ResponseWriter, r *http.Request, name string, params url.Values, ttl time.Duration, cacheable func(any) bool, load func(context.Context) (any, error)) {
	key := cache.ResultKey("mc:"+name, cache.QueryFingerprint(params))
	kv := s.kv()
	if kv != nil {
		if v, err := kv.Get(r.Context(), key); err == nil && v != "" {
			writeRawData(w, []byte(v))
			return
		}
	}
	type flightResult struct {
		body []byte
		err  error
	}
	ch := s.flight.DoChan(key, func() (any, error) {
		if kv != nil {
			if v, err := kv.Get(context.WithoutCancel(r.Context()), key); err == nil && v != "" {
				return flightResult{body: []byte(v)}, nil
			}
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), mcLoadTimeout)
		defer cancel()
		data, err := load(ctx)
		if err != nil {
			return flightResult{err: err}, nil
		}
		body, err := json.Marshal(data)
		if err != nil {
			return flightResult{err: err}, nil
		}
		if kv != nil && len(body) <= mcMaxCacheLen && (cacheable == nil || cacheable(data)) {
			_ = kv.Set(context.WithoutCancel(r.Context()), key, string(body), ttl)
		}
		return flightResult{body: body}, nil
	})
	select {
	case <-r.Context().Done():
		return
	case res := <-ch:
		if res.Err != nil {
			writeServiceError(w, res.Err)
			return
		}
		fr := res.Val.(flightResult)
		if fr.err != nil {
			writeServiceError(w, fr.err)
			return
		}
		writeRawData(w, fr.body)
	}
}

func writeRawData(w http.ResponseWriter, data []byte) {
	buf := make([]byte, 0, len(data)+24)
	buf = append(buf, `{"code":0,"data":`...)
	buf = append(buf, data...)
	buf = append(buf, '}')
	httpx.RawJSON(w, http.StatusOK, buf)
}

func writeServiceError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	message := "抓取源暂时不可用，请稍后再试"
	switch {
	case errors.Is(err, crawler.ErrInvalidArgument):
		status = http.StatusBadRequest
		message = "请求参数无效"
	case errors.Is(err, crawler.ErrUnsupported):
		status = http.StatusNotImplemented
		message = "该抓取源不支持此操作"
	case errors.Is(err, crawler.ErrNotFound):
		status = http.StatusNotFound
		message = "未找到对应的书籍、章节或抓取源"
	case errors.Is(err, context.Canceled):
		status = http.StatusRequestTimeout
		message = "请求已取消"
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
		message = "抓取源响应超时，请稍后再试"
	}
	if status >= 500 && err != nil {
		detail := strings.TrimSpace(err.Error())
		if len(detail) > 200 {
			detail = detail[:200]
		}
		if detail != "" {
			message += "（" + detail + "）"
		}
	}
	httpx.FailStatus(w, status, status, message)
}

func (s *server) kv() cache.KV {
	if s.d == nil {
		return nil
	}
	return s.d.KV
}

func decodeBody(r *http.Request, dst any) error {
	body := httpx.Body(r)
	if body == nil {
		if r.Body == nil {
			return errors.New("请求体为空")
		}
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, mcMaxBodyBytes+1))
		if err != nil {
			return err
		}
		if len(body) > mcMaxBodyBytes {
			return errors.New("请求体过大")
		}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return errors.New("请求体为空")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("请求体只能包含一个 JSON 对象")
		}
		return err
	}
	return nil
}

func sourceIDPart(language string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(language) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
