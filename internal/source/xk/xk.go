// Package xk serves the 星空视频壁纸 (xkspbz) snapshot API that used to live in
// docroot/AMmusic/xk (index.php + lib/xklib.php + refresh.php).
package xk

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ammusic/internal/deps"
)

type handlers struct {
	d *deps.Deps

	// refreshing is the in-process single-flight guard for the background
	// snapshot refresh (the on-disk lock covers multiple processes).
	refreshing atomic.Bool
	// allMu serialises all_merged.json rebuilds.
	allMu sync.Mutex
}

// Register mounts the /xk router. Every route also works behind the PHP-style
// /xk/index.php/... prefix, exactly like index.php's SCRIPT_NAME handling.
func Register(mux *http.ServeMux, d *deps.Deps) {
	h := &handlers{d: d}
	mux.HandleFunc("/xk", h.serve)
	mux.HandleFunc("/xk/", h.serve)
}

func (h *handlers) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/xk")
	// index.php strips ".*/index\.php" (greedy) from the request path.
	if i := strings.LastIndex(path, "index.php"); i >= 0 {
		path = path[i+len("index.php"):]
	}
	path = "/" + strings.Trim(path, "/")
	parts := strings.Split(strings.Trim(path, "/"), "/")

	// data/ and lib/ are not directly served in the PHP deployment.
	if path == "/data" || strings.HasPrefix(path, "/data/") || path == "/lib" || strings.HasPrefix(path, "/lib/") {
		h.fail(w, r, http.StatusForbidden, "forbidden")
		return
	}

	switch {
	case path == "/":
		h.apiInfo(w, r)

	case path == "/manifest":
		h.manifest(w, r)

	case len(parts) >= 2 && (parts[0] == "category" || parts[0] == "author"):
		h.byName(w, r, parts[0], strings.ReplaceAll(strings.Join(parts[1:], "/"), "+", " "))

	case path == "/all":
		h.listAll(w, r)

	case path == "/random":
		h.random(w, r)

	case path == "/search":
		h.search(w, r)

	case path == "/cover":
		h.cover(w, r)

	case path == "/refresh":
		h.refresh(w, r)

	case path == "/refresh/status":
		h.refreshStatus(w, r)

	case path == "/refresh/step":
		h.refreshStep(w, r)

	default:
		h.fail(w, r, http.StatusNotFound, "未知路由: "+path)
	}
}

// ---- output helpers -------------------------------------------------------

type kv struct {
	k string
	v any
}

func obj(pairs ...kv) json.RawMessage {
	buf := bytes.Buffer{}
	buf.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(encodeJSON(p.k))
		buf.WriteByte(':')
		buf.Write(encodeJSON(p.v))
	}
	buf.WriteByte('}')
	return json.RawMessage(buf.Bytes())
}

