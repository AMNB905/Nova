package bd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/cache"
)

func TestServeResultCachesByQueryAndCompleteCredentials(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	s := &service{kv: kv}
	creds := &Credentials{UID: "uid-secret", Token: "token-secret", DevID: "device-secret", UpdatedAt: "credential-version"}
	req := httptest.NewRequest(http.MethodGet, "/bd/api/search?keyword=secret-query&page=2", nil)
	loads := 0
	load := func(_ context.Context, w http.ResponseWriter) {
		loads++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":[]}`))
	}

	first := httptest.NewRecorder()
	s.serveResult(first, req, "search", creds, load)
	second := httptest.NewRecorder()
	s.serveResult(second, req, "search", creds, load)
	if loads != 1 {
		t.Fatalf("same request loaded %d times, want 1", loads)
	}
	if first.Code != http.StatusOK || second.Code != http.StatusOK || first.Body.String() != second.Body.String() {
		t.Fatalf("cached responses differ: first=%d %s second=%d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}

	variants := []*Credentials{
		{UID: "uid-other", Token: creds.Token, DevID: creds.DevID, UpdatedAt: creds.UpdatedAt},
		{UID: creds.UID, Token: "token-other", DevID: creds.DevID, UpdatedAt: creds.UpdatedAt},
		{UID: creds.UID, Token: creds.Token, DevID: "device-other", UpdatedAt: creds.UpdatedAt},
		{UID: creds.UID, Token: creds.Token, DevID: creds.DevID, UpdatedAt: "credential-version-2"},
	}
	for _, variant := range variants {
		out := httptest.NewRecorder()
		s.serveResult(out, req, "search", variant, load)
	}
	if loads != 5 {
		t.Fatalf("credential variants loaded %d total times, want 5", loads)
	}

	changedQuery := httptest.NewRequest(http.MethodGet, "/bd/api/search?keyword=secret-query&page=3", nil)
	out := httptest.NewRecorder()
	s.serveResult(out, changedQuery, "search", creds, load)
	if loads != 6 {
		t.Fatalf("changed query was not isolated: loads=%d, want 6", loads)
	}

	credentialJSON, err := json.Marshal(creds)
	if err != nil {
		t.Fatal(err)
	}
	key := cache.ResultKey("bd:search", cache.QueryFingerprint(req.URL.Query()), cache.CredentialFingerprint(string(credentialJSON)))
	for _, secret := range []string{"uid-secret", "token-secret", "device-secret", "secret-query"} {
		if strings.Contains(key, secret) {
			t.Fatalf("cache key contains raw secret %q", secret)
		}
	}
}

func TestRouteCredentialGuardRunsBeforeCachedResult(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	s := &service{kv: kv, creds: newCredStore(t.TempDir() + "/missing.json")}
	// A matching result entry must not bypass the credential gate.
	req := httptest.NewRequest(http.MethodGet, "/bd/api/search?keyword=anything", nil)
	credJSON := "null"
	key := cache.ResultKey("bd:search", cache.QueryFingerprint(req.URL.Query()), cache.CredentialFingerprint(credJSON))
	if err := kv.Set(context.Background(), key, `{"Status":200,"Header":{"Content-Type":["application/json"]},"Body":"eyJjb2RlIjoyMDAsImRhdGEiOltdfQ==","Cacheable":true}`, cache.ResultTTL); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.route(rec, req, "/api/search")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("route status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
}

func TestServeResultDoesNotCacheNonGetMethods(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	s := &service{kv: kv}
	loads := 0
	load := func(_ context.Context, w http.ResponseWriter) {
		loads++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200}`))
	}
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/bd/api/search?keyword=test", nil)
		rec := httptest.NewRecorder()
		s.serveResult(rec, req, "search", &Credentials{UID: "1", Token: "token"}, load)
	}
	if loads != 2 {
		t.Fatalf("POST was cached: load count = %d, want 2", loads)
	}
}
