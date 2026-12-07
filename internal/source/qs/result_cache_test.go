package qs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
)

type countingKV struct {
	cache.KV
	gets int
}

func (k *countingKV) Get(ctx context.Context, key string) (string, error) {
	k.gets++
	return k.KV.Get(ctx, key)
}

func TestResultCacheKeyBindsCookieWithoutExposingIt(t *testing.T) {
	c := &client{deviceID: "device-secret", signerURL: "https://signer", signerToken: "signer-secret", apiBase: qsAPIBase}
	r := httptest.NewRequest(http.MethodGet, "/qs/api/search?q=private-query", nil)
	key := c.resultCacheKey("search", r, "sessionid=cookie-secret")
	for _, secret := range []string{"cookie-secret", "device-secret", "signer-secret", "private-query"} {
		if strings.Contains(key, secret) {
			t.Fatalf("cache key exposed %q: %q", secret, key)
		}
	}
	if key == c.resultCacheKey("search", r, "sessionid=other-cookie") {
		t.Fatal("different cookies shared a cache key")
	}
}

func TestSearchValidatesBeforeCacheLookup(t *testing.T) {
	kv := &countingKV{KV: cache.NewMemory()}
	defer kv.Close()
	c := newClient(&deps.Deps{Cfg: config.Default(), KV: kv})
	w := httptest.NewRecorder()
	c.handleSearch(w, httptest.NewRequest(http.MethodGet, "/qs/api/search", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusBadRequest)
	}
	if kv.gets != 0 {
		t.Fatalf("invalid request touched cache %d times", kv.gets)
	}
}

func TestSearchServesCachedJSONResult(t *testing.T) {
	kv := &countingKV{KV: cache.NewMemory()}
	defer kv.Close()
	c := newClient(&deps.Deps{Cfg: config.Default(), KV: kv})
	r := httptest.NewRequest(http.MethodGet, "/qs/api/search?q=cached", nil)
	cookieSnapshot := c.readCookie()
	key := c.resultCacheKey("search", r, cookieSnapshot)
	stored := `{"status":200,"header":{"Content-Type":["application/json; charset=utf-8"]},"body":"eyJjb2RlIjoyMDAsImRhdGEiOltdfQo=","cacheable":true}`
	if err := kv.Set(r.Context(), key, stored, cache.ResultTTL); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	c.handleSearch(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "{\"code\":200,\"data\":[]}\n" {
		t.Fatalf("cached response = (%d, %q)", w.Code, w.Body.String())
	}
	if kv.gets != 1 {
		t.Fatalf("cache reads = %d, want 1", kv.gets)
	}
}
