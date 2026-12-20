// Package vwbundle validates and publishes the original Folia visualizer-web static
// site (plus Nova's pack manifest and split packs) into <dataDir>/visualizer-web.
package vwbundle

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

	"ammusic/internal/mvbundle"
)

const (
	// MaxUpload bounds the zipped visualizer-web bundle.
	MaxUpload = 32 << 20
	// MaxUncompressed bounds the total extracted size (zip-bomb guard).
	MaxUncompressed = 256 << 20
	// MaxFiles bounds the number of files inside one bundle.
	MaxFiles = 3000
	// MaxFileSize bounds a single file inside the bundle.
	MaxFileSize = 64 << 20
)

type Pack struct {
	ID          string   `json:"id"`
	PackID      string   `json:"packId"`
	URL         string   `json:"url"`
	Size        int64    `json:"size"`
	SHA256      string   `json:"sha256"`
	FileCount   int      `json:"fileCount"`
	Files       []string `json:"files"`
	Label       string   `json:"label"`
	LabelZh     string   `json:"labelZh"`
	Group       string   `json:"group"`
	GroupZh     string   `json:"groupZh"`
	Order       int      `json:"order"`
	Preview     string   `json:"preview"`
	Description string   `json:"description"`
}

type Manifest struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
	Base     Pack   `json:"base"`
	Modes    []Pack `json:"modes"`
}

type Result struct {
	Version           string `json:"version"`
	Revision          string `json:"revision"`
	ModeCount         int    `json:"modeCount"`
	Files             int    `json:"files"`
	Bytes             int    `json:"bytes"`
	UncompressedBytes int64  `json:"uncompressedBytes"`
	SHA256            string `json:"sha256"`
	PreviousBackedUp  bool   `json:"previousBackedUp"`
}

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
	return http.StatusInternalServerError, "cannot publish visualizer-web bundle"
}

// Publish validates body as a visualizer-web bundle, extracts it into a staging directory
// and atomically swaps it into <dataDir>/visualizer-web. The previous bundle is kept at
// <dataDir>/visualizer-web.prev.
func Publish(dataDir string, body []byte) (*Result, error) {
	if dataDir == "" {
		return nil, fail(http.StatusServiceUnavailable, "visualizer-web directory is not configured")
	}
	if len(body) == 0 {
		return nil, fail(http.StatusBadRequest, "empty visualizer-web bundle")
	}
	if len(body) > MaxUpload {
		return nil, fail(http.StatusRequestEntityTooLarge, "visualizer-web bundle exceeds 32 MB")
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
		return nil, fail(http.StatusInternalServerError, "cannot prepare visualizer-web directory")
	}
	staging, err := os.MkdirTemp(dataDir, ".visualizer-web-staging-*")
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "cannot create staging directory")
	}
	defer func() {
		if staging != "" {
			_ = os.RemoveAll(staging)
		}
	}()

	seen := make(map[string]bool, len(reader.File))
	var totalUncompressed int64
	fileCount := 0

	for _, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 || !f.Mode().IsRegular() {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle contains non-regular file: "+f.Name)
		}
		name, ok := mvbundle.CleanPath(f.Name)
		if !ok {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle contains an unsafe path: "+f.Name)
		}
		if seen[name] {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle contains duplicate path: "+name)
		}
		seen[name] = true
		fileCount++
		if fileCount > MaxFiles {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle contains too many files")
		}
		if f.UncompressedSize64 > MaxFileSize {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle file is too large: "+name)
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
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle file is too large: "+name)
		}
		totalUncompressed += int64(len(data))
		if totalUncompressed > MaxUncompressed {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle expands beyond 256 MB")
		}
		target := filepath.Join(staging, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, fail(http.StatusInternalServerError, "cannot create bundle directory")
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return nil, fail(http.StatusInternalServerError, "cannot store bundle file")
		}
	}

	for _, required := range []string{"index.html", "coomi-bridge.js", "nova/manifest.json"} {
		if !seen[required] {
			return nil, fail(http.StatusBadRequest, "visualizer-web bundle is missing "+required)
		}
	}

	manifestRaw, err := os.ReadFile(filepath.Join(staging, "nova", "manifest.json"))
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "cannot read bundle manifest")
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fail(http.StatusBadRequest, "nova/manifest.json is not valid JSON")
	}
	if manifest.Name != "folia-visualizer-web" || manifest.Version == "" || manifest.Revision == "" {
		return nil, fail(http.StatusBadRequest, "nova/manifest.json is missing name/version/revision")
	}
	if err := validatePack(staging, "base", manifest.Base); err != nil {
		return nil, err
	}
	if len(manifest.Modes) == 0 {
		return nil, fail(http.StatusBadRequest, "nova/manifest.json has no modes")
	}
	modeIDs := make(map[string]bool, len(manifest.Modes))
	for _, mode := range manifest.Modes {
		if mode.ID == "" || mode.LabelZh == "" || modeIDs[mode.ID] {
			return nil, fail(http.StatusBadRequest, "nova/manifest.json contains an invalid or duplicate mode id")
		}
		modeIDs[mode.ID] = true
		if err := validatePack(staging, "mode-"+mode.ID, mode); err != nil {
			return nil, err
		}
	}

	dir := filepath.Join(dataDir, "visualizer-web")
	backup := filepath.Join(dataDir, "visualizer-web.prev")
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, backup); err != nil {
			return nil, fail(http.StatusInternalServerError, "cannot rotate previous visualizer-web bundle")
		}
		hadOld = true
	}
	if err := os.Rename(staging, dir); err != nil {
		if hadOld {
			_ = os.Rename(backup, dir)
		}
		return nil, fail(http.StatusInternalServerError, "cannot publish visualizer-web bundle")
	}
	staging = ""

	return &Result{
		Version:           manifest.Version,
		Revision:          manifest.Revision,
		ModeCount:         len(manifest.Modes),
		Files:             fileCount,
		Bytes:             len(body),
		UncompressedBytes: totalUncompressed,
		SHA256:            zipDigest,
		PreviousBackedUp:  hadOld,
	}, nil
}

