package crawler_test

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
	"ammusic/internal/source/mc/demo"
)

func newDemoService() *crawler.Service {
	registry := crawler.NewRegistry()
	registry.MustRegister(demo.New())
	return crawler.NewService(registry)
}

func TestServiceSearchResolveBookChapter(t *testing.T) {
	ctx := context.Background()
	service := newDemoService()

	response, err := service.Search(ctx, crawler.SearchQuery{Keyword: "演示", Limit: 10}, crawler.SearchOptions{TotalLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(response.Items))
	}

	english, err := service.Search(ctx, crawler.SearchQuery{Keyword: "novel", Limit: 10}, crawler.SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(english.Items) != 1 || english.Items[0].Kind != crawler.KindNovel {
		t.Fatalf("novel alias search = %+v", english.Items)
	}

	ref, err := service.Resolve("https://demo.local/book/demo-novel")
	if err != nil {
		t.Fatal(err)
	}
	if ref.SourceID != "demo" || ref.BookID != "demo-novel" {
		t.Fatalf("ref = %+v", ref)
	}

	book, err := service.Book(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if book.Title == "" || len(book.Chapters) != 3 {
		t.Fatalf("book = %+v", book)
	}

	content, err := service.Chapter(ctx, ref, book.Chapters[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content.Text, "本地演示正文") {
		t.Fatalf("text = %q", content.Text)
	}
}

func TestServiceDownloadNovelAndManga(t *testing.T) {
	ctx := context.Background()
	service := newDemoService()
	out := t.TempDir()

	novel := crawler.Ref{SourceID: "demo", BookID: "demo-novel"}
	result, err := service.Download(ctx, novel, crawler.DownloadOptions{
		OutDir: out, Format: "txt", Workers: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) != 3 || len(result.Failed) != 0 {
		t.Fatalf("novel result = %+v", result)
	}
	for _, file := range result.Files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 || !bytes.Contains(data, []byte("本地演示正文")) {
			t.Fatalf("unexpected file %s: %q", file, data)
		}
	}

	again, err := service.Download(ctx, novel, crawler.DownloadOptions{
		OutDir: out, Format: "txt", Workers: 2, SkipExisting: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Files) != 0 || len(again.Skipped) != 3 {
		t.Fatalf("skip-existing result = %+v", again)
	}

	manga := crawler.Ref{SourceID: "demo", BookID: "demo-manga"}
	cbzResult, err := service.Download(ctx, manga, crawler.DownloadOptions{
		OutDir: out, Format: "cbz", Workers: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cbzResult.Files) != 2 || len(cbzResult.Failed) != 0 {
		t.Fatalf("manga result = %+v", cbzResult)
	}
	for _, file := range cbzResult.Files {
		if filepath.Ext(file) != ".cbz" {
			t.Fatalf("unexpected extension: %s", file)
		}
		zr, err := zip.OpenReader(file)
		if err != nil {
			t.Fatal(err)
		}
		if len(zr.File) != 3 {
			t.Fatalf("zip entries = %d, want 3", len(zr.File))
		}
		for _, entry := range zr.File {
			rc, err := entry.Open()
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(rc)
			_ = rc.Close()
			if !bytes.HasPrefix(buf.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
				t.Fatalf("entry %s is not PNG", entry.Name)
			}
		}
		_ = zr.Close()
	}

	imageOut := t.TempDir()
	imageResult, err := service.Download(ctx, manga, crawler.DownloadOptions{
		OutDir: imageOut, Format: "images", Workers: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(imageResult.Files) != 6 || len(imageResult.Failed) != 0 {
		t.Fatalf("image result = %+v", imageResult)
	}
}
