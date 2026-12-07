// Package release verifies and stages signed ammusic Windows/amd64 releases.
package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	manifestName   = "manifest.json"
	signatureName  = "manifest.sig"
	executableName = "ammusic.exe"
	maxManifest    = 16 << 10
	maxExecutable  = 128 << 20
)

// Lowercase also gives every version a unique spelling on Windows.
var versionPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// ValidVersion reports whether version is a single portable release directory name.
func ValidVersion(version string) bool {
	if !versionPattern.MatchString(version) || strings.Contains(version, "..") {
		return false
	}
	stem, _, _ := strings.Cut(version, ".")
	switch stem {
	case "con", "prn", "aux", "nul":
		return false
	}
	return !(len(stem) == 4 && (stem[:3] == "com" || stem[:3] == "lpt") && stem[3] >= '1' && stem[3] <= '9')
}

type manifest struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

func authenticate(raw, signature []byte, key ed25519.PublicKey, version string) (manifest, error) {
	var m manifest
	if !ed25519.Verify(key, raw, signature) {
		return m, errors.New("release manifest signature verification failed")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, fmt.Errorf("release manifest: %w", err)
	}
	if d.Decode(new(any)) != io.EOF || m.Version != version || m.OS != "windows" || m.Arch != "amd64" || m.Size <= 0 || m.Size > maxExecutable {
		return m, errors.New("invalid release version, target, size or trailing manifest data")
	}
	if digest, err := hex.DecodeString(m.SHA256); err != nil || len(digest) != sha256.Size || strings.ToLower(m.SHA256) != m.SHA256 {
		return m, errors.New("invalid release SHA-256")
	}
	return m, nil
}

func readBounded(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err == nil && int64(len(b)) > max {
		err = errors.New("release file exceeds size limit")
	}
	return b, err
}

func openRegular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		f.Close()
		return nil, fmt.Errorf("file changed while opening %s", path)
	}
	return f, nil
}

func readFile(path string, max int64) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBounded(f, max)
}

func readPEM(path, label string) ([]byte, error) {
	b, err := readFile(path, 16<<10)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != label || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("expected PEM %s", label)
	}
	return block.Bytes, nil
}

func publicKey(path string) (ed25519.PublicKey, error) {
	der, err := readPEM(path, "PUBLIC KEY")
	if err != nil {
		return nil, err
	}
	value, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, err
	}
	key, ok := value.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("expected Ed25519 public key")
	}
	return key, nil
}

// copyExecutable writes at most size bytes, then probes for an overrun. It also
// detects a short body when the transport did not supply a Content-Length.
func copyExecutable(dst io.Writer, src io.Reader, size int64) (string, error) {
	h := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(dst, h), src, size); err != nil {
		return "", fmt.Errorf("release executable: %w", err)
	}
	if _, err := io.CopyN(io.Discard, src, 1); err != io.EOF {
		return "", errors.New("unexpected data or read error after declared executable size")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func releaseDir(root, version string) (string, error) {
	if !ValidVersion(version) || root == "" {
		return "", errors.New("invalid release version or empty versions directory")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(abs, version), nil
}