func envelope(pairs ...kv) []byte {
	buf := bytes.Buffer{}
	buf.WriteString(`{"ok":true`)
	for _, p := range pairs {
		buf.WriteByte(',')
		buf.Write(encodeJSON(p.k))
		buf.WriteByte(':')
		buf.Write(encodeJSON(p.v))
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func failBody(msg string) []byte {
	buf := bytes.Buffer{}
	buf.WriteString(`{"ok":false,"error":`)
	buf.Write(encodeJSON(msg))
	buf.WriteByte('}')
	return buf.Bytes()
}

// jsonOut is xk_json_out(): compact by default, ?pretty=1 indented, gzip when the
// client accepts it and the body is larger than 1KB.
func (h *handlers) jsonOut(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	if r.URL.Query().Get("pretty") != "" {
		var buf bytes.Buffer
		if json.Indent(&buf, body, "", "    ") == nil {
			body = buf.Bytes()
		}
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json; charset=utf-8")
	hdr.Set("Access-Control-Allow-Origin", "*")
	if len(body) > 1024 && strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		var buf bytes.Buffer
		if zw, err := gzip.NewWriterLevel(&buf, 6); err == nil {
			if _, err := zw.Write(body); err == nil && zw.Close() == nil {
				hdr.Set("Content-Encoding", "gzip")
				hdr.Set("Vary", "Accept-Encoding")
				body = buf.Bytes()
			}
		}
	}
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (h *handlers) ok(w http.ResponseWriter, r *http.Request, pairs ...kv) {
	h.jsonOut(w, r, http.StatusOK, envelope(pairs...))
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	h.jsonOut(w, r, status, failBody(msg))
}

// ---- pagination -----------------------------------------------------------

type pageResult struct {
	Page  int
	Size  int
	Total int
	Pages int
	Items []json.RawMessage
}

func paginate(items []json.RawMessage, page, size int) pageResult {
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 1
	}
	if size > 200 {
		size = 200
	}
	total := len(items)
	pages := (total + size - 1) / size
	start := (page - 1) * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	out := items[start:end]
	if out == nil {
		out = []json.RawMessage{}
	}
	return pageResult{Page: page, Size: size, Total: total, Pages: pages, Items: out}
}

func (p pageResult) pairs() []kv {
	return []kv{
		{"page", p.Page},
		{"size", p.Size},
		{"total", p.Total},
		{"pages", p.Pages},
		{"items", p.Items},
	}
}

func intParam(r *http.Request, name string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

// snapshotMaxAge reads data/max_age.txt (default 86400, 0 disables auto sync).
func (h *handlers) snapshotMaxAge() int64 {
	raw, err := os.ReadFile(h.data("max_age.txt"))
	if err != nil {
		return 86400
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// staleGuard is stale_guard(): never blocks the request.
func (h *handlers) staleGuard(ctx context.Context) {
	if maxAge := h.snapshotMaxAge(); maxAge > 0 {
		h.autoRefreshIfStale(ctx, maxAge)
	}
}

// ---- handlers -------------------------------------------------------------

func (h *handlers) apiInfo(w http.ResponseWriter, r *http.Request) {
	endpoints := obj(
		kv{"/manifest", "分类+作者列表"},
		kv{"/category/{名称}", "分类内容, ?page=&size="},
		kv{"/author/{名称}", "作者内容, ?page=&size="},
		kv{"/all", "全量壁纸, ?page=&size="},
		kv{"/random", "随机18条(实时)"},
		kv{"/search?q=关键词", "搜索"},
		kv{"/cover?url=", "封面代理缓存(白名单域名)"},
		kv{"/refresh?key=", "更新数据(密钥由 xk.refreshKey / XK_REFRESH_KEY 私有配置提供)"},
		kv{"/refresh/status?key=", "分片刷新进度(后台面板用)"},
		kv{"/refresh/step?key=&reset=1", "分片刷新:处理下一批,循环调用直到 done"},
	)
	h.ok(w, r,
		kv{"name", "星空视频壁纸 API"},
		kv{"version", "1.1"},
		kv{"endpoints", endpoints},
		kv{"sync", "列表接口自动检查快照年龄, 超 max_age.txt(默认86400秒)自动触发后台刷新"},
	)
}

func (h *handlers) manifest(w http.ResponseWriter, r *http.Request) {
	h.staleGuard(r.Context())
	var m struct {
		Generated  json.RawMessage `json:"generated"`
		Categories json.RawMessage `json:"categories"`
		Authors    json.RawMessage `json:"authors"`
	}
	if raw, err := os.ReadFile(h.data("manifest.json")); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	if len(m.Generated) == 0 {
		m.Generated = json.RawMessage("null")
	}
	if len(m.Categories) == 0 {
		m.Categories = json.RawMessage("null")
	}
	if len(m.Authors) == 0 {
		m.Authors = json.RawMessage("null")
	}
	h.ok(w, r,
		kv{"generated", m.Generated},
		kv{"categories", m.Categories},
		kv{"authors", m.Authors},
	)
}

func (h *handlers) byName(w http.ResponseWriter, r *http.Request, kind, name string) {
	h.staleGuard(r.Context())
	dir := "categories"
	if kind == "author" {
		dir = "authors"
	}
	items, ok := readJSONFile(h.data(dir, name+".json"))
	if !ok {
		h.fail(w, r, http.StatusNotFound, "未找到: "+kind+"/"+name)
		return
	}
	page := paginate(items, intParam(r, "page", 1), intParam(r, "size", 50))
	h.ok(w, r, append([]kv{{"type", kind}, {"name", name}}, page.pairs()...)...)
}

func (h *handlers) listAll(w http.ResponseWriter, r *http.Request) {
	h.staleGuard(r.Context())
	h.allMu.Lock()
	items := h.allItems()
	h.allMu.Unlock()
	page := paginate(items, intParam(r, "page", 1), intParam(r, "size", 50))
	h.ok(w, r, append([]kv{{"type", "all"}}, page.pairs()...)...)
}

func (h *handlers) random(w http.ResponseWriter, r *http.Request) {
	data, err := h.fetchDecrypted(r.Context(), xkRandomURL)
	if err != nil {
		h.fail(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	wdata, _ := data["wdata"].([]any)
	items := normalizeItems(wdata)
	if items == nil {
		items = []xkItem{}
	}
	h.ok(w, r, kv{"items", items})
}

func (h *handlers) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		h.fail(w, r, http.StatusBadRequest, "缺少参数 q")
		return
	}
	h.staleGuard(r.Context())
	h.allMu.Lock()
	all := h.allItems()
	h.allMu.Unlock()
	hits := make([]json.RawMessage, 0, 64)
	for _, item := range all {
		var probe struct {
			Name   string `json:"name"`
			Author string `json:"author"`
		}
		if json.Unmarshal(item, &probe) != nil {
			continue
		}
		if strings.Contains(probe.Name, q) || strings.Contains(probe.Author, q) {
			hits = append(hits, item)
		}
	}
	page := paginate(hits, intParam(r, "page", 1), intParam(r, "size", 50))
	h.ok(w, r, append([]kv{{"q", q}}, page.pairs()...)...)
}

func (h *handlers) cover(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("url")
	if target == "" {
		h.fail(w, r, http.StatusBadRequest, "缺少参数 url")
		return
	}
	file, cached, status, err := h.coverProxy(r.Context(), target)
	if err != nil {
		h.fail(w, r, status, err.Error())
		return
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		h.fail(w, r, http.StatusBadGateway, "封面下载失败")
		return
	}
	cacheState := "MISS"
	if cached {
		cacheState = "HIT"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "image/webp")
	hdr.Set("Cache-Control", "public, max-age=604800")
	hdr.Set("X-Cache", cacheState)
	hdr.Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (h *handlers) refreshKeyOK(r *http.Request) bool {
	want := strings.TrimSpace(h.d.Cfg.XK.RefreshKey)
	got := r.URL.Query().Get("key")
	if want == "" || got == "" || len(got) != len(want) {
		return false
	}
	var diff byte
	for i := 0; i < len(want); i++ {
		diff |= want[i] ^ got[i]
	}
	return diff == 0
}

func (h *handlers) refresh(w http.ResponseWriter, r *http.Request) {
	if !h.refreshKeyOK(r) {
		h.fail(w, r, http.StatusForbidden, "refresh key 无效或缺失")
		return
	}
	if h.refreshLocked() {
		h.ok(w, r, kv{"refreshed", false}, kv{"reason", "并发刷新中, 300秒后重试"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	categories, authors, failed := h.doRefresh(ctx)
	if failed == nil {
		failed = []string{}
	}
	h.ok(w, r,
		kv{"refreshed", true},
		kv{"categories", categories},
		kv{"authors", authors},
		kv{"failed", failed},
	)
}

func (h *handlers) refreshStatus(w http.ResponseWriter, r *http.Request) {
	if !h.refreshKeyOK(r) {
		h.fail(w, r, http.StatusForbidden, "refresh key 无效或缺失")
		return
	}
	snapshot := []kv{
		kv{"generated", h.manifestGenerated()},
		kv{"ageSeconds", h.snapshotAge()},
		kv{"categories", h.manifestCount("categories")},
		kv{"authors", h.manifestCount("authors")},
	}
	st := h.readState()
	if st == nil {
		h.ok(w, r, append([]kv{{"running", false}}, snapshot...)...)
		return
	}
	head := []kv{
		{"running", !st.Done},
		{"total", st.Total},
		{"processed", st.Processed},
		{"failed", len(st.Failed)},
		{"done", st.Done},
		{"startedAt", nilIfEmpty(st.StartedAt)},
		{"finishedAt", nilIfEmpty(st.FinishedAt)},
	}
	h.ok(w, r, append(head, snapshot...)...)
}

func (h *handlers) refreshStep(w http.ResponseWriter, r *http.Request) {
	if !h.refreshKeyOK(r) {
		h.fail(w, r, http.StatusForbidden, "refresh key 无效或缺失")
		return
	}
	if r.URL.Query().Get("reset") == "1" {
		h.clearState()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	st, err := h.refreshStepRun(ctx)
	if err != nil {
		h.fail(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	h.ok(w, r,
		kv{"running", !st.Done},
		kv{"total", st.Total},
		kv{"processed", st.Processed},
		kv{"failed", len(st.Failed)},
		kv{"done", st.Done},
	)
}

func (h *handlers) refreshStepRun(ctx context.Context) (*refreshState, error) {
	return h.runRefreshStep(ctx)
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (h *handlers) manifestGenerated() string {
	raw, err := os.ReadFile(h.data("manifest.json"))
	if err != nil {
		return ""
	}
	var m struct {
		Generated string `json:"generated"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	return m.Generated
}

func (h *handlers) manifestCount(field string) int {
	raw, err := os.ReadFile(h.data("manifest.json"))
	if err != nil {
		return 0
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return 0
	}
	var list []json.RawMessage
	if json.Unmarshal(m[field], &list) != nil {
		return 0
	}
	return len(list)
}
