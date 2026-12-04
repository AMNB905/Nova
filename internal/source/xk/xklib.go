package xk

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ammusic/internal/upstream"
)

// Upstream crypto and snapshot helpers, ported from xk/lib/xklib.php.
const (
	xkKeyStr    = "9i98X0OxViK1oJhyHnOAUKRMAdHy8jy2Ik8Xv6xJ5A4oRDLD"
	xkUA        = "okhttp/3.12.0"
	xkAPIBase   = "http://api-20200527.xkspbz.com/"
	xkRandomURL = "http://119.29.201.230:12345/"
	xkChunk     = 12
)

var xkCoverHosts = map[string]bool{"i3.xkspbz.com": true}

func xkKey() []byte {
	sum := sha256.Sum256([]byte(xkKeyStr))
	return sum[:]
}

// xkItem mirrors xk_normalize_items() output.
type xkItem struct {
	Name      string   `json:"name"`
	Video     string   `json:"video"`
	Cover     string   `json:"cover"`
	Size      string   `json:"size"`
	Author    string   `json:"author"`
	Is2k      bool     `json:"is2k"`
	Width     int      `json:"width"`
	Height    *float64 `json:"height"`
	Mode      int      `json:"mode"`
	ShowTitle bool     `json:"showtitle"`
}

func pkcs7Unpad(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("AES解密失败")
	}
	n := int(b[len(b)-1])
	if n == 0 || n > aes.BlockSize || n > len(b) {
		return nil, errors.New("AES解密失败")
	}
	for _, c := range b[len(b)-n:] {
		if int(c) != n {
			return nil, errors.New("AES解密失败")
		}
	}
	return b[:len(b)-n], nil
}

func b64Decode(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, true
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return b, true
	}
	return nil, false
}

// xkDecrypt is xk_decrypt_payload(): Base64(AES-256-CBC(Base64(gzip(JSON)))).
func xkDecrypt(payload string) ([]byte, error) {
	raw, ok := b64Decode(payload)
	if !ok {
		return nil, errors.New("Base64解码失败")
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return nil, errors.New("AES解密失败")
	}
	block, err := aes.NewCipher(xkKey())
	if err != nil {
		return nil, errors.New("AES解密失败")
	}
	plain := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(plain, raw)
	plain, err = pkcs7Unpad(plain)
	if err != nil {
		return nil, err
	}
	inner, ok := b64Decode(string(plain))
	if !ok {
		return nil, errors.New("内层Base64解码失败")
	}
	zr, err := gzip.NewReader(bytes.NewReader(inner))
	if err != nil {
		return nil, errors.New("gzip解压失败")
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		return nil, errors.New("gzip解压失败")
	}
	return out, nil
}

const (
	xkUpstreamGrace = 30 * time.Second
	xkLockSeconds   = 300
)

// fetchDecrypted GETs an upstream endpoint and decrypts it.
func (h *handlers) fetchDecrypted(ctx context.Context, target string) (map[string]any, error) {
	resp, err := h.d.Up.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     target,
		Headers: map[string]string{"User-Agent": xkUA},
		Timeout: xkUpstreamGrace,
	})
	if err != nil {
		return nil, fmt.Errorf("请求失败: %s", target)
	}
	plain, err := xkDecrypt(string(resp.Body))
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if json.Unmarshal(plain, &out) != nil {
		return nil, errors.New("JSON 解析失败")
	}
	return out, nil
}

func normalizeUpstream(path string) string {
	if strings.HasPrefix(strings.ToLower(path), "http") {
		return path
	}
	return xkAPIBase + rawURLEncode(path)
}

func rawURLEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// normalizeItems is xk_normalize_items().
func normalizeItems(wdata []any) []xkItem {
	out := make([]xkItem, 0, len(wdata))
	for _, raw := range wdata {
		w, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(str(w["name"]))
		if name == "" {
			continue
		}
		size := str(w["size"])
		lines := strings.Split(size, "\n")
		sizeNum := ""
		if len(lines) > 1 {
			sizeNum = strings.TrimSpace(lines[len(lines)-1])
		}
		author := ""
		if len(lines) > 1 {
			author = strings.TrimSpace(lines[0])
		}
		var height *float64
		if v, ok := w["height"]; ok {
			f := num(v)
			height = &f
		}
		width := 2
		if v, ok := w["width"]; ok {
			width = int(num(v))
		}
		mode := 0
		if v, ok := w["mode"]; ok {
			mode = int(num(v))
		}
		showtitle := true
		if v, ok := w["showtitle"]; ok {
			showtitle = truthy(v)
		}
		out = append(out, xkItem{
			Name:      name,
			Video:     str(w["vpath"]),
			Cover:     str(w["ipath"]),
			Size:      sizeNum,
			Author:    author,
			Is2k:      strings.HasPrefix(name, "2K·"),
			Width:     width,
			Height:    height,
			Mode:      mode,
			ShowTitle: showtitle,
		})
	}
	return out
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func num(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != "" && t != "0"
	case nil:
		return false
	}
	return true
}

