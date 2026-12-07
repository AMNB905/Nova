package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const testVersion = "20261205-0306-bbfbd5a"
const testPrefix = "/releases/" + testVersion + "/"

type fixture struct {
	private       ed25519.PrivateKey
	keyFile, root string
	files         map[string][]byte
	server        *httptest.Server
	mu            sync.Mutex
	requests      []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	f := &fixture{private: priv, keyFile: filepath.Join(base, "public.pem"), root: filepath.Join(base, "versions"), files: make(map[string][]byte)}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(f.keyFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	f.files[executableName] = []byte("signed release payload")
	h := sha256.Sum256(f.files[executableName])
	f.setManifest(t, manifest{testVersion, "windows", "amd64", int64(len(f.files[executableName])), hex.EncodeToString(h[:])})
	f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		data, ok := f.files[strings.TrimPrefix(r.URL.Path, testPrefix)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		// Exercise unknown-length bodies independently of header prechecks.
		w.(http.Flusher).Flush()
		_, _ = w.Write(data)
	})
	return f
}

func (f *fixture) serve(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.RequestURI())
		f.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(f.server.Close)
}
func (f *fixture) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}
func (f *fixture) setManifest(t *testing.T, m manifest) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	f.files[manifestName] = raw
	f.files[signatureName] = ed25519.Sign(f.private, raw)
}
func (f *fixture) stage() (string, error) {
	return stage(context.Background(), f.server.Client().Transport, f.server.URL+"/releases/", f.keyFile, f.root, testVersion)
}

func TestSignedStageAndOfflineReuse(t *testing.T) {
	f := newFixture(t)
	got, err := f.stage()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(f.root, testVersion, executableName)
	if got != want || !filepath.IsAbs(got) {
		t.Fatalf("stage path %q, want %q", got, want)
	}
	if paths := f.paths(); !reflect.DeepEqual(paths, []string{testPrefix + manifestName, testPrefix + signatureName, testPrefix + executableName}) {
		t.Fatal(paths)
	}
	for name, want := range f.files {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(got), name))
		if err != nil || !bytes.Equal(b, want) {
			t.Fatalf("%s bytes differ: %v", name, err)
		}
	}
	f.server.Close()
	if got, err = VerifyLocal(f.keyFile, f.root, testVersion); err != nil || got != want {
		t.Fatalf("offline: %s %v", got, err)
	}
	if got, err = Stage(context.Background(), f.server.URL, f.keyFile, f.root, testVersion); err != nil || got != want {
		t.Fatalf("reuse: %s %v", got, err)
	}
}

func TestInvalidReleases(t *testing.T) {
	for _, tc := range []struct {
		name                string
		change              func(*manifest)
		file                string
		replace             func([]byte) []byte
		executableRequested bool
	}{
		{name: "wrong version", change: func(m *manifest) { m.Version = "older" }},
		{name: "wrong OS", change: func(m *manifest) { m.OS = "linux" }},
		{name: "wrong arch", change: func(m *manifest) { m.Arch = "386" }},
		{name: "negative size", change: func(m *manifest) { m.Size = -1 }},
		{name: "zero size", change: func(m *manifest) { m.Size = 0 }},
		{name: "excessive size", change: func(m *manifest) { m.Size = maxExecutable + 1 }},
		{name: "invalid digest", change: func(m *manifest) { m.SHA256 = "zz" }},
		{name: "signed bytes changed", file: manifestName, replace: func(b []byte) []byte { return append(b, '\n') }},
		{name: "oversized manifest", file: manifestName, replace: func([]byte) []byte { return make([]byte, maxManifest+1) }},
		{name: "invalid signature", file: signatureName, replace: func(b []byte) []byte { b[0] ^= 1; return b }},
		{name: "oversized signature", file: signatureName, replace: func(b []byte) []byte { return append(b, 0) }},
		{name: "truncated signature", file: signatureName, replace: func(b []byte) []byte { return b[1:] }},
		{name: "same size tamper", file: executableName, replace: func(b []byte) []byte { b[0] ^= 1; return b }, executableRequested: true},
		{name: "truncated body", file: executableName, replace: func(b []byte) []byte { return b[1:] }, executableRequested: true},
		{name: "oversize body", file: executableName, replace: func(b []byte) []byte { return append(b, 1) }, executableRequested: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.change != nil {
				var m manifest
				if err := json.Unmarshal(f.files[manifestName], &m); err != nil {
					t.Fatal(err)
				}
				tc.change(&m)
				f.setManifest(t, m)
			} else {
				f.files[tc.file] = tc.replace(f.files[tc.file])
			}
			if p, err := f.stage(); err == nil || p != "" {
				t.Fatalf("accepted %q: %v", p, err)
			}
			paths := f.paths()
			if len(paths) == 0 || (paths[len(paths)-1] == testPrefix+executableName) != tc.executableRequested {
				t.Fatal(paths)
			}
			entries, err := os.ReadDir(f.root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("failed stage left files: %v %v", entries, err)
			}
		})
	}
}

