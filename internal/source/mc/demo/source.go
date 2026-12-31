// Package demo provides an in-memory source for trying the API and tests
// without depending on a live website.
package demo

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"strings"
	"sync"

	"ammusic/internal/source/mc/crawler"
)

type Source struct {
	books    []crawler.Book
	imgOnce  sync.Once
	imgBytes []byte
	imgErr   error
}

var _ crawler.Source = (*Source)(nil)

func New() *Source {
	return &Source{books: []crawler.Book{
		{
			SourceID:    "demo",
			ID:          "demo-novel",
			Kind:        crawler.KindNovel,
			Title:       "演示小说：山海邮差",
			Author:      "Demo",
			Description: "用于验证 Go 接口、搜索、章节与 TXT 下载的本地数据。",
			URL:         "https://demo.local/book/demo-novel",
			Tags:        []string{"演示", "小说"},
			Chapters: []crawler.Chapter{
				{ID: "demo-novel:1", Title: "第一章 灯塔", Number: 1, URL: "https://demo.local/read/demo-novel/1"},
				{ID: "demo-novel:2", Title: "第二章 潮汐", Number: 2, URL: "https://demo.local/read/demo-novel/2"},
				{ID: "demo-novel:3", Title: "第三章 回信", Number: 3, URL: "https://demo.local/read/demo-novel/3"},
			},
		},
		{
			SourceID:    "demo",
			ID:          "demo-manga",
			Kind:        crawler.KindManga,
			Title:       "演示漫画：星图",
			Author:      "Demo",
			Description: "用于验证漫画分页、图片抓取与 CBZ 打包的本地数据。",
			URL:         "https://demo.local/book/demo-manga",
			Tags:        []string{"演示", "漫画"},
			Chapters: []crawler.Chapter{
				{ID: "demo-manga:1", Title: "第1话 起点", Number: 1, URL: "https://demo.local/read/demo-manga/1"},
				{ID: "demo-manga:2", Title: "第2话 星门", Number: 2, URL: "https://demo.local/read/demo-manga/2"},
			},
		},
	}}
}

func (s *Source) Descriptor() crawler.Descriptor {
	return crawler.Descriptor{
		ID:      "demo",
		Name:    "本地演示源",
		Kind:    crawler.KindNovel,
		BaseURL: "https://demo.local",
		Hosts:   []string{"demo.local"},
		Capabilities: crawler.Capabilities{
			Search:     true,
			ResolveURL: true,
		},
	}
}

func (s *Source) ResolveURL(rawURL string) (crawler.Ref, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || strings.ToLower(u.Hostname()) != "demo.local" {
		return crawler.Ref{}, false
	}
	p := strings.Trim(u.Path, "/")
	parts := strings.Split(p, "/")
	id := parts[len(parts)-1]
	if id == "" {
		return crawler.Ref{}, false
	}
	return crawler.Ref{SourceID: "demo", BookID: id, URL: rawURL}, true
}

func (s *Source) Search(_ context.Context, q crawler.SearchQuery) (crawler.SearchResult, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	keyword := strings.ToLower(strings.TrimSpace(q.Keyword))
	switch keyword {
	case "demo":
		keyword = ""
	case "novel":
		keyword = "小说"
	case "manga":
		keyword = "漫画"
	}
	items := make([]crawler.Book, 0, len(s.books))
	for _, book := range s.books {
		if keyword != "" && !strings.Contains(strings.ToLower(book.Title), keyword) {
			if !(keyword == "小说" && book.Kind == crawler.KindNovel) &&
				!(keyword == "漫画" && book.Kind == crawler.KindManga) {
				continue
			}
		}
		if len(items) >= limit {
			break
		}
		items = append(items, cloneBook(book, false))
	}
	return crawler.SearchResult{Items: items, Page: 1, HasMore: false}, nil
}

func (s *Source) Book(_ context.Context, ref crawler.Ref) (*crawler.Book, error) {
	book, ok := s.findBook(ref)
	if !ok {
		return nil, fmt.Errorf("%w: demo book %q", crawler.ErrNotFound, ref.BookID)
	}
	clone := cloneBook(book, true)
	return &clone, nil
}

func (s *Source) Chapter(_ context.Context, ref crawler.Ref, chapter crawler.Chapter) (*crawler.ChapterContent, error) {
	book, ok := s.findBook(ref)
	if !ok {
		return nil, fmt.Errorf("%w: demo book %q", crawler.ErrNotFound, ref.BookID)
	}
	content := &crawler.ChapterContent{Chapter: chapter}
	if book.Kind == crawler.KindNovel {
		content.Text = fmt.Sprintf("这是《%s》的本地演示正文。\n\n章节：%s\n\n这里用于验证 Go 接口、并发下载与 TXT 输出。", book.Title, chapter.Title)
		return content, nil
	}
	for i := 1; i <= 3; i++ {
		content.Pages = append(content.Pages, crawler.Page{
			Index:    i,
			URL:      fmt.Sprintf("https://demo.local/pages/%s/%s/%d.png", book.ID, chapter.ID, i),
			Referer:  chapter.URL,
			Filename: fmt.Sprintf("%03d.png", i),
		})
	}
	return content, nil
}

func (s *Source) FetchPage(_ context.Context, _ crawler.Page) ([]byte, error) {
	s.imgOnce.Do(func() {
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.SetRGBA(0, 0, color.RGBA{R: 0x33, G: 0x66, B: 0xcc, A: 0xff})
		var buf bytes.Buffer
		s.imgErr = png.Encode(&buf, img)
		s.imgBytes = buf.Bytes()
	})
	if s.imgErr != nil {
		return nil, s.imgErr
	}
	return append([]byte(nil), s.imgBytes...), nil
}

func (s *Source) findBook(ref crawler.Ref) (crawler.Book, bool) {
	id := strings.TrimSpace(ref.BookID)
	if id == "" && ref.URL != "" {
		if got, ok := s.ResolveURL(ref.URL); ok {
			id = got.BookID
		}
	}
	for _, book := range s.books {
		if book.ID == id {
			return book, true
		}
	}
	return crawler.Book{}, false
}

func cloneBook(book crawler.Book, withChapters bool) crawler.Book {
	out := book
	out.Tags = append([]string(nil), book.Tags...)
	if withChapters {
		out.Chapters = append([]crawler.Chapter(nil), book.Chapters...)
	} else {
		out.Chapters = nil
	}
	return out
}
