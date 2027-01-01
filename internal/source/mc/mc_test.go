package mc

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
	"ammusic/internal/source/mc/crawler"
)

type testEnv struct {
	mux        http.Handler
	cfg        *config.Config
	ticket     string
	sessionKey string
	downloads  string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	cfg := config.Default()
	cfg.RedisAddr = ""
	cfg.MC.Demo = true
	cfg.MC.MangaDexLanguages = nil
	cfg.MC.Mangacopy = false
	cfg.MC.Bzmh = false
	cfg.MC.Mangaread = false
	cfg.MC.Shuhaige = false
	cfg.MC.Biquge5 = false
	cfg.MC.Xshuquge = false
	cfg.MC.Sudugu = false
	cfg.MC.QueryAlias = false
	cfg.MC.Gutenberg = false
	cfg.MC.Biquge345 = false
	cfg.MC.DownloadDir = t.TempDir()
	kv := cache.NewMemory()
	guard := security.NewGuard(cfg.Security, kv)
	d := &deps.Deps{Cfg: cfg, KV: kv, Guard: guard}
	mux := http.NewServeMux()
	Register(mux, d)
	ticket, sessionKey, _ := guard.IssueTicket(context.Background(), "devhash", "k1", security.Ticket{})
	return &testEnv{mux: mux, cfg: cfg, ticket: ticket, sessionKey: sessionKey, downloads: cfg.MC.DownloadDir}
}

func (e *testEnv) do(t *testing.T, method, path string, body []byte, auth any) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req = httpx.WithBody(req, body)
	}
	rec := httptest.NewRecorder()
	if auth == false {
		e.mux.ServeHTTP(rec, req)
		return rec
	}
	withSig := auth == true
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	nonce := hex.EncodeToString(nb)
	query := ""
	if i := strings.IndexByte(path, '?'); i >= 0 {
		query = path[i+1:]
	}
	p := path
	if i := strings.IndexByte(path, '?'); i >= 0 {
		p = path[:i]
	}
	canonical := security.Canonical(method, p, query, body, ts, nonce)
	sign := "bad-signature"
	if withSig {
		mac := hmac.New(sha256.New, []byte(e.sessionKey))
		mac.Write([]byte(canonical))
		sign = hex.EncodeToString(mac.Sum(nil))
	}
	req.Header.Set("X-Am-Ts", ts)
	req.Header.Set("X-Am-Nonce", nonce)
	req.Header.Set("X-Am-Sign", sign)
	req.Header.Set("X-Am-Ticket", e.ticket)
	req.Header.Set("X-Am-App", e.cfg.Security.AppID)
	e.mux.ServeHTTP(rec, req)
	return rec
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) json.RawMessage {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("bad envelope: %v %s", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("envelope code = %d, body = %s", env.Code, rec.Body.String())
	}
	return env.Data
}

