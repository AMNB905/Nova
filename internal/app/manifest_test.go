package app

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeManifestStripsExternalRepo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "update.json")
	raw := `{
  "latest": {
    "code": 235,
    "name": "0.8.22",
    "url": "https://github.com/example/repo/releases/download/v0.8.22/Nova-0.8.22.apk",
    "fallback": "https://github.com/example/repo",
    "notes": "n",
    "asset": "Nova-0.8.22.apk",
    "size": 1,
    "sha256": "s"
  },
  "force": {"belowCode": 29, "message": "旧"}
}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	serveManifest(w, httptest.NewRequest("GET", "/update.json", nil), path)
	body := w.Body.String()
	if strings.Contains(body, "fallback") || strings.Contains(body, "github.com") {
		t.Fatalf("manifest leaked an external repo: %s", body)
	}
	var doc struct {
		Latest struct {
			URL string `json:"url"`
		} `json:"latest"`
		Force map[string]any `json:"force"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Latest.URL != "https://music.xiaorou.top/dl/Nova-0.8.22.apk" {
		t.Fatalf("url not rewritten: %q", doc.Latest.URL)
	}
	if doc.Force["belowCode"] != float64(29) {
		t.Fatalf("force lost: %v", doc.Force)
	}
}
