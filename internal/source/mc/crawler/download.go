package crawler

import (
	"archive/zip"
	"context"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Downloader stores chapters on disk. Novel chapters become TXT files; manga
// chapters become CBZ archives or image folders.
type Downloader struct {
	Registry *Registry
	OutDir   string
}

func NewDownloader(registry *Registry) *Downloader {
	return &Downloader{Registry: registry, OutDir: "downloads"}
}

type chapterOutcome struct {
	files   []string
	skipped bool
	done    bool
	err     error
}

func (d *Downloader) Download(ctx context.Context, ref Ref, opts DownloadOptions) (*DownloadResult, error) {
	src, ref, err := (&Service{Registry: d.Registry}).resolveRef(ref)
	if err != nil {
		return nil, err
	}
	book, err := src.Book(ctx, ref)
	if err != nil {
		return nil, err
	}
	if book == nil {
		return nil, fmt.Errorf("%w: source %q returned a nil book", ErrNotFound, ref.SourceID)
	}

	kind := book.Kind
	if kind == "" {
		kind = src.Descriptor().Kind
	}
	if !kind.Valid() {
		return nil, fmt.Errorf("%w: invalid book kind %q", ErrInvalidArgument, kind)
	}
	if book.SourceID == "" {
		book.SourceID = src.Descriptor().ID
	}
	if book.Kind == "" {
		book.Kind = kind
	}
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" || format == "auto" {
		if kind == KindNovel {
			format = "txt"
		} else {
			format = "cbz"
		}
	}
	if kind == KindNovel && format != "txt" {
		return nil, fmt.Errorf("%w: novel format %q, want txt", ErrInvalidArgument, format)
	}
	if kind == KindManga && format != "cbz" && format != "images" {
		return nil, fmt.Errorf("%w: manga format %q, want cbz or images", ErrInvalidArgument, format)
	}

	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		outDir = strings.TrimSpace(d.OutDir)
	}
	if outDir == "" {
		outDir = "downloads"
	}
	bookTitle := book.Title
	if strings.TrimSpace(bookTitle) == "" {
		bookTitle = book.ID
	}
	bookDir := filepath.Join(outDir, safeName(src.Descriptor().ID), safeName(bookTitle))
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		return nil, err
	}

	selected := selectChapters(book.Chapters, opts.ChapterIDs)
	result := &DownloadResult{Book: book, Failed: make(map[string]string)}
	var jobs []chapterJob
	for i, ch := range selected {
		if ch.Locked && !opts.IncludeLocked {
			result.Skipped = append(result.Skipped, ch.Title)
			continue
		}
		jobs = append(jobs, chapterJob{index: i, chapter: ch})
	}
	if len(jobs) == 0 {
		return result, nil
	}

	workers := opts.Workers
	if workers <= 0 {
		workers = 3
	}
	if workers > 8 {
		workers = 8
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}

	outcomes := make([]chapterOutcome, len(selected))
	jobCh := make(chan chapterJob)
	var wg sync.WaitGroup
	go func() {
		defer close(jobCh)
		for _, job := range jobs {
			select {
			case jobCh <- job:
			case <-ctx.Done():
				return
			}
		}
	}()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				files, skipped, err := d.downloadChapter(ctx, src, ref, job.chapter, job.index, bookDir, format, opts)
				outcomes[job.index] = chapterOutcome{files: files, skipped: skipped, done: true, err: err}
			}
		}()
	}
	wg.Wait()

	for i, ch := range selected {
		if ch.Locked && !opts.IncludeLocked {
			continue
		}
		outcome := outcomes[i]
		if !outcome.done {
			if err := ctx.Err(); err != nil {
				result.Failed[ch.ID] = err.Error()
			} else {
				result.Failed[ch.ID] = "chapter was not processed"
			}
			continue
		}
		if outcome.err != nil {
			result.Failed[ch.ID] = outcome.err.Error()
			continue
		}
		if outcome.skipped {
			result.Skipped = append(result.Skipped, ch.Title)
		}
		result.Files = append(result.Files, outcome.files...)
	}
	return result, nil
}

type chapterJob struct {
	index   int
	chapter Chapter
}

func selectChapters(chapters []Chapter, ids []string) []Chapter {
	if len(ids) == 0 {
		return chapters
	}
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	out := make([]Chapter, 0, len(ids))
	for _, ch := range chapters {
		if _, ok := want[ch.ID]; ok {
			out = append(out, ch)
		}
	}
	return out
}

