//go:build windows && amd64

package launchertest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"ammusic/internal/release"
)

func buildArtifact(t *testing.T, repo, dir, version string) string {
	t.Helper()
	path := filepath.Join(dir, "ammusic.exe")
	goExe := filepath.Join(runtime.GOROOT(), "bin", "go.exe")
	cmd := exec.CommandContext(t.Context(), goExe, "build", "-mod=readonly", "-buildvcs=false", "-ldflags", "-X main.version="+version, "-o", path, "./cmd/ammusic")
	cmd.Dir = repo
	cmd.Env = append(cmd.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=", "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", version, err, output)
	}
	return path
}

func writeFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

type testPKI struct {
	roots                     *x509.CertPool
	server, client            tls.Certificate
	caFile, certFile, keyFile string
}

func newPKI(t *testing.T, dir string) testPKI {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey := key()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	certPEM := func(template *x509.Certificate, pub *ecdsa.PublicKey) []byte {
		der, err := x509.CreateCertificate(rand.Reader, template, ca, pub, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	caPEM := certPEM(ca, &caKey.PublicKey)
	p := testPKI{roots: x509.NewCertPool(), caFile: writeFile(t, dir, "ca.pem", caPEM)}
	if !p.roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("parse generated CA")
	}
	for i, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
		leafKey := key()
		cert := certPEM(&x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}, &leafKey.PublicKey)
		der, err := x509.MarshalECPrivateKey(leafKey)
		if err != nil {
			t.Fatal(err)
		}
		priv := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
		pair, err := tls.X509KeyPair(cert, priv)
		if err != nil {
			t.Fatal(err)
		}
		if usage == x509.ExtKeyUsageServerAuth {
			p.server = pair
			p.certFile = writeFile(t, dir, "server.pem", cert)
			p.keyFile = writeFile(t, dir, "server-key.pem", priv)
		} else {
			p.client = pair
		}
	}
	return p
}

// Stage with the real downloader in this serial test process. Windows uses OS
// trust for an unmodified executable. The launcher subsequently re-verifies the
// cached artifact with the real deploy endpoint after the HTTPS server closes.
func stageReleases(t *testing.T, install, artifact string, p testPKI, versions ...string) (string, string) {
	t.Helper()
	keys := filepath.Join(t.TempDir(), "keys")
	if err := release.GenerateKeys(keys); err != nil {
		t.Fatal(err)
	}
	published := t.TempDir()
	for _, version := range versions {
		if err := release.Sign(filepath.Join(keys, "private.pem"), published, version, artifact); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewUnstartedServer(http.FileServer(http.Dir(published)))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{p.server}}
	server.StartTLS()
	defer server.Close()
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: p.roots}}
	previous := http.DefaultTransport
	http.DefaultTransport = transport
	defer func() { http.DefaultTransport = previous; transport.CloseIdleConnections() }()
	// Only the public release key is copied into the installation.
	pub, err := os.ReadFile(filepath.Join(keys, "public.pem"))
	if err != nil {
		t.Fatal(err)
	}
	publicKey := writeFile(t, install, "release-public.pem", pub)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, version := range versions {
		if _, err := release.Stage(ctx, server.URL, publicKey, filepath.Join(install, ".ammusic", "versions"), version); err != nil {
			t.Fatalf("stage %s from loopback HTTPS: %v", version, err)
		}
	}
	return server.URL, publicKey
}
