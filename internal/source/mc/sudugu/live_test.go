package sudugu

import (
	"context"
	"os"
	"strings"
	"testing"

	"ammusic/internal/source/mc/crawler"
)

func TestLiveChapterMerge(t *testing.T) {
	if os.Getenv("MC_LIVE") != "1" {
		t.Skip("set MC_LIVE=1 to hit the live source")
	}
	src, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	res, err := src.Search(ctx, crawler.SearchQuery{Keyword: "重生高考前99天", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) == 0 {
		t.Fatal("search returned no items")
	}
	book, err := src.Book(ctx, crawler.Ref{BookID: res.Items[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Chapters) < 800 {
		t.Fatalf("chapters = %d, want a full catalog", len(book.Chapters))
	}
	var target crawler.Chapter
	for _, ch := range book.Chapters {
		if strings.Contains(ch.Title, "所谓") && strings.Contains(ch.Title, "选调生") {
			target = ch
			break
		}
	}
	if target.ID == "" {
		t.Fatalf("chapter 918 (所谓选调生) missing from %d catalog entries; last=%v", len(book.Chapters), lastChapterTitles(book.Chapters, 3))
	}
	content, err := src.Chapter(ctx, crawler.Ref{BookID: book.ID}, target)
	if err != nil {
		t.Fatal(err)
	}
	text := content.Text
	runes := len([]rune(text))
	if runes < 2500 || !strings.Contains(text, "柚米2的手机发布会") || !strings.Contains(text, "潘紫萱") {
		t.Fatalf("unexpected chapter text len=%d preview=%q", runes, trim(text, 160))
	}
	for _, junk := range []string{"朱元璋", "周启良", "洛零", "花轻言", "陈祖义", "sudugu.cc"} {
		if strings.Contains(text, junk) {
			t.Fatalf("chapter contains junk %q", junk)
		}
	}
	if strings.Contains(text, target.Title) {
		t.Fatalf("chapter still contains heading %q", target.Title)
	}
	t.Logf("book=%s author=%s chapters=%d target=%s runes=%d tail=%q", book.Title, book.Author, len(book.Chapters), target.Title, runes, trim(text[len(text)-90:], 90))
}

func trim(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func lastChapterTitles(chapters []crawler.Chapter, n int) []string {
	if n > len(chapters) {
		n = len(chapters)
	}
	out := make([]string, 0, n)
	for _, ch := range chapters[len(chapters)-n:] {
		out = append(out, ch.Title)
	}
	return out
}
