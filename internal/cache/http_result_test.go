package cache

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServeJSONResultCachesSuccessAndPreservesHeaders(t *testing.T) {
	kv := NewMemory()
	defer kv.Close()
	key := ResultKey("http", "headers")
	calls := 0
	load := func(_ context.Context, w http.ResponseWriter) {
		calls++
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		ServeJSONResult(context.Background(), kv, key, ResultTTL, w, load)
		if w.Code != http.StatusOK || w.Body.String() != `{"ok":true}` {
			t.Fatalf("response %d = (%d, %q)", i, w.Code, w.Body.String())
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("headers not preserved: %#v", w.Header())
		}
	}
	if calls != 1 {
		t.Fatalf("successful response loaded %d times, want 1", calls)
	}
}

func TestServeJSONResultDoesNotCacheFailuresOrMarkedResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		load func(http.ResponseWriter)
	}{
		{"status", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":true}`))
		}},
		{"non-json", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(`not json`))
		}},
		{"empty", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
		}},
		{"marked", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			DisableResultCache(w)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kv := NewMemory()
			defer kv.Close()
			key := ResultKey("http", tc.name)
			calls := 0
			load := func(_ context.Context, w http.ResponseWriter) { calls++; tc.load(w) }
			var firstCode int
			for i := 0; i < 2; i++ {
				w := httptest.NewRecorder()
				ServeJSONResult(context.Background(), kv, key, time.Minute, w, load)
				if i == 0 {
					firstCode = w.Code
				} else if w.Code != firstCode {
					t.Fatalf("response status changed: %d then %d", firstCode, w.Code)
				}
			}
			if calls != 2 {
				t.Fatalf("uncacheable response load count = %d, want 2", calls)
			}
		})
	}
}

func TestServeJSONResultOversizedResponseIsBoundedAndNotCached(t *testing.T) {
	kv := NewMemory()
	defer kv.Close()
	key := ResultKey("http", "large")
	payload := strings.Repeat("x", maxResultBytes+8192)
	calls := 0
	load := func(_ context.Context, w http.ResponseWriter) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":"%s"}`, payload)
	}
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		ServeJSONResult(context.Background(), kv, key, time.Minute, w, load)
		if w.Code != http.StatusOK || w.Body.Len() != len(payload)+11 {
			t.Fatalf("oversized response %d = status %d body length %d", i, w.Code, w.Body.Len())
		}
	}
	if calls != 2 {
		t.Fatalf("oversized response calls = %d, want 2 (one upstream load per request)", calls)
	}
}

func TestServeJSONResultKVFailureStillReturnsResponse(t *testing.T) {
	base := NewMemory()
	defer base.Close()
	kv := &faultKV{KV: base, failGet: true, failSet: true}
	calls := 0
	load := func(_ context.Context, w http.ResponseWriter) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		ServeJSONResult(context.Background(), kv, ResultKey("http", "kv-failure"), time.Minute, w, load)
		if w.Code != http.StatusOK || w.Body.String() != `{"ok":true}` {
			t.Fatalf("KV failure blocked response: (%d, %q)", w.Code, w.Body.String())
		}
	}
	if calls != 2 {
		t.Fatalf("KV failure calls = %d, want 2", calls)
	}
}