// ---- filesystem helpers ---------------------------------------------------

func (h *handlers) data(sub ...string) string {
	return filepath.Join(append([]string{h.d.Cfg.XK.DataDir}, sub...)...)
}

func readJSONFile(path string) ([]json.RawMessage, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	return items, true
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func encodeJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func encodeJSONIndent(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// snapshotAge is xk_snapshot_age(); the max int is returned when unparsable.
func (h *handlers) snapshotAge() int64 {
	raw, err := os.ReadFile(h.data("manifest.json"))
	if err != nil {
		return 1 << 62
	}
	var m struct {
		Generated string `json:"generated"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Generated == "" {
		return 1 << 62
	}
	t, err := time.Parse(time.RFC3339, m.Generated)
	if err != nil {
		return 1 << 62
	}
	return int64(time.Since(t).Seconds())
}

func (h *handlers) lockPath() string { return h.data("cache", "refresh.lock") }

func (h *handlers) refreshLocked() bool {
	fi, err := os.Stat(h.lockPath())
	if err != nil {
		return false
	}
	return time.Since(fi.ModTime()) < xkLockSeconds*time.Second
}

func (h *handlers) refreshLock() {
	_ = os.MkdirAll(h.data("cache"), 0o777)
	if err := os.WriteFile(h.lockPath(), []byte("1"), 0o666); err != nil {
		return
	}
	now := time.Now()
	_ = os.Chtimes(h.lockPath(), now, now)
}

func (h *handlers) refreshUnlock() { _ = os.Remove(h.lockPath()) }

// autoRefreshIfStale is xk_auto_refresh_if_stale(): the snapshot is re-fetched in
// the background so the caller is never blocked (PHP defers the work until after
// the response is flushed).
func (h *handlers) autoRefreshIfStale(ctx context.Context, maxAge int64) {
	if maxAge <= 0 || h.snapshotAge() <= maxAge || h.refreshLocked() {
		return
	}
	if !h.refreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.refreshing.Store(false)
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		_, _, _ = h.doRefresh(bg)
	}()
}

// ---- all items / search ---------------------------------------------------

// allItems is xk_all_items(): prefer the seed, else merge categories/*.json with
// a data/cache/all_merged.json cache.
func (h *handlers) allItems() []json.RawMessage {
	if seed, ok := readSeed(h.data("seed", "all_plain.json")); ok {
		return seed
	}
	order := make([]string, 0, 16)
	if raw, err := os.ReadFile(h.data("manifest.json")); err == nil {
		var m struct {
			Categories []struct {
				Name string `json:"name"`
			} `json:"categories"`
		}
		if json.Unmarshal(raw, &m) == nil {
			for _, c := range m.Categories {
				if c.Name != "" {
					order = append(order, c.Name)
				}
			}
		}
	}
	files := make([]string, 0, 32)
	seenFile := make(map[string]bool, 32)
	var newest int64
	add := func(path string) {
		if seenFile[path] {
			return
		}
		seenFile[path] = true
		files = append(files, path)
		if fi, err := os.Stat(path); err == nil && fi.ModTime().Unix() > newest {
			newest = fi.ModTime().Unix()
		}
	}
	for _, name := range order {
		if name == "公告" {
			continue
		}
		path := h.data("categories", name+".json")
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() {
			add(path)
		}
	}
	globbed, _ := filepath.Glob(h.data("categories", "*.json"))
	for _, path := range globbed {
		base := strings.TrimSuffix(filepath.Base(path), ".json")
		if base == "公告" {
			continue
		}
		add(path)
	}

	cachePath := h.data("cache", "all_merged.json")
	if fi, err := os.Stat(cachePath); err == nil && fi.ModTime().Unix() >= newest {
		if cached, ok := readJSONFile(cachePath); ok && len(cached) > 0 {
			return cached
		}
	}

	seenVideo := make(map[string]bool, 4096)
	out := make([]json.RawMessage, 0, 4096)
	for _, path := range files {
		items, ok := readJSONFile(path)
		if !ok {
			continue
		}
		for _, item := range items {
			var probe struct {
				Video string `json:"video"`
			}
			_ = json.Unmarshal(item, &probe)
			if probe.Video == "" || seenVideo[probe.Video] {
				continue
			}
			seenVideo[probe.Video] = true
			out = append(out, item)
		}
	}
	_ = writeFileAtomic(cachePath, encodeJSON(out))
	return out
}

// readSeed normalises data/seed/all_plain.json exactly like the PHP branch.
func readSeed(path string) ([]json.RawMessage, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var seed struct {
		Wdata []any `json:"wdata"`
	}
	if json.Unmarshal(raw, &seed) != nil {
		return nil, false
	}
	items := normalizeItems(seed.Wdata)
	out := make([]json.RawMessage, 0, len(items))
	for _, it := range items {
		out = append(out, json.RawMessage(encodeJSON(it)))
	}
	return out, true
}

// ---- refresh engine -------------------------------------------------------

type manifestEntry struct {
	Name     string `json:"name"`
	Count    int    `json:"count"`
	Color    string `json:"color"`
	LongName string `json:"longName,omitempty"`
}

type refreshTask struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Author   bool   `json:"author"`
	Color    string `json:"color"`
	LongName string `json:"longName"`
}

type refreshState struct {
	StartedAt  string          `json:"startedAt"`
	Total      int             `json:"total"`
	Processed  int             `json:"processed"`
	Tasks      []refreshTask   `json:"tasks,omitempty"`
	Categories []manifestEntry `json:"categories"`
	Authors    []manifestEntry `json:"authors"`
	Failed     []string        `json:"failed"`
	Done       bool            `json:"done"`
	FinishedAt string          `json:"finishedAt,omitempty"`
}

func (s *refreshState) ensure() {
	if s.Categories == nil {
		s.Categories = []manifestEntry{}
	}
	if s.Authors == nil {
		s.Authors = []manifestEntry{}
	}
	if s.Failed == nil {
		s.Failed = []string{}
	}
}

func (h *handlers) statePath() string { return h.data("cache", "refresh_state.json") }

func (h *handlers) readState() *refreshState {
	raw, err := os.ReadFile(h.statePath())
	if err != nil {
		return nil
	}
	var st refreshState
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	st.ensure()
	return &st
}

func (h *handlers) writeState(st *refreshState) {
	_ = writeFileAtomic(h.statePath(), encodeJSON(st))
}

func (h *handlers) clearState() { _ = os.Remove(h.statePath()) }

// adminTasks is the admin-n.json → task list conversion shared by begin/doRefresh.
func (h *handlers) adminTasks(ctx context.Context) ([]refreshTask, error) {
	admin, err := h.fetchDecrypted(ctx, xkAPIBase+"admin-n.json")
	if err != nil {
		return nil, err
	}
	items, _ := admin["item"].([]any)
	tasks := make([]refreshTask, 0, len(items))
	for _, raw := range items {
		it, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := str(it["name"])
		if name == "" || strings.Contains(name, "随机") {
			continue
		}
		tasks = append(tasks, refreshTask{
			Name:     name,
			Path:     str(it["path"]),
			Author:   num(it["mode"]) == 1,
			Color:    str(it["color"]),
			LongName: str(it["longName"]),
		})
	}
	return tasks, nil
}

func (h *handlers) beginRefresh(ctx context.Context) (*refreshState, error) {
	tasks, err := h.adminTasks(ctx)
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		if tasks[i].LongName == "" {
			tasks[i].LongName = tasks[i].Name
		}
	}
	st := &refreshState{
		StartedAt: time.Now().Format(time.RFC3339),
		Total:     len(tasks),
		Tasks:     tasks,
	}
	st.ensure()
	h.writeState(st)
	return st, nil
}

// applyTask fetches one upstream list and writes categories/ or authors/.
func (h *handlers) applyTask(ctx context.Context, t refreshTask) (manifestEntry, error) {
	data, err := h.fetchDecrypted(ctx, normalizeUpstream(t.Path))
	if err != nil {
		return manifestEntry{}, err
	}
	wdata, _ := data["wdata"].([]any)
	items := normalizeItems(wdata)
	entry := manifestEntry{Name: t.Name, Count: len(items), Color: t.Color}
	dir := "categories"
	if t.Author {
		dir = "authors"
		entry.LongName = t.LongName
		if entry.LongName == "" {
			entry.LongName = t.Name
		}
	}
	if err := writeFileAtomic(h.data(dir, t.Name+".json"), encodeJSON(items)); err != nil {
		return entry, err
	}
	return entry, nil
}

func (h *handlers) writeSeed(ctx context.Context) error {
	all, err := h.fetchDecrypted(ctx, xkAPIBase+"all.json")
	if err != nil {
		return err
	}
	body := encodeJSON(map[string]any{"wdata": all["wdata"]})
	return writeFileAtomic(h.data("seed", "all_plain.json"), body)
}

func (h *handlers) writeManifest(stats map[string]int, categories, authors []manifestEntry) {
	manifest := struct {
		Generated  string          `json:"generated"`
		Stats      map[string]int  `json:"stats"`
		Categories []manifestEntry `json:"categories"`
		Authors    []manifestEntry `json:"authors"`
	}{
		Generated:  time.Now().Format(time.RFC3339),
		Stats:      stats,
		Categories: categories,
		Authors:    authors,
	}
	_ = writeFileAtomic(h.data("manifest.json"), encodeJSONIndent(manifest))
}

func (h *handlers) invalidateMerged() { _ = os.Remove(h.data("cache", "all_merged.json")) }

// doRefresh is xk_do_refresh(); it always releases the lock.
func (h *handlers) doRefresh(ctx context.Context) (categories, authors int, failed []string) {
	h.refreshLock()
	failed = []string{}
	catEntries := []manifestEntry{}
	authEntries := []manifestEntry{}
	lastCount := 0
	defer func() {
		h.refreshUnlock()
	}()
	tasks, err := h.adminTasks(ctx)
	if err != nil {
		return 0, 0, []string{"admin-n: " + err.Error()}
	}
	_ = os.MkdirAll(h.data("categories"), 0o777)
	_ = os.MkdirAll(h.data("authors"), 0o777)
	for _, t := range tasks {
		if t.LongName == "" {
			t.LongName = t.Name
		}
		entry, err := h.applyTask(ctx, t)
		if err != nil {
			failed = append(failed, t.Name+": "+err.Error())
			continue
		}
		lastCount = entry.Count
		if t.Author {
			authEntries = append(authEntries, entry)
		} else {
			catEntries = append(catEntries, entry)
		}
	}
	if err := h.writeSeed(ctx); err != nil {
		failed = append(failed, "all: "+err.Error())
	}
	h.writeManifest(map[string]int{
		"total_all":  lastCount,
		"categories": len(catEntries),
		"authors":    len(authEntries),
	}, catEntries, authEntries)
	return len(catEntries), len(authEntries), failed
}

// runRefreshStep is xk_refresh_step(): at most xkChunk tasks per call.
func (h *handlers) runRefreshStep(ctx context.Context) (*refreshState, error) {
	st := h.readState()
	if st == nil {
		var err error
		st, err = h.beginRefresh(ctx)
		if err != nil {
			return nil, err
		}
	}
	if st.Done {
		return st, nil
	}
	_ = os.MkdirAll(h.data("categories"), 0o777)
	_ = os.MkdirAll(h.data("authors"), 0o777)

	end := st.Processed + xkChunk
	if end > st.Total {
		end = st.Total
	}
	for i := st.Processed; i < end && i < len(st.Tasks); i++ {
		t := st.Tasks[i]
		entry, err := h.applyTask(ctx, t)
		if err != nil {
			st.Failed = append(st.Failed, t.Name+": "+err.Error())
			continue
		}
		if t.Author {
			st.Authors = append(st.Authors, entry)
		} else {
			st.Categories = append(st.Categories, entry)
		}
	}
	st.Processed = end
	if end >= st.Total {
		if err := h.writeSeed(ctx); err != nil {
			st.Failed = append(st.Failed, "all: "+err.Error())
		}
		h.writeManifest(map[string]int{
			"categories": len(st.Categories),
			"authors":    len(st.Authors),
		}, st.Categories, st.Authors)
		h.invalidateMerged()
		st.Done = true
		st.FinishedAt = time.Now().Format(time.RFC3339)
		st.Tasks = nil
	}
	h.writeState(st)
	return st, nil
}

// coverProxy is xk_cover_proxy(): whitelisted host + on-disk cache.
func (h *handlers) coverProxy(ctx context.Context, rawURL string) (path string, cached bool, status int, err error) {
	parsed, perr := url.Parse(rawURL)
	host := ""
	if perr == nil {
		host = parsed.Hostname()
	}
	if !xkCoverHosts[host] {
		return "", false, http.StatusBadRequest, errors.New("域名不在白名单")
	}
	lower := strings.ToLower(rawURL)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", false, http.StatusBadRequest, errors.New("URL 非法")
	}
	sum := md5.Sum([]byte(rawURL))
	file := h.data("cache", "cover", hex.EncodeToString(sum[:])+".webp")
	if fi, err := os.Stat(file); err == nil && fi.Size() > 0 {
		return file, true, http.StatusOK, nil
	}
	resp, derr := h.d.Up.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     rawURL,
		Headers: map[string]string{"User-Agent": xkUA},
		Timeout: 20 * time.Second,
	})
	if derr != nil || resp.Status < 200 || resp.Status >= 300 || len(resp.Body) < 32 {
		return "", false, http.StatusBadGateway, errors.New("封面下载失败")
	}
	if werr := writeFileAtomic(file, resp.Body); werr != nil {
		_ = os.MkdirAll(filepath.Dir(file), 0o777)
		if werr = os.WriteFile(file, resp.Body, 0o666); werr != nil {
			return "", false, http.StatusBadGateway, errors.New("封面下载失败")
		}
	}
	return file, false, http.StatusOK, nil
}

// ---- concurrency helpers --------------------------------------------------