func TestSignedManifestCannotSupplyPathURLOrArguments(t *testing.T) {
	for _, field := range []string{`"url":"https://other.invalid/bin"`, `"path":"../outside"`, `"args":["/c"]`} {
		f := newFixture(t)
		raw := f.files[manifestName]
		raw = append(raw[:len(raw)-1], []byte(","+field+"}")...)
		f.files[manifestName] = raw
		f.files[signatureName] = ed25519.Sign(f.private, raw)
		if _, err := f.stage(); err == nil || len(f.paths()) != 2 {
			t.Fatalf("accepted %s: %v", field, err)
		}
	}
}

func TestCachedTamperFailsClosed(t *testing.T) {
	for _, name := range []string{manifestName, signatureName, executableName, "missing executable"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			exe, err := f.stage()
			if err != nil {
				t.Fatal(err)
			}
			if name == "missing executable" {
				err = os.Remove(exe)
			} else {
				b := bytes.Clone(f.files[name])
				b[0] ^= 1
				err = os.WriteFile(filepath.Join(filepath.Dir(exe), name), b, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if p, err := VerifyLocal(f.keyFile, f.root, testVersion); err == nil || p != "" {
				t.Fatalf("rollback accepted %s", p)
			}
			if p, err := f.stage(); err == nil || p != "" || len(f.paths()) != 3 {
				t.Fatalf("cache accepted %s, requests %v", p, f.paths())
			}
		})
	}
}

func TestOriginConfinement(t *testing.T) {
	for _, raw := range []string{"http://release.test", "//release.test", "https://user@release.test", "https://release.test/base?url=x", "https://release.test/base#", "https://release.test/a/../b", "https://release.test/%2fother", `https://release.test/a\b`, "https:///missing"} {
		if _, err := releaseBase(raw); err == nil {
			t.Errorf("accepted base %q", raw)
		}
	}
	var visits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { visits.Add(1) }))
	defer other.Close()
	for _, file := range []string{manifestName, signatureName, executableName} {
		t.Run(file, func(t *testing.T) {
			f := newFixture(t)
			f.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == testPrefix+file {
					http.Redirect(w, r, other.URL+"/outside", http.StatusTemporaryRedirect)
					return
				}
				_, _ = w.Write(f.files[strings.TrimPrefix(r.URL.Path, testPrefix)])
			})
			if _, err := f.stage(); err == nil {
				t.Fatal("followed redirect")
			}
		})
	}
	if visits.Load() != 0 {
		t.Fatal("contacted redirected origin")
	}
}

func TestVersions(t *testing.T) {
	for _, v := range []string{"v1.2.3", "a", testVersion, "2.0-beta_1", strings.Repeat("x", 64)} {
		if !ValidVersion(v) {
			t.Errorf("rejected %q", v)
		}
	}
	f := newFixture(t)
	for _, v := range []string{"", ".", "..", "../x", `v\x`, "x/y", "https://host", "x%2fy", "x?x", "x#x", "V1", "v ", "v.", ".staged", "v..1", "nul", "aux.json", "com1.exe", "lpt9", "C:x", strings.Repeat("x", 65)} {
		if ValidVersion(v) {
			t.Errorf("accepted version %q", v)
		}
		if _, err := stage(context.Background(), f.server.Client().Transport, f.server.URL, f.keyFile, f.root, v); err == nil {
			t.Errorf("staged %q", v)
		}
		if _, err := VerifyLocal(f.keyFile, f.root, v); err == nil {
			t.Errorf("verified %q", v)
		}
	}
	if len(f.paths()) != 0 {
		t.Fatal(f.paths())
	}
}

func TestConcurrentStage(t *testing.T) {
	f := newFixture(t)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := f.stage()
			if err != nil || p != filepath.Join(f.root, testVersion, executableName) {
				t.Errorf("stage: %q %v", p, err)
			}
		}()
	}
	wg.Wait()
	entries, err := os.ReadDir(f.root)
	if err != nil || len(entries) != 1 || entries[0].Name() != testVersion {
		t.Fatalf("unexpected published entries: %v %v", entries, err)
	}
}

func TestTruncatedHTTPResponse(t *testing.T) {
	f := newFixture(t)
	f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		b := f.files[strings.TrimPrefix(r.URL.Path, testPrefix)]
		if r.URL.Path == testPrefix+executableName {
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			b = b[:len(b)-1]
		}
		_, _ = w.Write(b)
	})
	if p, err := f.stage(); err == nil || p != "" {
		t.Fatalf("accepted truncated HTTP response: %q %v", p, err)
	}
}
