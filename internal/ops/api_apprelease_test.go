package ops

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateAppManifestPreservesForce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "update", "update.json")
	orig := `{
  "latest": {"code":176,"name":"0.7.63","url":"u","fallback":"f","notes":"n","asset":"a","size":1,"sha256":"s"},
  "force": {"belowCode":29,"message":"旧"}
}`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	latest := appUpdateLatest{Code: 177, Name: "0.7.64", URL: "u2", Fallback: "f2", Notes: "新", Asset: "Nova-0.7.64.apk", Size: 2, SHA256: "d"}
	if err := updateAppManifest(path, latest); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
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
	if err := os.WriteFile(update, []byte(`{"latest":{"code":0,"name":"","url":"","fallback":"","notes":"","asset":"","size":0,"sha256":""}}`), 0o644); err != nil {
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
