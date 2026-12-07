package ops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type apiTestCert struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
}

func issueAPICert(t *testing.T, parent *apiTestCert, usage x509.ExtKeyUsage) *apiTestCert {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "same name"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	if parent == nil {
		cert.IsCA = true
		cert.KeyUsage |= x509.KeyUsageCertSign
		parent = &apiTestCert{cert, key}
	} else {
		cert.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		if usage == x509.ExtKeyUsageServerAuth {
			cert.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, parent.cert, pub, parent.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &apiTestCert{leaf, key}
}

func apiTestConfig(t *testing.T, server, adminCA *apiTestCert) Config {
	t.Helper()
	dir := t.TempDir()
	writePEM := func(name, kind string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key, err := x509.MarshalPKCS8PrivateKey(server.key)
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		Address: "127.0.0.1:0", CertFile: writePEM("server.crt", "CERTIFICATE", server.cert.Raw),
		KeyFile: writePEM("server.key", "PRIVATE KEY", key), ClientCAFile: writePEM("admin.crt", "CERTIFICATE", adminCA.cert.Raw),
	}
}

type apiTestController struct {
	mu    sync.Mutex
	ops   map[[2]string]Operation
	calls int
}

func (c *apiTestController) status() any { return map[string]bool{"ready": true} }

func (c *apiTestController) lookup(actor, id string) (Operation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	op, ok := c.ops[[2]string{actor, id}]
	return op, ok
}

func (c *apiTestController) submit(actor, id, action, version string) (Operation, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	k := [2]string{actor, id}
	if op, ok := c.ops[k]; ok {
		if op.Action != action || op.Version != version {
			return Operation{}, 409, errors.New("conflict")
		}
		return op, 200, nil
	}
	op := Operation{ID: id, Action: action, Version: version, Status: "running"}
	c.ops[k] = op
	return op, 202, nil
}

func TestAPIHTTPS(t *testing.T) {
	serverCA := issueAPICert(t, nil, 0)
	adminCA := issueAPICert(t, nil, 0)
	server := issueAPICert(t, serverCA, x509.ExtKeyUsageServerAuth)
	cfg := apiTestConfig(t, server, adminCA)
	backend := &apiTestController{ops: make(map[[2]string]Operation)}
	srv, err := newAPIServer(t.Context(), cfg, backend)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		t.Fatal(err)
	}
	stop, done := serveAPI(t.Context(), srv, ln, true)
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	base := "https://" + ln.Addr().String()
	client := func(identity *apiTestCert, version uint16) *http.Client {
		roots := x509.NewCertPool()
		roots.AddCert(serverCA.cert)
		conf := &tls.Config{RootCAs: roots, MinVersion: version, MaxVersion: version}
		if identity != nil {
			// Send the supplied leaf even when its issuer falls outside the server's CA list.
			conf.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				return &tls.Certificate{Certificate: [][]byte{identity.cert.Raw}, PrivateKey: identity.key}, nil
			}
		}
		transport := &http.Transport{TLSClientConfig: conf}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport, Timeout: 3 * time.Second}
	}
	leaf := issueAPICert(t, adminCA, x509.ExtKeyUsageClientAuth)
	alice := client(leaf, tls.VersionTLS13)
	bob := client(issueAPICert(t, adminCA, x509.ExtKeyUsageClientAuth), tls.VersionTLS13)
	for _, tc := range []struct {
		name     string
		identity *apiTestCert
		version  uint16
	}{
		{"missing cert", nil, tls.VersionTLS13},
		{"CA trusted for server only", issueAPICert(t, serverCA, x509.ExtKeyUsageClientAuth), tls.VersionTLS13},
		{"wrong key usage", issueAPICert(t, adminCA, x509.ExtKeyUsageServerAuth), tls.VersionTLS13},
		{"old TLS", leaf, tls.VersionTLS12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest("GET", base+"/v1/status", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer admin")
			req.Header.Set("X-Forwarded-Client-Cert", "admin")
			if resp, err := client(tc.identity, tc.version).Do(req); err == nil {
				resp.Body.Close()
				t.Fatalf("expected TLS rejection, got %s", resp.Status)
			}
		})
	}

	request := func(t *testing.T, c *http.Client, method, path, body string, ids []string, media string, want int) ([]byte, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			req.Header.Add("Idempotency-Key", id)
		}
		req.Header.Set("X-Forwarded-Client-Cert", "shared")
		if media != "" {
			req.Header.Set("Content-Type", media)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: got %s, want %d; body %q", method, path, resp.Status, want, data)
		}
		return data, resp.Header
	}
	data, _ := request(t, alice, "GET", "/v1/status", "", nil, "", 200)
	var status map[string]bool
	if err := json.Unmarshal(data, &status); err != nil || !status["ready"] {
		t.Fatalf("invalid status: %s", data)
	}
	id := strings.Repeat("a", 60) + "-.Z9"
	ids := []string{id}
	path := "/v1/operations/" + id
	for _, test := range []struct{ action, body, id, version string }{
		{"deploy", `{"version":"v1.2.3"}`, id, "v1.2.3"}, {"restart", "", "restart-1", ""}, {"rollback", `{}`, "rollback-1", ""},
	} {
		data, _ := request(t, alice, "POST", "/v1/"+test.action, test.body, []string{test.id}, "application/json", 202)
		var op Operation
		if err := json.Unmarshal(data, &op); err != nil || op.ID != test.id || op.Action != test.action || op.Version != test.version || op.Status != "running" {
			t.Fatalf("unexpected operation: %s", data)
		}
	}
	digest := sha256.Sum256(leaf.cert.Raw)
	if _, ok := backend.lookup(hex.EncodeToString(digest[:]), id); !ok {
		t.Fatal("operation was not submitted under the verified leaf fingerprint")
	}
	request(t, alice, "POST", "/v1/deploy", `{"version":"v1.2.3"}`, ids, "application/json", 200)
	request(t, alice, "POST", "/v1/restart", `{}`, ids, "application/json", 409)
	data, _ = request(t, alice, "GET", path, "", nil, "", 200)
	var found Operation
	if err := json.Unmarshal(data, &found); err != nil || found.ID != id || found.Action != "deploy" {
		t.Fatalf("invalid lookup: %s", data)
	}
	request(t, bob, "GET", path, "", nil, "", 404)

	for _, tc := range []struct{ method, path, allow string }{
		{"POST", "/v1/status", "GET"}, {"HEAD", path, "GET"}, {"GET", "/v1/restart", "POST"}, {"DELETE", "/v1/deploy", "POST"}, {"PUT", "/v1/rollback", "POST"},
	} {
		_, headers := request(t, alice, tc.method, tc.path, "", nil, "", 405)
		if got := headers.Get("Allow"); got != tc.allow {
			t.Errorf("%s: Allow = %q", tc.path, got)
		}
	}
	for _, tc := range []struct{ action, body string }{
		{"deploy", ""}, {"deploy", `{}`}, {"deploy", `null`}, {"deploy", `[]`}, {"deploy", `{"version":3}`}, {"deploy", `{"version":null}`},
		{"deploy", `{"Version":"v1"}`}, {"deploy", `{"version":"v1","version":"v2"}`}, {"deploy", `{"version":"v1","path":"bin"}`},
		{"deploy", `{"version":"v1"} {}`}, {"deploy", `{"version":"v1",}`}, {"deploy", `{"version":"../v1"}`},
		{"restart", `{"version":""}`}, {"restart", `{"command":"test"}`}, {"rollback", `{"version":"v1"}`}, {"rollback", `null`},
	} {
		request(t, alice, "POST", "/v1/"+tc.action, tc.body, ids, "application/json", 400)
	}
	for _, badIDs := range [][]string{nil, {""}, {".."}, {"a/b"}, {"a b"}, {"m,n"}, {strings.Repeat("a", 65)}, {"a", "a"}} {
		request(t, alice, "POST", "/v1/restart", `{}`, badIDs, "application/json", 400)
	}
	request(t, alice, "POST", "/v1/restart", `{}`+strings.Repeat(" ", maxAPIBody), ids, "application/json", 413)
	request(t, alice, "POST", "/v1/restart", `{}`, ids, "text/plain", 415)
	request(t, alice, "POST", "/v1/restart?version=v1", "", ids, "", 400)
	request(t, alice, "POST", "/v1/exe", "", ids, "", 404)
	request(t, alice, "GET", "/v1/operations/%2e%2e", "", nil, "", 400)
	request(t, alice, "GET", "/v1/operations/a/b", "", nil, "", 400)
	request(t, alice, "GET", "/v1/status", `{}`, nil, "", 400)
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.calls != 5 {
		t.Errorf("submit called %d times, want 5", backend.calls)
	}
}