func TestMCSearchBookChapterDownload(t *testing.T) {
	e := newTestEnv(t)

	// health 不需要设备签名，GET / HEAD 都可用
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := e.do(t, method, "/mc/api/health", nil, false)
		data := decodeEnvelope(t, rec)
		var health struct {
			OK      bool `json:"ok"`
			Sources int  `json:"sources"`
		}
		if err := json.Unmarshal(data, &health); err != nil || !health.OK || health.Sources != 1 {
			t.Fatalf("health %s = %s", method, data)
		}
	}

	rec := e.do(t, http.MethodGet, "/mc/api/sources", nil, true)
	var sources struct {
		Sources []crawler.Descriptor `json:"sources"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, rec), &sources); err != nil || len(sources.Sources) != 1 || sources.Sources[0].ID != "demo" {
		t.Fatalf("sources = %+v err=%v", sources, err)
	}

	// POST 搜索
	searchBody := []byte(`{"keyword":"演示","limit":10}`)
	rec = e.do(t, http.MethodPost, "/mc/api/search", searchBody, true)
	var search crawler.SearchResponse
	if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil || len(search.Items) != 2 {
		t.Fatalf("search = %+v err=%v", search, err)
	}
	firstBody := append([]byte(nil), rec.Body.Bytes()...)

	// GET 搜索同样可用，参数等价时命中同一份缓存
	rec = e.do(t, http.MethodGet, "/mc/api/search?keyword="+url.QueryEscape("演示"), nil, true)
	search = crawler.SearchResponse{}
	if err := json.Unmarshal(decodeEnvelope(t, rec), &search); err != nil || len(search.Items) != 2 {
		t.Fatalf("GET search = %+v err=%v", search, err)
	}
	if !bytes.Equal(firstBody, rec.Body.Bytes()) {
		t.Fatalf("cache replay mismatch:\n%s\n%s", firstBody, rec.Body.Bytes())
	}

	// resolve
	rec = e.do(t, http.MethodPost, "/mc/api/resolve", []byte(`{"url":"https://demo.local/book/demo-novel"}`), true)
	var ref crawler.Ref
	if err := json.Unmarshal(decodeEnvelope(t, rec), &ref); err != nil || ref.SourceID != "demo" || ref.BookID != "demo-novel" {
		t.Fatalf("resolve = %+v err=%v", ref, err)
	}
	rec = e.do(t, http.MethodGet, "/mc/api/resolve?url="+url.QueryEscape("https://demo.local/book/demo-manga"), nil, true)
	ref = crawler.Ref{}
	if err := json.Unmarshal(decodeEnvelope(t, rec), &ref); err != nil || ref.BookID != "demo-manga" {
		t.Fatalf("GET resolve = %+v err=%v", ref, err)
	}

	// book
	rec = e.do(t, http.MethodGet, "/mc/api/book?source=demo&book_id=demo-manga", nil, true)
	var book crawler.Book
	if err := json.Unmarshal(decodeEnvelope(t, rec), &book); err != nil || book.ID != "demo-manga" || len(book.Chapters) != 2 {
		t.Fatalf("book = %+v err=%v", book, err)
	}

	// novel chapter
	rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=demo&book_id=demo-novel&chapter_id=demo-novel:1", nil, true)
	var content crawler.ChapterContent
	if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil || !strings.Contains(content.Text, "本地演示正文") {
		t.Fatalf("chapter text = %+v err=%v", content, err)
	}
	// manga chapter
	rec = e.do(t, http.MethodGet, "/mc/api/chapter?source=demo&book_id=demo-manga&chapter_id=demo-manga:1", nil, true)
	content = crawler.ChapterContent{}
	if err := json.Unmarshal(decodeEnvelope(t, rec), &content); err != nil || len(content.Pages) != 3 {
		t.Fatalf("manga chapter = %+v err=%v", content, err)
	}

	// download (demo 小说 3 章)
	rec = e.do(t, http.MethodPost, "/mc/api/download", []byte(`{"source_id":"demo","book_id":"demo-novel","format":"txt","workers":2}`), true)
	var result crawler.DownloadResult
	if err := json.Unmarshal(decodeEnvelope(t, rec), &result); err != nil || len(result.Files) != 3 {
		t.Fatalf("download = %+v err=%v", result, err)
	}
	for _, file := range result.Files {
		if !strings.HasPrefix(file, e.downloads) {
			t.Fatalf("download escaped configured dir: %s", file)
		}
	}
}

func TestMCNegativeCases(t *testing.T) {
	e := newTestEnv(t)

	if rec := e.do(t, http.MethodGet, "/mc/api/sources", nil, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("sources without auth -> %d, want 401", rec.Code)
	}
	if rec := e.do(t, http.MethodGet, "/mc/api/sources", nil, "bad"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("sources bad sig -> %d, want 401", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/mc/api/health", nil, false); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST health -> %d, want 405", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/mc/api/book", nil, true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST book -> %d, want 405", rec.Code)
	}
	if rec := e.do(t, http.MethodGet, "/mc/api/download", nil, true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET download -> %d, want 405", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/mc/api/search", []byte(`{"keyword":"  "}`), true); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty keyword -> %d, want 400", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/mc/api/search", []byte(`{"keyword":"a","unknown":1}`), true); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field -> %d, want 400", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/mc/api/search", []byte(`not json`), true); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json -> %d, want 400", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/mc/api/resolve", []byte(`{}`), true); rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
		// Service.Resolve("") returns ErrInvalidArgument -> 400; 404 tolerated only if source missing.
		t.Fatalf("resolve empty url -> %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, http.MethodGet, "/mc/api/book?source=missing&book_id=1", nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown source -> %d, want 404", rec.Code)
	}
	if rec := e.do(t, http.MethodGet, "/mc/api/chapter?source=demo&book_id=demo-novel&chapter_id=nope", nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown chapter -> %d, want 404", rec.Code)
	}
	for _, p := range []string{"/mc/api/unknown", "/mc/api"} {
		if rec := e.do(t, http.MethodGet, p, nil, true); rec.Code != http.StatusNotFound {
			t.Fatalf("%s -> %d, want 404", p, rec.Code)
		}
	}
	ids := make([]string, mcMaxSyncChapters+1)
	for i := range ids {
		ids[i] = "c" + strconv.Itoa(i)
	}
	payload, _ := json.Marshal(map[string]any{"source_id": "demo", "book_id": "demo-novel", "chapter_ids": ids})
	if rec := e.do(t, http.MethodPost, "/mc/api/download", payload, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("too many chapter_ids -> %d, want 400", rec.Code)
	}
}
