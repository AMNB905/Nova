// Package mvbundle validates and publishes a Lyric MV static bundle (zip) into
// <dataDir>/mv, keeping the previous version at <dataDir>/mv.prev.
package mvbundle

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	// MaxUpload bounds the zipped Lyric MV static bundle.
	MaxUpload = 16 << 20
	// MaxUncompressed bounds the total extracted size (zip-bomb guard).
	MaxUncompressed = 64 << 20
	// MaxFiles bounds the number of files inside one bundle.
	MaxFiles = 500
	// MaxFileSize bounds a single file inside the bundle.
	MaxFileSize = 32 << 20
)

type Manifest struct {
	Name        string           `json:"name"`
	Version     string           `json:"version"`
	EffectCount int              `json:"effectCount"`
	TotalBytes  int64            `json:"totalBytes"`
	Effects     []ManifestEffect `json:"effects"`
}

type ManifestEffect struct {
	ID     string `json:"id"`
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Result describes a successful publish.
type Result struct {
	Version           string `json:"version"`
	EffectCount       int    `json:"effectCount"`
	Files             int    `json:"files"`
	Bytes             int    `json:"bytes"`
	UncompressedBytes int64  `json:"uncompressedBytes"`
	SHA256            string `json:"sha256"`
	PreviousBackedUp  bool   `json:"previousBackedUp"`
}

// Error carries an HTTP status code for validation/IO failures.
type Error struct {
	Code    int
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(code int, message string) error { return &Error{Code: code, Message: message} }

// Status maps an error returned by Publish to an HTTP status and message.
func Status(err error) (int, string) {
	var e *Error
	if errors.As(err, &e) {
		return e.Code, e.Message
	}
	return http.StatusInternalServerError, "cannot publish mv bundle"
}

// Publish validates body as a Lyric MV bundle, extracts it into a staging directory and
// atomically swaps it into <dataDir>/mv. The previous bundle is kept at <dataDir>/mv.prev.
func Publish(dataDir string, body []byte) (*Result, error) {
	if dataDir == "" {
		return nil, fail(http.StatusServiceUnavailable, "mv directory is not configured")
	}
	if len(body) == 0 {
		return nil, fail(http.StatusBadRequest, "empty mv bundle")
	}
	if len(body) > MaxUpload {
		return nil, fail(http.StatusRequestEntityTooLarge, "mv bundle exceeds 16 MB")
	}
	digest := sha256.Sum256(body)
	zipDigest := hex.EncodeToString(digest[:])

	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, fail(http.StatusBadRequest, "body is not a valid zip archive")
	}
	if len(reader.File) == 0 {
		return nil, fail(http.StatusBadRequest, "zip archive is empty")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fail(http.StatusInternalServerError, "cannot prepare mv directory")
	}
	staging, err := os.MkdirTemp(dataDir, ".mv-staging-*")
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "cannot create staging directory")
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
			return nil, fail(http.StatusBadRequest, "mv bundle contains non-regular file: "+f.Name)
		}
		name, ok := CleanPath(f.Name)
		if !ok {
			return nil, fail(http.StatusBadRequest, "mv bundle contains an unsafe path: "+f.Name)
		}
		if seen[name] {
			return nil, fail(http.StatusBadRequest, "mv bundle contains duplicate path: "+name)
		}
		seen[name] = true
		fileCount++
		if fileCount > MaxFiles {
			return nil, fail(http.StatusBadRequest, "mv bundle contains too many files")
		}
		if f.UncompressedSize64 > MaxFileSize {
			return nil, fail(http.StatusBadRequest, "mv bundle file is too large: "+name)
		}

		rc, err := f.Open()
		if err != nil {
			return nil, fail(http.StatusBadRequest, "cannot open zip entry: "+name)
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, MaxFileSize+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, fail(http.StatusBadRequest, "cannot extract zip entry: "+name)
		}
		if int64(len(data)) > MaxFileSize {
			return nil, fail(http.StatusBadRequest, "mv bundle file is too large: "+name)
		}
		totalUncompressed += int64(len(data))
		if totalUncompressed > MaxUncompressed {
			return nil, fail(http.StatusBadRequest, "mv bundle expands beyond 64 MB")
		}
		target := filepath.Join(staging, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, fail(http.StatusInternalServerError, "cannot create bundle directory")
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return nil, fail(http.StatusInternalServerError, "cannot store bundle file")
		}
		sum := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(sum[:])
		sizes[name] = int64(len(data))
	}

	for _, required := range []string{"index.html", "player.html", "manifest.json"} {
		if !seen[required] {
			return nil, fail(http.StatusBadRequest, "mv bundle is missing "+required)
		}
	}

	manifestRaw, err := os.ReadFile(filepath.Join(staging, "manifest.json"))
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "cannot read bundle manifest")
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fail(http.StatusBadRequest, "manifest.json is not valid JSON")
	}
	if manifest.Name != "lyric-mv" || manifest.Version == "" || len(manifest.Effects) == 0 {
		return nil, fail(http.StatusBadRequest, "manifest.json is missing name/version/effects")
	}
	if manifest.EffectCount != 0 && manifest.EffectCount != len(manifest.Effects) {
		return nil, fail(http.StatusBadRequest, "manifest.json effectCount does not match effects")
	}
	manifestIDs := make(map[string]bool, len(manifest.Effects))
	var totalEffectBytes int64
	for _, effect := range manifest.Effects {
		if effect.ID == "" || manifestIDs[effect.ID] {
			return nil, fail(http.StatusBadRequest, "manifest.json contains an invalid or duplicate effect id")
		}
		manifestIDs[effect.ID] = true
		file, ok := CleanPath(effect.File)
		if !ok || !strings.HasPrefix(file, "effects/") || !strings.HasSuffix(file, ".js") {
			return nil, fail(http.StatusBadRequest, "manifest.json contains an invalid effect file path")
		}
		if len(effect.SHA256) != 64 || !isLowerHex64(effect.SHA256) {
			return nil, fail(http.StatusBadRequest, "manifest.json contains an invalid sha256 for "+effect.ID)
		}
		actualHash, present := hashes[file]
		if !present {
			return nil, fail(http.StatusBadRequest, "mv bundle is missing effect file "+file)
		}
		if !strings.EqualFold(actualHash, effect.SHA256) {
			return nil, fail(http.StatusBadRequest, "effect "+effect.ID+" sha256 does not match manifest.json")
		}
		if effect.Size > 0 && sizes[file] != effect.Size {
			return nil, fail(http.StatusBadRequest, "effect "+effect.ID+" size does not match manifest.json")
		}
		totalEffectBytes += sizes[file]
	}
	if manifest.TotalBytes > 0 && manifest.TotalBytes != totalEffectBytes {
		return nil, fail(http.StatusBadRequest, "manifest.json totalBytes does not match effect files")
	}

	dir := filepath.Join(dataDir, "mv")
	backup := filepath.Join(dataDir, "mv.prev")
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, backup); err != nil {
			return nil, fail(http.StatusInternalServerError, "cannot rotate previous mv bundle")
		}
		hadOld = true
	}
	if err := os.Rename(staging, dir); err != nil {
		if hadOld {
			_ = os.Rename(backup, dir)
		}
		return nil, fail(http.StatusInternalServerError, "cannot publish mv bundle")
	}
	staging = ""

	return &Result{
		Version:           manifest.Version,
		EffectCount:       len(manifest.Effects),
		Files:             fileCount,
		Bytes:             len(body),
		UncompressedBytes: totalUncompressed,
		SHA256:            zipDigest,
		PreviousBackedUp:  hadOld,
	}, nil
}

// CleanPath normalizes an archive entry name (stripping leading "./") and rejects
// absolute paths, traversal segments, Windows separators/drive letters and hidden files.
func CleanPath(raw string) (string, bool) {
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

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