func TestAPIConnectionLimit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	limited := &apiListener{ln, make(chan struct{}, 1)}
	dial := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	dial()
	first, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	accepted := make(chan error, 1)
	go func() {
		c, err := limited.Accept()
		if err == nil {
			err = c.Close()
		}
		accepted <- err
	}()
	excess := dial()
	if err := excess.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := excess.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("excess connection was not closed: %v", err)
	}
	first.Close()
	dial()
	select {
	case err := <-accepted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closed connection did not free its slot")
	}
}

func TestAPIStartClose(t *testing.T) {
	stop, done, err := startAPI(t.Context(), Config{}, nil)
	if err != nil || done != nil || stop == nil {
		t.Fatalf("disabled listener: error=%v done=%v", err, done)
	}
	stop()
	ca := issueAPICert(t, nil, 0)
	cfg := apiTestConfig(t, issueAPICert(t, ca, x509.ExtKeyUsageServerAuth), ca)
	for _, tc := range []struct {
		name   string
		update func(*Config)
	}{
		{"missing server cert", func(c *Config) { c.CertFile = "" }}, {"missing key", func(c *Config) { c.KeyFile = "" }},
		{"missing client CA", func(c *Config) { c.ClientCAFile = "" }}, {"bad CA", func(c *Config) { c.ClientCAFile = c.KeyFile }},
		{"leaf in CA file", func(c *Config) { c.ClientCAFile = c.CertFile }},
		{"bad server key", func(c *Config) { c.KeyFile = c.CertFile }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := cfg
			tc.update(&invalid)
			if stop, _, err := startAPI(t.Context(), invalid, nil); err == nil {
				stop()
				t.Fatal("expected startup failure")
			}
		})
	}
	busy, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	inUse := cfg
	inUse.Address = busy.Addr().String()
	if stop, _, err := startAPI(t.Context(), inUse, nil); err == nil {
		stop()
		t.Fatal("expected bind failure")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop, done, err = startAPI(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not stop on context cancellation")
	}
}
