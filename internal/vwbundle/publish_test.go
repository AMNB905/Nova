package vwbundle

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func makeBundle(t *testing.T, corruptModePack bool) []byte {
	t.Helper()
	baseFiles := map[string]string{"index.html": "<html>ok</html>", "coomi-bridge.js": "// bridge", "assets/main-abc.js": "console.log(1)"}
	modeFiles := map[string]string{"assets/Visualizer-Classic.js": "export default 1"}
	baseZip := makeZip(t, baseFiles)
	modeZip := makeZip(t, modeFiles)
	storedMode := modeZip
	if corruptModePack {
		storedMode = []byte("not-a-zip")
	}
	sumBase := sha256.Sum256(baseZip)
	sumMode := sha256.Sum256(modeZip)
	manifest := Manifest{
		Name:     "folia-visualizer-web",
		Version:  "1.0.0",
		Revision: "r1",
		Base: Pack{
			ID: "base", URL: "https://music.xiaorou.top/visualizer-web/nova/packs/base-test.zip",
			Size: int64(len(baseZip)), SHA256: hex.EncodeToString(sumBase[:]),
			FileCount: len(baseFiles), Files: []string{"assets/main-abc.js", "coomi-bridge.js", "index.html"},
		},
		Modes: []Pack{{
			ID: "classic", PackID: "mode-classic", LabelZh: "Luminous",
			URL:  "https://music.xiaorou.top/visualizer-web/nova/packs/mode-classic-test.zip",
			Size: int64(len(modeZip)), SHA256: hex.EncodeToString(sumMode[:]),
			FileCount: len(modeFiles), Files: []string{"assets/Visualizer-Classic.js"},
		}},
	}
	raw, _ := json.Marshal(manifest)
	return makeZip(t, map[string]string{
		"index.html":                       "<html>visualizer</html>",
		"coomi-bridge.js":                  "// bridge",
		"assets/main-abc.js":               "console.log(1)",
		"assets/Visualizer-Classic.js":     "export default 1",
		"nova/manifest.json":               string(raw),
		"nova/packs/base-test.zip":         string(baseZip),
		"nova/packs/mode-classic-test.zip": string(storedMode),
	})
}

func TestPublishSwapsBundle(t *testing.T) {
	dir := t.TempDir()
	result, err := Publish(dir, makeBundle(t, false))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if result.ModeCount != 1 || result.Version != "1.0.0" || result.Revision != "r1" {
		t.Fatalf("unexpected result: %+v", result)
	}
	got, err := os.ReadFile(filepath.Join(dir, "visualizer-web", "nova", "manifest.json"))
	if err != nil || !bytes.Contains(got, []byte("folia-visualizer-web")) {
		t.Fatalf("published manifest missing: %v", err)
	}
}

func TestPublishRejectsInvalidBundles(t *testing.T) {
	dir := t.TempDir()
	_, err := Publish(dir, []byte("not zip"))
	if err == nil {
		t.Fatal("expected invalid zip to fail")
	}
	if code, _ := Status(err); code != http.StatusBadRequest {
		t.Fatalf("invalid zip code = %d; want 400", code)
	}
	_, err = Publish(dir, makeBundle(t, true))
	if err == nil {
		t.Fatal("expected bad pack to fail")
	}
	if code, _ := Status(err); code != http.StatusBadRequest {
		t.Fatalf("bad pack code = %d; want 400", code)
	}
}
