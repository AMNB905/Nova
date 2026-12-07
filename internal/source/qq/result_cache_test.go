package qq

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/cache"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
)

func TestCachedQueryHitsAndSeparatesCookieSnapshots(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	cookies := cookie.New(kv, t.TempDir())
	if _, err := cookies.SaveDetailed(context.Background(), cookie.QQ, "uin=o123; qm_keyst=secret-cookie-a"); err != nil {
		t.Fatal(err)
	}
	s := &server{d: &deps.Deps{KV: kv, Cookies: cookies}}
	request := httptest.NewRequest(http.MethodGet, "/qq/api/search?q=cache-test&n=10", nil)
	calls := 0
	load := func(ctx context.Context, w http.ResponseWriter) {
		calls++
		if got := s.cookieText(ctx); got != "uin=o123; qm_keyst=secret-cookie-a" {
			t.Fatalf("loader cookie = %q", got)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write([]byte(`{"code":0,"data":["song"]}`))
	}
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		s.cachedQuery(w, request, "search", load)
		if w.Code != http.StatusOK || w.Body.String() != `{"code":0,"data":["song"]}` {
			t.Fatalf("response %d = (%d, %q)", i, w.Code, w.Body.String())
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("CORS header missing: %#v", w.Header())
		}
	}
	if calls != 1 {
		t.Fatalf("identical request loaded %d times, want 1", calls)
	}

	if _, err := cookies.SaveDetailed(context.Background(), cookie.QQ, "uin=o123; qm_keyst=secret-cookie-b"); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.cachedQuery(w, request, "search", func(ctx context.Context, out http.ResponseWriter) {
		calls++
		if got := s.cookieText(ctx); got != "uin=o123; qm_keyst=secret-cookie-b" {
			t.Fatalf("updated cookie = %q", got)
		}
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write([]byte(`{"code":0,"data":["other"]}`))
	})
	if calls != 2 || !strings.Contains(w.Body.String(), "other") {
		t.Fatalf("updated credential should have isolated response: calls=%d body=%q", calls, w.Body.String())
	}
}

func TestQQCacheKeyDoesNotExposeCredentialsOrQuery(t *testing.T) {
	key := cache.ResultKey("qq:search", cache.QueryFingerprint(map[string][]string{"q": {"private-query"}}), cache.CredentialFingerprint("qm_keyst=private-cookie"))
	for _, secret := range []string{"private-query", "private-cookie", "qm_keyst"} {
		if strings.Contains(key, secret) {
			t.Fatalf("cache key exposes %q: %q", secret, key)
		}
	}
}

func TestQQCacheRouteAllowlist(t *testing.T) {
	s := &server{}
	for _, path := range []string{
		"/api/search", "/api/hotkey", "/api/song", "/api/lyric",
		"/api/mv/categories", "/api/mv/list", "/api/mv/info",
		"/api/playlist/search", "/api/playlist/categories", "/api/playlist/category", "/api/playlist/detail",
		"/api/album/search", "/api/album/detail",
	} {
		if !s.cacheableQuery(http.MethodGet, path) {
			t.Errorf("stable endpoint %q is not cacheable", path)
		}
	}
	for _, path := range []string{
		"/api/url", "/api/qualities", "/api/mv/song", "/api/recognize", "/api/daily",
		"/api/playlist/recommend", "/api/profile/favorites", "/api/login/check", "/api/health",
	} {
		if s.cacheableQuery(http.MethodGet, path) {
			t.Errorf("dynamic endpoint %q is cacheable", path)
		}
	}
	if s.cacheableQuery(http.MethodHead, "/api/search") || s.cacheableQuery(http.MethodPost, "/api/search") {
		t.Fatal("non-GET methods should not be cached")
	}
}
