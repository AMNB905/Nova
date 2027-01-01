package mc

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/source/mc/crawler"
)

// 热门推荐清单：网络小说固定到已验证可读的书籍 ID（笔趣阁345 搜索偶尔会漏结果），
// 漫画用 MangaDex 英文源的热门关键词检索。由后端统一聚合、缓存 12 小时，
// App 端打开漫画小说分区只需请求一次 /mc/api/hot。
var (
	hotNovelRefs = []crawler.Ref{
		{SourceID: "biquge345", BookID: "816541"}, // 宿命之环
		{SourceID: "biquge345", BookID: "782991"}, // 夜无疆
		{SourceID: "biquge345", BookID: "687042"}, // 诡秘之主：星之彩
		{SourceID: "biquge345", BookID: "218232"}, // 十日终焉我成魔
		{SourceID: "biquge345", BookID: "477441"}, // 深空彼岸
		{SourceID: "biquge345", BookID: "995541"}, // 光阴之外
	}
)

type hotMangaQuery struct {
	Keyword string
	Sources []string
}

var hotMangaQueries = []hotMangaQuery{
	{Keyword: "斗破苍穹", Sources: []string{"bzmh", "mangacopy"}},
	{Keyword: "斗罗大陆", Sources: []string{"bzmh", "mangacopy"}},
	{Keyword: "一人之下", Sources: []string{"bzmh", "mangacopy"}},
	{Keyword: "鬼滅之刃", Sources: []string{"bzmh", "mangacopy"}},
	{Keyword: "一拳超人", Sources: []string{"bzmh", "mangacopy"}},
	{Keyword: "海贼王", Sources: []string{"mangacopy", "bzmh"}},
	{Keyword: "Chainsaw Man", Sources: []string{"mangadex-en", "mangaread"}},
	{Keyword: "One Piece", Sources: []string{"mangaread", "mangadex-en"}},
	{Keyword: "Jujutsu Kaisen", Sources: []string{"mangadex-en", "mangaread"}},
	{Keyword: "Dandadan", Sources: []string{"mangadex-en", "mangaread"}},
	{Keyword: "Solo Leveling", Sources: []string{"mangadex-en", "mangaread"}},
	{Keyword: "Blue Lock", Sources: []string{"mangadex-en", "mangaread"}},
}

const mcHotTTL = 12 * time.Hour

type hotResponse struct {
	Novels []crawler.Book `json:"novels"`
	Manga  []crawler.Book `json:"manga"`
}

func (s *server) handleHot(w http.ResponseWriter, r *http.Request, method string) {
	if method != http.MethodGet {
		httpx.Fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.cached(w, r, "hot", url.Values{}, mcHotTTL, func(v any) bool {
		resp, ok := v.(*hotResponse)
		return ok && resp != nil && len(resp.Novels)+len(resp.Manga) > 0
	}, func(ctx context.Context) (any, error) {
		return s.loadHot(ctx)
	})
}

func (s *server) loadHot(ctx context.Context) (*hotResponse, error) {
	novels := make([]crawler.Book, len(hotNovelRefs))
	novelOK := make([]bool, len(hotNovelRefs))
	manga := make([]crawler.Book, len(hotMangaQueries))
	mangaOK := make([]bool, len(hotMangaQueries))

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		lastErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		if lastErr == nil {
			lastErr = err
		}
		mu.Unlock()
	}

	for i := range hotNovelRefs {
		ref := hotNovelRefs[i]
		wg.Add(1)
		go func(idx int, ref crawler.Ref) {
			defer wg.Done()
			book, err := s.svc.Book(ctx, ref)
			if err != nil {
				recordErr(err)
				return
			}
			if book == nil || book.Title == "" {
				return
			}
			book.Chapters = nil
			novels[idx] = *book
			novelOK[idx] = true
		}(i, ref)
	}
	for i, query := range hotMangaQueries {
		wg.Add(1)
		go func(idx int, query hotMangaQuery) {
			defer wg.Done()
			res, err := s.svc.Search(ctx, crawler.SearchQuery{Keyword: query.Keyword, Limit: 8}, crawler.SearchOptions{
				Sources:     query.Sources,
				TotalLimit:  12,
				Concurrency: len(query.Sources),
			})
			if err != nil {
				recordErr(err)
				return
			}
			best := -1
			bestScore := -1
			for i, book := range res.Items {
				if book.Kind != crawler.KindManga || book.Title == "" {
					continue
				}
				score := bookRelevanceScore(book, query.Keyword, nil)
				if score > bestScore {
					bestScore = score
					best = i
				}
			}
			if best >= 0 {
				book := res.Items[best]
				book.Chapters = nil
				manga[idx] = book
				mangaOK[idx] = true
			}
		}(i, query)
	}
	wg.Wait()

	resp := &hotResponse{
		Novels: make([]crawler.Book, 0, len(novels)),
		Manga:  make([]crawler.Book, 0, len(manga)),
	}
	for i, book := range novels {
		if novelOK[i] {
			resp.Novels = append(resp.Novels, book)
		}
	}
	for i, book := range manga {
		if mangaOK[i] {
			resp.Manga = append(resp.Manga, book)
		}
	}
	if len(resp.Novels)+len(resp.Manga) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, crawler.ErrNotFound
	}
	return resp, nil
}
