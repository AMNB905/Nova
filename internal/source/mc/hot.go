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
	hotMangaKeywords = []string{
		"Chainsaw Man",
		"One Piece",
		"Jujutsu Kaisen",
		"Dandadan",
		"Solo Leveling",
		"Blue Lock",
	}
	hotMangaSources = []string{"mangadex-en", "mangadex-zh-hk"}
)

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
	manga := make([]crawler.Book, len(hotMangaKeywords))
	mangaOK := make([]bool, len(hotMangaKeywords))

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
	for i, keyword := range hotMangaKeywords {
		wg.Add(1)
		go func(idx int, keyword string) {
			defer wg.Done()
			res, err := s.svc.Search(ctx, crawler.SearchQuery{Keyword: keyword, Limit: 3}, crawler.SearchOptions{
				Sources:     hotMangaSources,
				TotalLimit:  3,
				Concurrency: len(hotMangaSources),
			})
			if err != nil {
				recordErr(err)
				return
			}
			for _, book := range res.Items {
				if book.Kind != crawler.KindManga || book.Title == "" {
					continue
				}
				book.Chapters = nil
				manga[idx] = book
				mangaOK[idx] = true
				return
			}
		}(i, keyword)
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
