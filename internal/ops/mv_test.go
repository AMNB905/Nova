package ops

import (
	"archive/zip"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func buildMVZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func mvFixture(t *testing.T, version, effectBody string) map[string][]byte {
	t.Helper()
	effect := []byte(effectBody)
	sum := sha256.Sum256(effect)
	fileName := "effects/tune." + hex.EncodeToString(sum[:])[:10] + ".js"
	manifest := map[string]any{
		"name":        "lyric-mv",
		"version":     version,
		"effectCount": 1,
		"totalBytes":  len(effect),
		"effects": []map[string]any{{
			"id":     "tune",
			"label":  "Tune",
			"file":   fileName,
			"size":   len(effect),
			"sha256": hex.EncodeToString(sum[:]),
		}},
	}
	manifestRaw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return map[string][]byte{
		"index.html":    []byte("<!doctype html><html><body>gallery " + version + "</body></html>"),
		"player.html":   []byte("<!doctype html><html><body>player " + version + "</body></html>"),
		"manifest.json": manifestRaw,
		fileName:        effect,
	}
}

func signedMVRequest(t *testing.T, h *apiHandler, token string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	sum := sha256.Sum256(body)
	bodyHash := hex.EncodeToString(sum[:])
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := fmt.Sprintf("mvbundle%d", time.Now().UnixNano()%1e12)
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte("POST\n/v1/mv-bundle\n" + ts + "\n" + nonce + "\n" + bodyHash))
	sig := hex.EncodeToString(mac.Sum(nil))
	req := httptest.NewRequest(http.MethodPost, "/v1/mv-bundle", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/zip")
	req.Header.Set("X-Ops-Timestamp", ts)
	req.Header.Set("X-Ops-Nonce", nonce)
	req.Header.Set("X-Ops-Signature", sig)
	req.Header.Set("X-Ops-Content-SHA256", bodyHash)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandleMVBundlePublishesAndRotatesBackup(t *testing.T) {
	dir := t.TempDir()
	token := strings.Repeat("m", 32)
	h := &apiHandler{
		controller: &apiTestController{ops: make(map[[2]string]Operation)},
		token:      []byte(token),
		nonces:     newNonceStore(),
		dataDir:    dir,
	}

	v1 := buildMVZip(t, mvFixture(t, "2.0.0", "export const tune = 'v1';"))
	rec := signedMVRequest(t, h, token, v1)
	if rec.Code != 200 {
		t.Fatalf("upload v1 = %d body=%s; want 200", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["status"] != "published" || resp["version"] != "2.0.0" || resp["effectCount"] != float64(1) {
		t.Fatalf("unexpected response: %#v", resp)
	}
	if resp["url"] != "https://music.xiaorou.top/mv/" || resp["playerUrl"] != "https://music.xiaorou.top/mv/player.html" {
		t.Fatalf("unexpected urls: %#v", resp)
	}
	if resp["previousBackedUp"] != false {
		t.Fatalf("first upload should not rotate a backup: %#v", resp)
	}
	stored, err := os.ReadFile(filepath.Join(dir, "mv", "index.html"))
	if err != nil || !strings.Contains(string(stored), "gallery 2.0.0") {
		t.Fatalf("stored index = %q err=%v", stored, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mv", "effects")); err != nil {
		t.Fatalf("effects dir missing: %v", err)
	}

	v2 := buildMVZip(t, mvFixture(t, "2.0.1", "export const tune = 'v2';"))
	rec2 := signedMVRequest(t, h, token, v2)
	if rec2.Code != 200 {
		t.Fatalf("upload v2 = %d body=%s; want 200", rec2.Code, rec2.Body.String())
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response 2: %v", err)
	}
	if resp["version"] != "2.0.1" || resp["previousBackedUp"] != true {
		t.Fatalf("unexpected response 2: %#v", resp)
	}
	stored, _ = os.ReadFile(filepath.Join(dir, "mv", "index.html"))
	if !strings.Contains(string(stored), "gallery 2.0.1") {
		t.Fatalf("active bundle not updated: %q", stored)
	}
	prev, err := os.ReadFile(filepath.Join(dir, "mv.prev", "index.html"))
	if err != nil || !strings.Contains(string(prev), "gallery 2.0.0") {
		t.Fatalf("previous bundle backup = %q err=%v", prev, err)
	}
	// Staging directories must not be left behind.
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".mv-staging-") {
			t.Fatalf("staging directory leaked: %s", entry.Name())
		}
	}
}

func TestHandleMVBundleValidation(t *testing.T) {
	dir := t.TempDir()
	h := &apiHandler{dataDir: dir}
	post := func(contentType string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/mv-bundle", bytes.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		h.handleMVBundle(rec, req)
		return rec
	}

	valid := buildMVZip(t, mvFixture(t, "2.0.0", "export const tune = 1;"))
	if rec := post("application/zip; charset=binary", valid); rec.Code != 200 {
		t.Fatalf("valid upload = %d body=%s; want 200", rec.Code, rec.Body.String())
	}

	// Leading ./ helper is accepted for zips produced by `zip -r archive.zip .`.
	dotFiles := map[string][]byte{}
	for name, data := range mvFixture(t, "2.0.2", "export const tune = 2;") {
		dotFiles["./"+name] = data
	}
	if rec := post("application/x-zip-compressed", buildMVZip(t, dotFiles)); rec.Code != 200 {
		t.Fatalf("dot-prefixed zip = %d body=%s; want 200", rec.Code, rec.Body.String())
	}

	missingPlayer := mvFixture(t, "2.0.0", "export const tune = 1;")
	delete(missingPlayer, "player.html")
	traversal := mvFixture(t, "2.0.0", "export const tune = 1;")
	traversal["../escape.txt"] = []byte("evil")
	duplicateEffect := mvFixture(t, "2.0.0", "export const tune = 1;")
	var badManifest []byte
	for name, data := range duplicateEffect {
		if name == "manifest.json" {
			var m map[string]any
			_ = json.Unmarshal(data, &m)
			m["effects"].([]any)[0].(map[string]any)["sha256"] = strings.Repeat("0", 64)
			badManifest, _ = json.Marshal(m)
		}
	}
	duplicateEffect["manifest.json"] = badManifest

	for _, tc := range []struct {
		name, contentType string
		body              []byte
		want              int
	}{
		{"missing content type", "", valid, 415},
		{"wrong content type", "application/json", valid, 415},
		{"empty body", "application/zip", nil, 400},
		{"not a zip", "application/zip", []byte("not a zip"), 400},
		{"missing player", "application/zip", buildMVZip(t, missingPlayer), 400},
		{"path traversal entry", "application/zip", buildMVZip(t, traversal), 400},
		{"sha mismatch", "application/zip", buildMVZip(t, duplicateEffect), 400},
		{"too large", "application/zip", bytes.Repeat([]byte("x"), maxMVUpload+1), 413},
	} {
		if rec := post(tc.contentType, tc.body); rec.Code != tc.want {
			t.Errorf("%s = %d body=%s; want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
	for _, escaped := range []string{
		filepath.Join(dir, "escape.txt"),
		filepath.Join(filepath.Dir(dir), "escape.txt"),
	} {
		if _, err := os.Stat(escaped); err == nil {
			t.Fatalf("traversal entry escaped the staging directory: %s", escaped)
		}
	}
	if rec := post("application/zip", valid); rec.Code != 200 {
		t.Fatalf("valid upload after failures = %d body=%s", rec.Code, rec.Body.String())
	}
}