func validatePack(staging, label string, pack Pack) error {
	if pack.ID == "" || pack.Size <= 0 || len(pack.SHA256) != 64 || !isLowerHex64(pack.SHA256) || len(pack.Files) == 0 {
		return fail(http.StatusBadRequest, "nova/manifest.json contains an invalid "+label+" pack")
	}
	urlPath := strings.TrimSpace(pack.URL)
	if urlPath == "" {
		return fail(http.StatusBadRequest, "nova/manifest.json "+label+" pack is missing url")
	}
	if idx := strings.IndexAny(urlPath, "?#"); idx >= 0 {
		urlPath = urlPath[:idx]
	}
	name := path.Base(urlPath)
	rel, ok := mvbundle.CleanPath("nova/packs/" + name)
	if !ok || !strings.HasPrefix(rel, "nova/packs/") || !strings.HasSuffix(name, ".zip") {
		return fail(http.StatusBadRequest, "nova/manifest.json "+label+" pack has an invalid url")
	}
	data, err := os.ReadFile(filepath.Join(staging, filepath.FromSlash(rel)))
	if err != nil {
		return fail(http.StatusBadRequest, "visualizer-web bundle is missing "+label+" pack "+rel)
	}
	if int64(len(data)) != pack.Size {
		return fail(http.StatusBadRequest, label+" pack size does not match manifest")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != pack.SHA256 {
		return fail(http.StatusBadRequest, label+" pack sha256 does not match manifest")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fail(http.StatusBadRequest, label+" pack is not a valid zip archive")
	}
	if len(zr.File) != len(pack.Files) {
		return fail(http.StatusBadRequest, label+" pack file list does not match manifest")
	}
	want := make(map[string]bool, len(pack.Files))
	for _, f := range pack.Files {
		clean, ok := mvbundle.CleanPath(f)
		if !ok || clean != f {
			return fail(http.StatusBadRequest, label+" pack contains an unsafe file path")
		}
		want[clean] = true
	}
	for _, f := range zr.File {
		clean, ok := mvbundle.CleanPath(f.Name)
		if !ok || !want[clean] {
			return fail(http.StatusBadRequest, label+" pack contains an unexpected file")
		}
		delete(want, clean)
	}
	if len(want) != 0 {
		return fail(http.StatusBadRequest, label+" pack is missing files listed in manifest")
	}
	return nil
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
