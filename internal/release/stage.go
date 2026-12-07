package release

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var basePath = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)*/?$`)

func releaseBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#%\\") || !basePath.MatchString(u.Path) {
		return "", errors.New("expected a configured HTTPS release base URL")
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return "", errors.New("invalid release base path")
		}
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}

func fetch(ctx context.Context, client *http.Client, url string, limit int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
		resp.Body.Close()
		return nil, fmt.Errorf("unexpected release response (HTTP %d, length %d)", resp.StatusCode, resp.ContentLength)
	}
	return resp.Body, nil
}

func fetchSmall(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	body, err := fetch(ctx, client, url, limit)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return readBounded(body, limit)
}

// Stage uses the operator-configured HTTPS releaseURL and a local trust anchor.
// A complete existing version is verified again before it can be reused.
func Stage(ctx context.Context, releaseURL, publicKeyFile, versionsDir, version string) (string, error) {
	return stage(ctx, http.DefaultTransport, releaseURL, publicKeyFile, versionsDir, version)
}

func stage(ctx context.Context, transport http.RoundTripper, releaseURL, publicKeyFile, versionsDir, version string) (string, error) {
	base, err := releaseBase(releaseURL)
	if err != nil {
		return "", err
	}
	dir, err := releaseDir(versionsDir, version)
	if err != nil {
		return "", err
	}
	key, err := publicKey(publicKeyFile)
	if err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	root := filepath.Dir(dir)
	if err = ensurePrivateRoot(root); err != nil {
		return "", err
	}
	// Only an absent version directory is a cache miss. Incomplete or corrupt
	// staged releases fail closed, including a release selected for rollback.
	if _, err = os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return "", err
		}
		return verifyDirectory(key, dir, version)
	}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	prefix := base + "/" + version + "/"
	raw, err := fetchSmall(ctx, client, prefix+manifestName, maxManifest)
	if err != nil {
		return "", err
	}
	sig, err := fetchSmall(ctx, client, prefix+signatureName, ed25519.SignatureSize)
	if err != nil {
		return "", err
	}
	m, err := authenticate(raw, sig, key, version)
	if err != nil {
		return "", err
	}
	body, err := fetch(ctx, client, prefix+executableName, m.Size)
	if err != nil {
		return "", err
	}
	defer body.Close()
	tmp, err := os.MkdirTemp(root, ".stage-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err = checkPrivateDir(tmp); err != nil {
		return "", err
	}
	if _, err = writeArtifact(tmp, body, m.Size, m.SHA256); err != nil {
		return "", err
	}
	if err = writeMetadata(tmp, raw, sig); err != nil {
		return "", err
	}
	if err = checkReleaseFiles(tmp); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = os.Rename(tmp, dir); err != nil {
		// Another installer may have published this immutable version first.
		if _, statErr := os.Lstat(dir); statErr == nil {
			return verifyDirectory(key, dir, version)
		}
		return "", err
	}
	return filepath.Join(dir, executableName), nil
}

func writeArtifact(dir string, body io.Reader, size int64, expected string) (string, error) {
	f, err := os.OpenFile(filepath.Join(dir, executableName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return "", err
	}
	digest, err := copyExecutable(f, body, size)
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if expected != "" && digest != expected {
		return "", errors.New("release executable SHA-256 mismatch")
	}
	return digest, nil
}

func writeMetadata(dir string, raw, sig []byte) error {
	if err := os.WriteFile(filepath.Join(dir, manifestName), raw, 0600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, signatureName), sig, 0600)
}

// VerifyLocal verifies the signed metadata and executable using only local files.
func VerifyLocal(publicKeyFile, versionsDir, version string) (string, error) {
	dir, err := releaseDir(versionsDir, version)
	if err != nil {
		return "", err
	}
	if err = checkLocalPath(filepath.Dir(dir)); err != nil {
		return "", err
	}
	if err = checkPrivateDir(filepath.Dir(dir)); err != nil {
		return "", err
	}
	key, err := publicKey(publicKeyFile)
	if err != nil {
		return "", err
	}
	return verifyDirectory(key, dir, version)
}

func verifyDirectory(key ed25519.PublicKey, dir, version string) (string, error) {
	if err := checkPrivateDir(dir); err != nil {
		return "", err
	}
	if err := checkReleaseFiles(dir); err != nil {
		return "", err
	}
	raw, err := readFile(filepath.Join(dir, manifestName), maxManifest)
	if err != nil {
		return "", err
	}
	sig, err := readFile(filepath.Join(dir, signatureName), ed25519.SignatureSize)
	if err != nil {
		return "", err
	}
	m, err := authenticate(raw, sig, key, version)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, executableName)
	f, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	digest, err := copyExecutable(io.Discard, f, m.Size)
	if err != nil {
		return "", err
	}
	if digest != m.SHA256 {
		return "", errors.New("staged executable SHA-256 mismatch")
	}
	return path, nil
}

func ensurePrivateRoot(root string) error {
	if err := checkLocalPath(root); err != nil {
		return err
	}
	if err := checkPrivateDir(root); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(root), 0700); err != nil {
		return err
	}
	if err := mkdirPrivate(root); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkPrivateDir(root)
}

func checkReleaseFiles(dir string) error {
	for _, name := range []string{manifestName, signatureName, executableName} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected regular release file: %s", path)
		}
		if err := checkPermissions(path, info); err != nil {
			return err
		}
	}
	return nil
}

func checkPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("expected private directory: %s", path)
	}
	return checkPermissions(path, info)
}
