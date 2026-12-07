package release

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"debug/pe"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// GenerateKeys creates a new private directory containing a developer signing
// key (PKCS#8 PEM) and the corresponding deployment trust anchor (PKIX PEM).
func GenerateKeys(dir string) error {
	if dir == "" {
		return errors.New("empty key directory")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	secret, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	public, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := checkLocalPath(abs); err != nil {
		return err
	}
	if err := mkdirPrivate(abs); err != nil {
		return err
	}
	if err = checkPrivateDir(abs); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(abs, "private.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), 0600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(abs, "public.pem"), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600)
}

// Sign creates publishedDir/version as an immutable directory containing the
// fixed executable, manifest and detached signature. All paths are local CLI inputs.
func Sign(privateKeyFile, publishedDir, version, input string) error {
	dir, err := releaseDir(publishedDir, version)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("release already exists: %s", dir)
	}
	der, err := readPEM(privateKeyFile, "PRIVATE KEY")
	if err != nil {
		return err
	}
	value, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return err
	}
	key, ok := value.(ed25519.PrivateKey)
	if !ok {
		return errors.New("expected Ed25519 private key")
	}
	f, err := openRegular(input)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() <= 0 || info.Size() > maxExecutable {
		return errors.New("invalid release executable size")
	}
	root := filepath.Dir(dir)
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(root, ".sign-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	digest, err := writeArtifact(tmp, f, info.Size(), "")
	if err != nil {
		return err
	}
	// Inspect the exact copy being signed, even if the build output changed.
	image, err := pe.Open(filepath.Join(tmp, executableName))
	if err != nil {
		return fmt.Errorf("expected Windows PE executable: %w", err)
	}
	_, pe64 := image.OptionalHeader.(*pe.OptionalHeader64)
	image.Close()
	if !pe64 || image.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || image.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 || image.Characteristics&pe.IMAGE_FILE_DLL != 0 {
		return errors.New("expected Windows/amd64 executable")
	}
	m := manifest{Version: version, OS: "windows", Arch: "amd64", Size: info.Size(), SHA256: digest}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err = writeMetadata(tmp, raw, ed25519.Sign(key, raw)); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}
