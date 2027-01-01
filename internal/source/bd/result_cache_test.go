package bd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestBDCacheableModuleResultWhitelist(t *testing.T) {
	for _, p := range []string{
		"/api/song/info", "/api/climax", "/api/search/songs", "/api/artist/search",
		"/api/album/search", "/api/playlist/search", "/api/artist/detail", "/api/artist/songs",
		"/api/artist/albums", "/api/album/detail", "/api/album/songs", "/api/playlist/public",
		"/api/playlist/songs",
	} {
		if !bdCacheableModuleResult(http.MethodGet, p) {
			t.Errorf("%s should be cached", p)
		}
	}
	for _, p := range []string{
		"/api/link", "/api/stream", "/api/lossless", "/api/feed", "/api/daily", "/api/playlists",
		"/api/playlist/create", "/api/playlist/edit", "/api/playlist/delete", "/api/playlist/add",
		"/api/playlist/remove", "/api/like", "/api/like/state", "/api/comments", "/api/comments/like",
		"/api/collect/state", "/api/album/collect", "/api/artist/follow", "/api/qr/create",
		"/api/qr/check", "/api/qr/image", "/api/checkin", "/api/checkin/status", "/api/parse",
		"/api/info", "/api/session", "/api/recognize",
	} {
		if bdCacheableModuleResult(http.MethodGet, p) {
			t.Errorf("%s must stay uncached", p)
		}
	}
	if bdCacheableModuleResult(http.MethodPost, "/api/climax") {
		t.Error("POST /api/climax must not be cached")
	}
}

func TestClimaxRouteReusesCachedResult(t *testing.T) {
	kv := cache.NewMemory()
	defer kv.Close()
	dir := t.TempDir()
	credPath := filepath.Join(dir, "credentials.json")
	raw := `{"uid":"uid-1","token":"tok-1","devId":"dev-1","updatedAt":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(credPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	// base 指向不可达地址：一旦走回源就会失败，从而证明命中缓存。
	s := &service{kv: kv, creds: newCredStore(credPath), base: "http://127.0.0.1:1/"}
	creds := s.creds.Creds()
	if creds == nil {
		t.Fatal("test credentials failed to load")
	}
	req := httptest.NewRequest(http.MethodGet, "/bd/api/climax?musicId=123", nil)
	credentialJSON, err := json.Marshal(creds)
	if err != nil {
		t.Fatal(err)
	}
	key := cache.ResultKey("bd:climax", cache.QueryFingerprint(req.URL.Query()), cache.CredentialFingerprint(string(credentialJSON)))
	payload := `{"code":200,"data":{"startMs":1234,"endMs":5678}}`
	entry, err := json.Marshal(struct {
		Status    int                 `json:"status"`
		Header    map[string][]string `json:"header"`
		Body      []byte              `json:"body"`
		Cacheable bool                `json:"cacheable"`
	}{200, map[string][]string{"Content-Type": {"application/json"}}, []byte(payload), true})
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Set(context.Background(), key, string(entry), cache.ResultTTL); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.route(rec, req, "/api/climax")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"startMs":1234`) {
		t.Fatalf("expected cached climax payload, status=%d body=%s", rec.Code, rec.Body.String())
	}
}
