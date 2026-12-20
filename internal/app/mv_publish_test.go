package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"ammusic/internal/config"
)

func buildMVTestZip(t *testing.T) []byte {
	t.Helper()
	effect := []byte("export const tune = 1;")
	sum := sha256.Sum256(effect)
	manifest := map[string]any{
		"name":        "lyric-mv",
		"version":     "2.0.1",
		"effectCount": 1,
		"totalBytes":  len(effect),
		"effects": []map[string]any{{
			"id":     "tune",
			"file":   "effects/tune.abc123.js",
			"size":   len(effect),
			"sha256": hex.EncodeToString(sum[:]),
		}},
	}
	manifestRaw, _ := json.Marshal(manifest)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string][]byte{
		"index.html":             []byte("gallery v2.0.1"),
		"player.html":            []byte("player v2.0.1"),
		"manifest.json":          manifestRaw,
		"effects/tune.abc123.js": effect,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create: %v", err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func signedMVRequest(t *testing.T, token string, body []byte, ts int64, nonce string) *http.Request {
	t.Helper()
	sum := sha256.Sum256(body)
	bodyHash := hex.EncodeToString(sum[:])
	req := httptest.NewRequest(http.MethodPost, "/v1/mv-bundle", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/zip")
	req.Header.Set("X-Ops-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Ops-Nonce", nonce)
	req.Header.Set("X-Ops-Content-SHA256", bodyHash)
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(strings.Join([]string{"POST", "/v1/mv-bundle", strconv.FormatInt(ts, 10), nonce, bodyHash}, "\n")))
	req.Header.Set("X-Ops-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req
}

func TestMVPublishSignedEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Management.Token = strings.Repeat("k", 40)
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	body := buildMVTestZip(t)

	// Missing signature headers.
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/mv-bundle", bytes.NewReader(body)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned publish = %d body=%s; want 401", rec.Code, rec.Body.String())
	}

	// Wrong signature.
	bad := signedMVRequest(t, strings.Repeat("x", 40), body, time.Now().Unix(), "nonce-badsig-1")
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, bad)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature publish = %d body=%s; want 401", rec.Code, rec.Body.String())
	}

	// Body does not match declared hash.
	now := time.Now().Unix()
	tampered := signedMVRequest(t, cfg.Management.Token, body, now, "nonce-tampered-1")
	tampered.Body = http.NoBody
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, tampered)
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusBadRequest {
		// Body is replaced with empty body; the stored body hash was for the original zip, so it must fail auth/validation.
		t.Fatalf("tampered publish = %d body=%s; want 400/401", rec.Code, rec.Body.String())
	}

	// Valid upload.
	valid := signedMVRequest(t, cfg.Management.Token, body, now, "nonce-valid-0001")
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, valid)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid publish = %d body=%s; want 200", rec.Code, rec.Body.String())
	}
	var published map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &published); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	if published["status"] != "published" || published["version"] != "2.0.1" || published["effectCount"].(float64) != 1 {
		t.Fatalf("unexpected publish response: %s", rec.Body.String())
	}

	// Replaying the same nonce must be rejected.
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, signedMVRequest(t, cfg.Management.Token, body, now, "nonce-valid-0001"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed publish = %d body=%s; want 401", rec.Code, rec.Body.String())
	}

	// The bundle is now served at /mv/.
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mv/manifest.json", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "2.0.1") {
		t.Fatalf("GET /mv/manifest.json = %d body=%s; want published manifest", rec.Code, rec.Body.String())
	}

	// GET on the publish endpoint is rejected.
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/mv-bundle", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /v1/mv-bundle = %d; want 405", rec.Code)
	}
}

func TestMVPublishDisabledWithoutToken(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Management.Token = ""
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, signedMVRequest(t, "", buildMVTestZip(t), time.Now().Unix(), "nonce-disabled-1"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("publish without token = %d body=%s; want 503", rec.Code, rec.Body.String())
	}
}