func (d *Downloader) downloadChapter(
	ctx context.Context,
	src Source,
	ref Ref,
	ch Chapter,
	index int,
	bookDir string,
	format string,
	opts DownloadOptions,
) ([]string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	base := fmt.Sprintf("%03d-%s", index+1, safeName(ch.Title))
	if strings.TrimSpace(ch.Title) == "" {
		base = fmt.Sprintf("%03d-%s", index+1, safeName(ch.ID))
	}
	content, err := src.Chapter(ctx, ref, ch)
	if err != nil {
		return nil, false, err
	}
	if content == nil {
		return nil, false, fmt.Errorf("%w: chapter %q returned no content", ErrNotFound, ch.ID)
	}

	switch format {
	case "txt":
		target := filepath.Join(bookDir, base+".txt")
		if opts.SkipExisting && nonEmptyFile(target) {
			return nil, true, nil
		}
		text := strings.TrimSpace(content.Text)
		if text == "" {
			return nil, false, fmt.Errorf("%w: chapter %q has no text", ErrNotFound, ch.ID)
		}
		title := ch.Title
		if strings.TrimSpace(title) == "" {
			title = content.Chapter.Title
		}
		body := title + "\n\n" + text + "\n"
		if err := writeAtomic(target, []byte(body), 0o644); err != nil {
			return nil, false, err
		}
		return []string{target}, false, nil

	case "images":
		pages := content.Pages
		if len(pages) == 0 {
			return nil, false, fmt.Errorf("%w: chapter %q has no pages", ErrNotFound, ch.ID)
		}
		dir := filepath.Join(bookDir, base)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, false, err
		}
		var files []string
		for i, page := range pages {
			if err := ctx.Err(); err != nil {
				return files, false, err
			}
			target := filepath.Join(dir, pageFilename(page, i))
			if opts.SkipExisting && nonEmptyFile(target) {
				continue
			}
			data, err := src.FetchPage(ctx, page)
			if err != nil {
				return files, false, fmt.Errorf("page %d: %w", page.Index, err)
			}
			if len(data) == 0 {
				return files, false, fmt.Errorf("page %d: empty body", page.Index)
			}
			if err := writeAtomic(target, data, 0o644); err != nil {
				return files, false, err
			}
			files = append(files, target)
		}
		if len(files) == 0 && opts.SkipExisting {
			return nil, true, nil
		}
		return files, false, nil

	case "cbz":
		target := filepath.Join(bookDir, base+".cbz")
		if opts.SkipExisting && nonEmptyFile(target) {
			return nil, true, nil
		}
		pages := content.Pages
		if len(pages) == 0 {
			return nil, false, fmt.Errorf("%w: chapter %q has no pages", ErrNotFound, ch.ID)
		}
		if err := writeCBZ(ctx, src, target, pages); err != nil {
			return nil, false, err
		}
		return []string{target}, false, nil
	}
	return nil, false, fmt.Errorf("%w: format %q", ErrInvalidArgument, format)
}

func writeCBZ(ctx context.Context, src Source, target string, pages []Page) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".cbz-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()

	zw := zip.NewWriter(tmp)
	for i, page := range pages {
		if err := ctx.Err(); err != nil {
			_ = zw.Close()
			return err
		}
		data, err := src.FetchPage(ctx, page)
		if err != nil {
			_ = zw.Close()
			return fmt.Errorf("page %d: %w", page.Index, err)
		}
		if len(data) == 0 {
			_ = zw.Close()
			return fmt.Errorf("page %d: empty body", page.Index)
		}
		header := &zip.FileHeader{Name: pageFilename(page, i), Method: zip.Store}
		header.Modified = time.Now()
		w, err := zw.CreateHeader(header)
		if err != nil {
			_ = zw.Close()
			return err
		}
		if _, err := w.Write(data); err != nil {
			_ = zw.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	keep = true
	return nil
}

func writeAtomic(target string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	keep = true
	return nil
}

func nonEmptyFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func pageFilename(page Page, index int) string {
	name := strings.TrimSpace(page.Filename)
	if name != "" {
		name = safeName(name)
		if path.Ext(name) == "" {
			name += ".jpg"
		}
		return name
	}
	ext := ".jpg"
	if u, err := url.Parse(page.URL); err == nil {
		if candidate := strings.ToLower(path.Ext(u.Path)); candidate != "" && len(candidate) <= 6 {
			ext = candidate
		}
	}
	return fmt.Sprintf("%03d%s", index+1, ext)
}

func safeName(in string) string {
	in = strings.TrimSpace(in)
	if in == "" {
		return "untitled"
	}
	var b strings.Builder
	for _, r := range in {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), " .")
	if out == "" {
		return "untitled"
	}
	runes := []rune(out)
	if len(runes) > 80 {
		out = string(runes[:80])
	}
	stem := strings.ToUpper(out)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	switch stem {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		out = "_" + out
	}
	return out
}
