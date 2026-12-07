package wy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

type resultCacheTransport struct {
	calls int
}

func (x *resultCacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	x.calls++
	body := `{"code":200,"result":{"songCount":1,"songs":[{"id":7,"name":"track","ar":[{"name":"artist"}],"al":{"name":"album","picUrl":"http://cover"},"dt":90000}]}}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestSearchResultCacheHitsAndSeparatesCookieOverrides(t *testing.T) {
	cfg := config.Default()
	cfg.Security.LegacyGraceUnix = time.Now().Add(time.Minute).Unix()
	kv := cache.NewMemory()
	defer kv.Close()
	store := cookie.New(kv, t.TempDir())
	if _, err := store.SaveDetailed(context.Background(), cookie.WY, "MUSIC_U=service-cookie"); err != nil {
		t.Fatal(err)
	}
	up := upstream.New(cfg.Upstream)
	mock := &resultCacheTransport{}
	up.HTTPClient().Transport = mock
	rt := &router{d: &deps.Deps{Cfg: cfg, Cookies: store, KV: kv, Up: up, Guard: security.NewGuard(cfg.Security, kv)}}

	request := func(rawQuery string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		rt.search(rec, httptest.NewRequest(http.MethodGet, "/wy/api/search?"+rawQuery, nil))
		return rec
	}
	first := request("q=cache-test")
	second := request("q=cache-test")
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("search statuses = %d, %d", first.Code, second.Code)
	}
	if mock.calls != 1 {
		t.Fatalf("identical query should load once, got %d upstream calls", mock.calls)
	}

	third := request("q=cache-test&cookie=request-cookie-a")
	fourth := request("q=cache-test&cookie=request-cookie-b")
	if third.Code != http.StatusOK || fourth.Code != http.StatusOK {
		t.Fatalf("override search statuses = %d, %d", third.Code, fourth.Code)
	}
	if mock.calls != 3 {
		t.Fatalf("distinct cookie overrides should have isolated entries, got %d upstream calls", mock.calls)
	}
}

func TestSearchResultCacheStillRunsDeviceGuard(t *testing.T) {
	cfg := config.Default()
	cfg.Security.LegacyGraceUnix = time.Now().Add(time.Minute).Unix()
	kv := cache.NewMemory()
	defer kv.Close()
	store := cookie.New(kv, t.TempDir())
	if _, err := store.SaveDetailed(context.Background(), cookie.WY, "MUSIC_U=service-cookie"); err != nil {
		t.Fatal(err)
	}
	up := upstream.New(cfg.Upstream)
	mock := &resultCacheTransport{}
	up.HTTPClient().Transport = mock
	rt := &router{d: &deps.Deps{Cfg: cfg, Cookies: store, KV: kv, Up: up, Guard: security.NewGuard(cfg.Security, kv)}}

	prime := httptest.NewRecorder()
	rt.search(prime, httptest.NewRequest(http.MethodGet, "/wy/api/search?q=guard-test", nil))
	if prime.Code != http.StatusOK || mock.calls != 1 {
		t.Fatalf("prime response = %d, upstream calls = %d", prime.Code, mock.calls)
	}

	// Remove legacy grace while retaining the cache entry. A cache hit must
	// still fail device verification before ServeJSONResult is reached.
	cfg.Security.LegacyGraceUnix = 0
	rt.d.Guard = security.NewGuard(cfg.Security, kv)
	rejected := httptest.NewRecorder()
	rt.search(rejected, httptest.NewRequest(http.MethodGet, "/wy/api/search?q=guard-test", nil))
	if rejected.Code != http.StatusUnauthorized {
		t.Fatalf("unguarded cache response status = %d, body = %s", rejected.Code, rejected.Body)
	}
	if mock.calls != 1 {
		t.Fatalf("guard rejection unexpectedly reached upstream: calls=%d", mock.calls)
	}
}
