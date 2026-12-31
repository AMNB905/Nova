package mangadex

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"ammusic/internal/source/mc/crawler"
)

const (
	testMangaID    = "11111111-1111-4111-8111-111111111111"
	testChapterA   = "22222222-2222-4222-8222-222222222222"
	testChapterB   = "33333333-3333-4333-8333-333333333333"
	liveKaijuManga = "237d527f-adb5-420e-8e6e-b7dd006fbe47"
)

func TestMangaDexSourceWithMockAPI(t *testing.T) {
	var server *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/manga", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("title"); got != "Kaiju No. 8" {
			t.Errorf("title = %q", got)
		}
		writeTestJSON(t, w, map[string]any{
			"result": "ok",
			"data": []any{map[string]any{
				"id": testMangaID,
				"attributes": map[string]any{
					"title":       map[string]string{"en": "Kaiju No. 8"},
					"description": map[string]string{"en": "Test description"},
					"status":      "completed",
					"tags": []any{map[string]any{
						"attributes": map[string]any{"name": map[string]string{"en": "Action"}},
					}},
				},
				"relationships": []any{
					map[string]any{"id": "author-1", "type": "author", "attributes": map[string]string{"name": "Test Author"}},
					map[string]any{"id": "cover-1", "type": "cover_art", "attributes": map[string]string{"fileName": "cover.jpg"}},
				},
			}},
			"total": 5,
		})
	})
	mux.HandleFunc("/manga/"+testMangaID, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{
			"result": "ok",
			"data": map[string]any{
				"id": testMangaID,
				"attributes": map[string]any{
					"title":       map[string]string{"en": "Kaiju No. 8"},
					"description": map[string]string{"en": "Test description"},
					"status":      "completed",
					"tags": []any{map[string]any{
						"attributes": map[string]any{"name": map[string]string{"en": "Action"}},
					}},
				},
				"relationships": []any{
					map[string]any{"id": "author-1", "type": "author", "attributes": map[string]string{"name": "Test Author"}},
					map[string]any{"id": "cover-1", "type": "cover_art", "attributes": map[string]string{"fileName": "cover.jpg"}},
				},
			},
		})
	})
	mux.HandleFunc("/manga/"+testMangaID+"/feed", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("translatedLanguage[]"); got != "pt-br" {
			t.Errorf("translatedLanguage = %q", got)
		}
		if got := r.URL.Query().Get("includeExternalUrl"); got != "0" {
			t.Errorf("includeExternalUrl = %q", got)
		}
		writeTestJSON(t, w, map[string]any{
			"result": "ok",
			"data": []any{
				map[string]any{
					"id": testChapterB,
					"attributes": map[string]any{
						"volume": "2", "chapter": "12.5", "title": "Later", "pages": 4, "externalUrl": "",
					},
					"relationships": []any{
						map[string]any{"type": "scanlation_group", "attributes": map[string]string{"name": "Test Group"}},
					},
				},
				map[string]any{
					"id": testChapterA,
					"attributes": map[string]any{
						"volume": "1", "chapter": "10", "title": "Earlier", "pages": 3, "externalUrl": "",
					},
				},
				map[string]any{
					"id": "44444444-4444-4444-8444-444444444444",
					"attributes": map[string]any{
						"volume": "1", "chapter": "11", "title": "External", "pages": 0, "externalUrl": "https://example.com",
					},
				},
			},
			"total": 3,
		})
	})
	mux.HandleFunc("/at-home/server/"+testChapterA, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(t, w, map[string]any{
			"result":  "ok",
			"baseUrl": server.URL,
			"chapter": map[string]any{
				"hash": "chapter-hash", "data": []string{"full.png"}, "dataSaver": []string{"page-1.png"},
			},
		})
	})
	mux.HandleFunc("/data-saver/chapter-hash/page-1.png", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fake-image-bytes"))
	})
	server = httptest.NewServer(mux)
	defer server.Close()

	src, err := New(Options{
		Language:  "pt-br",
		DataSaver: true,
		APIBase:   server.URL,
		SiteBase:  "https://mangadex.org",
		Client:    crawler.NewHTTPClient(crawler.HTTPClientOptions{Retries: 0}),
	})
	if err != nil {
		t.Fatal(err)
	}

	search, err := src.Search(context.Background(), crawler.SearchQuery{Keyword: "Kaiju No. 8", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Items) != 1 || !search.HasMore {
		t.Fatalf("search = %+v", search)
	}
	item := search.Items[0]
	if item.Title != "Kaiju No. 8" || item.Author != "Test Author" || item.Status != "completed" {
		t.Fatalf("item = %+v", item)
	}
	if item.CoverURL != "https://uploads.mangadex.org/covers/"+testMangaID+"/cover.jpg.512.jpg" {
		t.Fatalf("cover = %q", item.CoverURL)
	}
	if len(item.Tags) != 1 || item.Tags[0] != "Action" {
		t.Fatalf("tags = %#v", item.Tags)
	}

	ref, ok := src.ResolveURL("https://mangadex.org/title/" + testMangaID + "/kaiju-no-8")
	if !ok || ref.BookID != testMangaID || ref.SourceID != "mangadex" {
		t.Fatalf("resolve = %+v, %v", ref, ok)
	}
	if _, ok := src.ResolveURL("https://example.com/title/" + testMangaID); ok {
		t.Fatal("foreign host accepted")
	}

	book, err := src.Book(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Chapters) != 2 {
		t.Fatalf("chapters = %d, want 2", len(book.Chapters))
	}
	if book.Chapters[0].ID != testChapterA || book.Chapters[0].Number != 10 {
		t.Fatalf("chapter[0] = %+v", book.Chapters[0])
	}
	if book.Chapters[1].ID != testChapterB || book.Chapters[1].Number != 12.5 || !strings.Contains(book.Chapters[1].Title, "Test Group") {
		t.Fatalf("chapter[1] = %+v", book.Chapters[1])
	}

	content, err := src.Chapter(context.Background(), ref, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Pages) != 1 || content.Pages[0].URL != server.URL+"/data-saver/chapter-hash/page-1.png" {
		t.Fatalf("pages = %+v", content.Pages)
	}
	image, err := src.FetchPage(context.Background(), content.Pages[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(image, []byte("fake-image-bytes")) {
		t.Fatalf("page bytes = %q", image)
	}
}

func TestLiveMangaDexKaijuNo8(t *testing.T) {
	if os.Getenv("MANGADEX_LIVE_TEST") == "" {
		t.Skip("set MANGADEX_LIVE_TEST=1 to run the live MangaDex smoke test")
	}
	client := crawler.NewHTTPClient(crawler.HTTPClientOptions{
		UserAgent:   apiUserAgent,
		MinInterval: 250 * time.Millisecond,
		Retries:     2,
	})
	src, err := New(Options{Language: "pt-br", DataSaver: true, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	search, err := src.Search(ctx, crawler.SearchQuery{Keyword: "Kaiju No. 8", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range search.Items {
		if item.ID == liveKaijuManga {
			found = true
			if item.Title != "Kaiju No. 8" {
				t.Fatalf("live title = %q", item.Title)
			}
			break
		}
	}
	if !found {
		t.Fatalf("live search did not return %s", liveKaijuManga)
	}

	book, err := src.Book(ctx, crawler.Ref{SourceID: "mangadex", BookID: liveKaijuManga})
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Chapters) == 0 {
		t.Fatalf("live book has no %s hosted chapters", "pt-br")
	}
	chapter := book.Chapters[len(book.Chapters)/2]
	content, err := src.Chapter(ctx, crawler.Ref{SourceID: "mangadex", BookID: liveKaijuManga}, chapter)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Pages) == 0 {
		t.Fatal("live chapter has no pages")
	}
	page, err := src.FetchPage(ctx, content.Pages[0])
	if err != nil {
		t.Fatal(err)
	}
	kind := http.DetectContentType(page)
	if !strings.HasPrefix(kind, "image/") && len(page) < 1000 {
		t.Fatalf("unexpected page payload: %s, %d bytes", kind, len(page))
	}
	t.Logf("Kaiju No. 8: %d chapters, chapter %s has %d pages, first page %s (%d bytes)",
		len(book.Chapters), chapter.Title, len(content.Pages), kind, len(page))
}

func writeTestJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode test response: %v", err)
	}
}

func TestMangaDexInvalidRef(t *testing.T) {
	src, err := New(Options{Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Book(context.Background(), crawler.Ref{BookID: "not-a-uuid"}); err == nil {
		t.Fatal("expected invalid id error")
	}
	if _, err := src.Chapter(context.Background(), crawler.Ref{}, crawler.Chapter{ID: "bad"}); err == nil {
		t.Fatal("expected invalid chapter id error")
	}
}
