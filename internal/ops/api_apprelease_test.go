package ops

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUpdateAppManifestPreservesForce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "update", "update.json")
	orig := `{
  "latest": {"code":176,"name":"0.7.63","url":"u","fallback":"https://example.com/repo","notes":"n","asset":"a","size":1,"sha256":"s"},
  "force": {"belowCode":29,"message":"旧"}
}`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	latest := appUpdateLatest{Code: 177, Name: "0.7.64", URL: "u2", Notes: "新", Asset: "Nova-0.7.64.apk", Size: 2, SHA256: "d"}
	if err := updateAppManifest(path, latest); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("fallback")) || bytes.Contains(raw, []byte("example.com")) {
		t.Fatalf("manifest leaked an external repo: %s", raw)
	}
	var doc appUpdateFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Latest.Code != 177 || doc.Latest.Asset != "Nova-0.7.64.apk" || doc.Latest.SHA256 != "d" {
		t.Fatalf("latest not updated: %+v", doc.Latest)
	}
	var force map[string]any
	if err := json.Unmarshal(doc.Force, &force); err != nil {
		t.Fatal(err)
	}
	if force["belowCode"] != float64(29) || force["message"] != "旧" {
		t.Fatalf("force not preserved: %v", force)
	}
}

func TestHandleAppReleaseValidation(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "update"), 0o755); err != nil {
		t.Fatal(err)
	}
	update := filepath.Join(dir, "update", "update.json")
	if err := os.WriteFile(update, []byte(`{"latest":{"code":0,"name":"","url":"","notes":"","asset":"","size":0,"sha256":""}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &apiHandler{dataDir: dir}
	apk := "PK\x03\x04" + strings.Repeat("x", 512)

	do := func(version, code, notes, body string) int {
		req := httptest.NewRequest("POST", "/v1/app-release", strings.NewReader(body))
		req.Header.Set("X-Version", version)
		req.Header.Set("X-Code", code)
		req.Header.Set("X-Notes", base64.StdEncoding.EncodeToString([]byte(notes)))
		w := httptest.NewRecorder()
		h.handleAppRelease(w, req)
		return w.Code
	}

	if code := do("0.7.64", "177", "1.新增", apk); code != 200 {
		t.Fatalf("valid APK got %d, want 200", code)
	}
	for _, tc := range []struct {
		name, version, code, notes, body string
	}{
		{"bad version", "../evil", "177", "x", apk},
		{"bad code", "0.7.64", "abc", "x", apk},
		{"empty notes", "0.7.64", "177", "   ", apk},
		{"not zip", "0.7.64", "177", "x", "MZ\x90\x00" + strings.Repeat("y", 512)},
	} {
		if code := do(tc.version, tc.code, tc.notes, tc.body); code != 400 {
			t.Errorf("%s got %d, want 400", tc.name, code)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, "dl", "Nova-0.7.64.apk")); err != nil {
		t.Fatalf("APK not stored: %v", err)
	}
}

// TestHandleAppReleaseViaAuth exercises the full token-mode path, proving an
// APK larger than maxAPIBody streams through the upload branch instead of
// being rejected by the 1024-byte JSON body limit.
func TestHandleAppReleaseViaAuth(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "update"), 0o755); err != nil {
		t.Fatal(err)
	}
	update := filepath.Join(dir, "update", "update.json")
	if err := os.WriteFile(update, []byte(`{"latest":{"code":0,"name":"","url":"","notes":"","asset":"","size":0,"sha256":""}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("t", 32)
	h := &apiHandler{
		controller: &apiTestController{ops: make(map[[2]string]Operation)},
		token:      []byte(token),
		nonces:     newNonceStore(),
		dataDir:    dir,
	}
	apk := []byte("PK\x03\x04" + strings.Repeat("x", 2048))
	sum := sha256.Sum256(apk)
	bodyHash := hex.EncodeToString(sum[:])
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := "abcdefgh12345678"
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte("POST\n/v1/app-release\n" + ts + "\n" + nonce + "\n" + bodyHash))
	sig := hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest("POST", "/v1/app-release", bytes.NewReader(apk))
	req.Header.Set("X-Ops-Timestamp", ts)
	req.Header.Set("X-Ops-Nonce", nonce)
	req.Header.Set("X-Ops-Signature", sig)
	req.Header.Set("X-Ops-Content-SHA256", bodyHash)
	req.Header.Set("X-Version", "0.7.64")
	req.Header.Set("X-Code", "177")
	req.Header.Set("X-Notes", base64.StdEncoding.EncodeToString([]byte("1.新增")))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("got %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "dl", "Nova-0.7.64.apk")); err != nil {
		t.Fatalf("APK not stored: %v", err)
	}
}
