package mangacopy

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

const (
	testChapterUUID = "11111111-1111-1111-1111-111111111111"
	testCCTKey      = "0123456789abcdef"
)

func encryptTestPayload(t *testing.T, key string, plain []byte) string {
	t.Helper()
	iv := []byte("abcdef0123456789")
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)
	return string(iv) + hex.EncodeToString(ciphertext)
}

func TestSearchBookChapterAndFetchPage(t *testing.T) {
	coverBody := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{1}, 2048)...)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/kb/web/searchda/comics", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200,
			"results": map[string]any{
				"total": 1,
				"list": []map[string]any{{
					"name": "海贼王", "path_word": "haizeiwang", "cover": "/cover.jpg",
					"author": []map[string]string{{"name": "尾田栄一郎"}},
				}},
			},
		})
	})
	mux.HandleFunc("/comic/haizeiwang", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><head><meta property="og:title" content="海贼王"></head><body>
<h6 title="海贼王">海贼王</h6>
<div class="comicParticulars-left-img"><img data-src="/cover.jpg"></div>
<a href="/author/oda/comics">尾田栄一郎</a>
<div class="comicParticulars-synopsis"><p class="intro">海上冒险故事。</p></div>
<a href="/comic/haizeiwang/chapter/`+testChapterUUID+`">开始阅读</a>
</body></html>`)
	})
	mux.HandleFunc("/cover.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(coverBody)
	})
	chapterList, _ := json.Marshal(map[string]any{
		"build": map[string]any{"path_word": "haizeiwang"},
		"groups": map[string]any{"default": map[string]any{
			"path_word": "default", "count": 1,
			"chapters": []map[string]any{{"type": 2, "name": "1卷", "id": testChapterUUID}},
		}},
	})
	mux.HandleFunc("/comicdetail/haizeiwang/chapters", func(w http.ResponseWriter, r *http.Request) {
		// Encrypted with a rotated key so the test also covers refreshing cct
		// from the chapter page after a decryption failure.
		_, _ = io.WriteString(w, `{"code":200,"results":"`+encryptTestPayload(t, testCCTKey, chapterList)+`"}`)
	})
	mux.HandleFunc("/comic/haizeiwang/chapter/"+testChapterUUID, func(w http.ResponseWriter, r *http.Request) {
		pagesPayload, _ := json.Marshal([]map[string]string{{"url": "http://" + r.Host + "/img/1.jpg"}})
		_, _ = io.WriteString(w, `<html><script>var cct = '`+testCCTKey+`'; var contentKey = '`+encryptTestPayload(t, testCCTKey, pagesPayload)+`';</script></html>`)
	})
	mux.HandleFunc("/img/1.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(coverBody)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	src, err := New(Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result, err := src.Search(ctx, crawler.SearchQuery{Keyword: "海贼王", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Items[0].ID != "haizeiwang" || result.Items[0].Author != "尾田栄一郎" {
		t.Fatalf("unexpected search result: %+v", result.Items)
	}
	if !strings.HasPrefix(result.Items[0].CoverURL, server.URL) {
		t.Fatalf("cover not absolute: %q", result.Items[0].CoverURL)
	}
	book, err := src.Book(ctx, crawler.Ref{BookID: "haizeiwang"})
	if err != nil {
		t.Fatal(err)
	}
	if book.Title != "海贼王" || len(book.Chapters) != 1 || book.Chapters[0].Title != "1卷" {
		t.Fatalf("unexpected book: %+v", book)
	}
	content, err := src.Chapter(ctx, crawler.Ref{BookID: "haizeiwang"}, book.Chapters[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Pages) != 1 || content.Pages[0].URL != server.URL+"/img/1.jpg" {
		t.Fatalf("unexpected pages: %+v", content.Pages)
	}
	img, err := src.FetchPage(ctx, content.Pages[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(img, coverBody) {
		t.Fatalf("fetched page mismatch: %d bytes", len(img))
	}
	if _, ok := src.ResolveURL(server.URL + "/comic/haizeiwang/chapter/" + testChapterUUID); !ok {
		t.Fatal("ResolveURL did not accept a chapter url")
	}
}
