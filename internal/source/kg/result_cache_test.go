package kg

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
)

func TestServeCachedResultCachesByQueryAndCookie(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	dir := t.TempDir()
	cookiePath := filepath.Join(dir, "cookie.txt")
	if err := os.WriteFile(cookiePath, []byte("userid=100; token=aaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &service{kv: kv, creds: newCredStore(cookiePath), edition: Concept}
	loads := 0
	load := func(w http.ResponseWriter, _ *http.Request) {
		loads++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":{}}`))
	}

	req := httptest.NewRequest(http.MethodGet, "/kg/api/climax?hash=abc", nil)
	first := httptest.NewRecorder()
	s.serveCachedResult(first, req, "/api/climax", load)
	second := httptest.NewRecorder()
	s.serveCachedResult(second, req, "/api/climax", load)
	if loads != 1 {
		t.Fatalf("same request loaded %d times, want 1", loads)
	}
	if first.Code != http.StatusOK || second.Code != http.StatusOK || first.Body.String() != second.Body.String() {
		t.Fatalf("cached responses differ: first=%d %s second=%d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}

	changedQuery := httptest.NewRequest(http.MethodGet, "/kg/api/climax?hash=def", nil)
	s.serveCachedResult(httptest.NewRecorder(), changedQuery, "/api/climax", load)
	if loads != 2 {
		t.Fatalf("changed query was not isolated: loads=%d, want 2", loads)
	}

	// 换了 cookie（重新登录）后旧缓存不能复用。
	if err := os.WriteFile(cookiePath, []byte("userid=100; token=bbb"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.serveCachedResult(httptest.NewRecorder(), req, "/api/climax", load)
	if loads != 3 {
		t.Fatalf("changed cookie was not isolated: loads=%d, want 3", loads)
	}

	// 概念版与标准版命名空间互不串用。
	standard := &service{kv: kv, creds: newCredStore(cookiePath), edition: Standard}
	standard.serveCachedResult(httptest.NewRecorder(), req, "/api/climax", load)
	if loads != 4 {
		t.Fatalf("edition namespace was not isolated: loads=%d, want 4", loads)
	}
}

func TestCacheableResultEndpointWhitelist(t *testing.T) {
	s := &service{edition: Concept}
	get := func(p string) *http.Request {
		return httptest.NewRequest(http.MethodGet, "/kg"+p, nil)
	}
	for _, p := range []string{
		"/api/search", "/api/search/album", "/api/artist/search", "/api/artist", "/api/artist/songs",
		"/api/artist/albums", "/api/album", "/api/album/songs", "/api/playlist/search",
		"/api/playlist/public", "/api/playlist/songs", "/api/lyrics", "/api/climax",
		"/api/rank/list", "/api/rank/info", "/api/rank/song", "/api/rank/songs", "/api/rank/vols",
		"/api/recommend/playlists", "/api/music/ext", "/api/music/ext_info",
	} {
		if !s.cacheableResult(get(p), p) {
			t.Errorf("%s should be cached", p)
		}
	}
	for _, p := range []string{
		"/api/link", "/api/feed", "/api/daily", "/api/theme", "/api/playlists", "/api/playlist/create",
		"/api/playlist/delete", "/api/playlist/add", "/api/playlist/remove", "/api/like",
		"/api/album/collect", "/api/artist/follow", "/api/albums/collected", "/api/artists/followed",
		"/api/qr/create", "/api/qr/check", "/api/checkin", "/api/checkin/status", "/api/recognize",
		"/api/recognize/v1", "/api/recognize/v2", "/api/comments", "/api/comments/replies",
		"/api/history/list", "/api/link/recognize", "/api/session", "/api/health",
	} {
		if s.cacheableResult(get(p), p) {
			t.Errorf("%s must stay uncached", p)
		}
	}
	if s.cacheableResult(httptest.NewRequest(http.MethodPost, "/kg/api/climax", nil), "/api/climax") {
		t.Error("POST /api/climax must not be cached")
	}
}

func TestClimaxRouteUsesResultCache(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Kugou.CookieFile = filepath.Join(dir, "cookie.txt")
	cfg.Kugou.AdminTokenFile = filepath.Join(dir, "admin_token.txt")
	cookieText := "userid=100; token=aaa"
	if err := os.WriteFile(cfg.Kugou.CookieFile, []byte(cookieText), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Kugou.AdminTokenFile, []byte("admin"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newServiceWith(&deps.Deps{Cfg: cfg, KV: kv}, Concept, cfg.Kugou.CookieFile, cfg.Kugou.AdminTokenFile, "/kg")
	mux := http.NewServeMux()
	mux.HandleFunc("/kg", s.handle)
	mux.HandleFunc("/kg/", s.handle)

	// hash 非 32 位且没带歌名歌手：handleClimax 全程不联网，直接返回空高潮点。
	const target = "/kg/api/climax?hash=short"
	var first string
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d status=%d body=%s", i, rec.Code, rec.Body.String())
		}
		if i == 0 {
			first = rec.Body.String()
		} else if rec.Body.String() != first {
			t.Fatalf("cached climax response changed: %q vs %q", first, rec.Body.String())
		}
	}

	key := cache.ResultKey(
		"kg:concept:climax",
		cache.QueryFingerprint(httptest.NewRequest(http.MethodGet, target, nil).URL.Query()),
		cache.CredentialFingerprint(cookieText),
	)
	body, err := kv.Get(context.Background(), key)
	if err != nil || body == "" {
		t.Fatalf("climax result was not cached: err=%v body=%q", err, body)
	}
}
