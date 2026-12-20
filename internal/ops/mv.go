package ops

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	// maxMVUpload bounds the zipped Lyric MV static bundle uploaded to /v1/mv-bundle.
	maxMVUpload = 16 << 20
	// maxMVUncompressed bounds the total extracted size (zip-bomb guard).
	maxMVUncompressed = 64 << 20
	// maxMVFiles bounds the number of files inside one bundle.
	maxMVFiles = 500
	// maxMVFileSize bounds a single file inside the bundle.
	maxMVFileSize = 32 << 20
)

type mvManifest struct {
	Name        string             `json:"name"`
	Version     string             `json:"version"`
	EffectCount int                `json:"effectCount"`
	TotalBytes  int64              `json:"totalBytes"`
	Effects     []mvManifestEffect `json:"effects"`
}

type mvManifestEffect struct {
	ID     string `json:"id"`
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// handleMVBundle receives a zip produced by lyric-mv `npm run pack:cloud`, validates every
// file and manifest hash, extracts it into a staging directory and atomically swaps it into
// DataDir/mv (keeping the previous version at DataDir/mv.prev for manual rollback).
func (h *apiHandler) handleMVBundle(w http.ResponseWriter, r *http.Request) {
	if !apiMethod(w, r, http.MethodPost) {
		return
	}
	if h.dataDir == "" {
		apiError(w, http.StatusServiceUnavailable, "mv directory is not configured")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/zip" && mediaType != "application/x-zip-compressed" && mediaType != "application/octet-stream") {
		apiError(w, http.StatusUnsupportedMediaType, "expected application/zip body")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMVUpload+1))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			apiError(w, http.StatusRequestEntityTooLarge, "mv bundle exceeds 16 MB")
		} else {
			apiError(w, http.StatusBadRequest, "could not read mv bundle")
		}
		return
	}
	if len(body) == 0 {
		apiError(w, http.StatusBadRequest, "empty mv bundle")
		return
	}
	if len(body) > maxMVUpload {
		apiError(w, http.StatusRequestEntityTooLarge, "mv bundle exceeds 16 MB")
		return
	}
	digest := sha256.Sum256(body)
	zipDigest := hex.EncodeToString(digest[:])

	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		apiError(w, http.StatusBadRequest, "body is not a valid zip archive")
		return
	}
	if len(reader.File) == 0 {
		apiError(w, http.StatusBadRequest, "zip archive is empty")
		return
	}

	if err := os.MkdirAll(h.dataDir, 0o755); err != nil {
		apiError(w, http.StatusInternalServerError, "cannot prepare mv directory")
		return
	}
	staging, err := os.MkdirTemp(h.dataDir, ".mv-staging-*")
	if err != nil {
		apiError(w, http.StatusInternalServerError, "cannot create staging directory")
		return
	}
	defer func() {
		if staging != "" {
			_ = os.RemoveAll(staging)
		}
	}()

	seen := make(map[string]bool, len(reader.File))
	hashes := make(map[string]string, len(reader.File))
	sizes := make(map[string]int64, len(reader.File))
	var totalUncompressed int64
	fileCount := 0

	for _, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 || !f.Mode().IsRegular() {
			apiError(w, http.StatusBadRequest, "mv bundle contains non-regular file: "+f.Name)
			return
		}
		name, ok := cleanMVZipName(f.Name)
		if !ok {
			apiError(w, http.StatusBadRequest, "mv bundle contains an unsafe path: "+f.Name)
			return
		}
		if seen[name] {
			apiError(w, http.StatusBadRequest, "mv bundle contains duplicate path: "+name)
			return
		}
		seen[name] = true
		fileCount++
		if fileCount > maxMVFiles {
			apiError(w, http.StatusBadRequest, "mv bundle contains too many files")
			return
		}
		if f.UncompressedSize64 > maxMVFileSize {
			apiError(w, http.StatusBadRequest, "mv bundle file is too large: "+name)
			return
		}

		rc, err := f.Open()
		if err != nil {
			apiError(w, http.StatusBadRequest, "cannot open zip entry: "+name)
			return
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, maxMVFileSize+1))
		_ = rc.Close()
		if readErr != nil {
			apiError(w, http.StatusBadRequest, "cannot extract zip entry: "+name)
			return
		}
		if int64(len(data)) > maxMVFileSize {
			apiError(w, http.StatusBadRequest, "mv bundle file is too large: "+name)
			return
		}
		totalUncompressed += int64(len(data))
		if totalUncompressed > maxMVUncompressed {
			apiError(w, http.StatusBadRequest, "mv bundle expands beyond 64 MB")
			return
		}
		target := filepath.Join(staging, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			apiError(w, http.StatusInternalServerError, "cannot create bundle directory")
			return
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			apiError(w, http.StatusInternalServerError, "cannot store bundle file")
			return
		}
		sum := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(sum[:])
		sizes[name] = int64(len(data))
	}

	for _, required := range []string{"index.html", "player.html", "manifest.json"} {
		if !seen[required] {
			apiError(w, http.StatusBadRequest, "mv bundle is missing "+required)
			return
		}
	}

	manifestRaw, err := os.ReadFile(filepath.Join(staging, "manifest.json"))
	if err != nil {
		apiError(w, http.StatusInternalServerError, "cannot read bundle manifest")
		return
	}
	var manifest mvManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		apiError(w, http.StatusBadRequest, "manifest.json is not valid JSON")
		return
	}
	if manifest.Name != "lyric-mv" || manifest.Version == "" || len(manifest.Effects) == 0 {
		apiError(w, http.StatusBadRequest, "manifest.json is missing name/version/effects")
		return
	}
	if manifest.EffectCount != 0 && manifest.EffectCount != len(manifest.Effects) {
		apiError(w, http.StatusBadRequest, "manifest.json effectCount does not match effects")
		return
	}
	manifestIDs := make(map[string]bool, len(manifest.Effects))
	var totalEffectBytes int64
	for _, effect := range manifest.Effects {
		if effect.ID == "" || manifestIDs[effect.ID] {
			apiError(w, http.StatusBadRequest, "manifest.json contains an invalid or duplicate effect id")
			return
		}
		manifestIDs[effect.ID] = true
		file, ok := cleanMVZipName(effect.File)
		if !ok || !strings.HasPrefix(file, "effects/") || !strings.HasSuffix(file, ".js") {
			apiError(w, http.StatusBadRequest, "manifest.json contains an invalid effect file path")
			return
		}
		if len(effect.SHA256) != 64 || !apiHex64.MatchString(strings.ToLower(effect.SHA256)) {
			apiError(w, http.StatusBadRequest, "manifest.json contains an invalid sha256 for "+effect.ID)
			return
		}
		actualHash, present := hashes[file]
		if !present {
			apiError(w, http.StatusBadRequest, "mv bundle is missing effect file "+file)
			return
		}
		if !strings.EqualFold(actualHash, effect.SHA256) {
			apiError(w, http.StatusBadRequest, "effect "+effect.ID+" sha256 does not match manifest.json")
			return
		}
		if effect.Size > 0 && sizes[file] != effect.Size {
			apiError(w, http.StatusBadRequest, "effect "+effect.ID+" size does not match manifest.json")
			return
		}
		totalEffectBytes += sizes[file]
	}
	if manifest.TotalBytes > 0 && manifest.TotalBytes != totalEffectBytes {
		apiError(w, http.StatusBadRequest, "manifest.json totalBytes does not match effect files")
		return
	}

	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()

	dir := filepath.Join(h.dataDir, "mv")
	backup := filepath.Join(h.dataDir, "mv.prev")
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, backup); err != nil {
			apiError(w, http.StatusInternalServerError, "cannot rotate previous mv bundle")
			return
		}
		hadOld = true
	}
	if err := os.Rename(staging, dir); err != nil {
		if hadOld {
			_ = os.Rename(backup, dir)
		}
		apiError(w, http.StatusInternalServerError, "cannot publish mv bundle")
		return
	}
	staging = ""

	apiJSON(w, http.StatusOK, map[string]any{
		"status":            "published",
		"version":           manifest.Version,
		"effectCount":       len(manifest.Effects),
		"files":             fileCount,
		"bytes":             len(body),
		"uncompressedBytes": totalUncompressed,
		"sha256":            zipDigest,
		"url":               appBaseURL + "/mv/",
		"playerUrl":         appBaseURL + "/mv/player.html",
		"manifestUrl":       appBaseURL + "/mv/manifest.json",
		"previousBackedUp":  hadOld,
	})
}

// cleanMVZipName normalizes an archive entry name (stripping leading "./") and rejects
// absolute paths, traversal segments, Windows separators/drive letters and hidden files.
func cleanMVZipName(raw string) (string, bool) {
	name := raw
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	if name == "" || name == "." || strings.ContainsAny(name, "\\:\x00") || strings.HasPrefix(name, "/") {
		return "", false
	}
	cleaned := path.Clean(name)
	if cleaned != name || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	for _, segment := range strings.Split(cleaned, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") || segment == "__MACOSX" {
			return "", false
		}
	}
	return cleaned, true
}
