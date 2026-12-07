//go:build windows && amd64

package launchertest

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func loopback(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func request(client *http.Client, method, url, id, body string, wantCode int, result any) error {
	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	if id != "" {
		r.Header.Set("Idempotency-Key", id)
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != wantCode {
		return fmt.Errorf("%s %s: HTTP %d, want %d: %s", method, url, resp.StatusCode, wantCode, data)
	}
	if result != nil {
		return json.Unmarshal(data, result)
	}
	return nil
}

type testServer struct {
	api, business string
	client, plain *http.Client
}

func (s testServer) ready(t *testing.T, p *launcher, version, previous string) {
	t.Helper()
	waitUntil(t, "wait for management and music readiness", func() error {
		select {
		case <-p.done:
			t.Fatalf("launcher exited before readiness: %v", p.err)
		default:
		}
		var status struct {
			Version, Previous string
			Ready, Busy       bool
		}
		if err := request(s.client, "GET", s.api+"/v1/status", "", "", 200, &status); err != nil {
			return err
		}
		if !status.Ready || status.Busy || status.Version != version || status.Previous != previous {
			return fmt.Errorf("status %+v, want ready idle %q, previous %q", status, version, previous)
		}
		var backend struct{ Service string }
		if err := request(s.plain, "GET", s.business+"/", "", "", 200, &backend); err != nil {
			return err
		}
		if backend.Service != "AMmusic-backend" {
			return fmt.Errorf("unexpected business service %q", backend.Service)
		}
		return nil
	})
}

type operation struct{ ID, Action, Status, Error string }

func (s testServer) operate(t *testing.T, action, version, id, wantStatus string) operation {
	t.Helper()
	body := ""
	if version != "" {
		body = fmt.Sprintf(`{"version":%q}`, version)
	}
	var op operation
	if err := request(s.client, "POST", s.api+"/v1/"+action, id, body, 202, &op); err != nil {
		t.Fatal(err)
	}
	if op.ID != id || op.Action != action {
		t.Fatalf("unexpected accepted operation %+v", op)
	}
	waitUntil(t, "operation "+id, func() error {
		if err := request(s.client, "GET", s.api+"/v1/operations/"+id, "", "", 200, &op); err != nil {
			return err
		}
		if op.Status == "running" {
			return errors.New("still running")
		}
		if op.ID != id || op.Action != action || op.Status != wantStatus {
			t.Fatalf("operation %+v; want %s", op, wantStatus)
		}
		return nil
	})
	return op
}

// Run from the module root with go test -count=1 -v ./internal/launchertest.
func TestWindowsLauncherLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and launches two real Windows executables")
	}
	const base, next, wrong = "smoke-1", "smoke-2", "smoke-wrong"
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	install := t.TempDir()
	exe := buildArtifact(t, repo, install, base)
	candidate := buildArtifact(t, repo, t.TempDir(), next)
	pki := newPKI(t, install)
	releaseURL, publicKey := stageReleases(t, install, candidate, pki, next, wrong)
	business, management := loopback(t), loopback(t)
	cfg, err := json.Marshal(map[string]any{
		"addr":            business.Addr().String(),
		"windowsServices": []string{},
		"management": map[string]string{
			"address":       management.Addr().String(),
			"certFile":      filepath.Base(pki.certFile),
			"keyFile":       filepath.Base(pki.keyFile),
			"clientCAFile":  filepath.Base(pki.caFile),
			"publicKeyFile": filepath.Base(publicKey),
			"releaseURL":    releaseURL,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, install, "config.json", cfg)
	cwd1, cwd2 := t.TempDir(), t.TempDir()
	for _, dir := range []string{cwd1, cwd2} {
		writeFile(t, dir, "config.json", []byte(`{"addr":"127.0.0.1:0"}`))
	}
	ensureConsole(t)
	newClient := func(certificates []tls.Certificate) *http.Client {
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pki.roots, Certificates: certificates, MinVersion: tls.VersionTLS13}}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr, Timeout: 2 * time.Second}
	}
	s := testServer{api: "https://" + management.Addr().String(), business: "http://" + business.Addr().String(), client: newClient([]tls.Certificate{pki.client}), plain: newClient(nil)}
	business.Close()
	management.Close()
	p := startLauncher(t, exe, cwd1)
	s.ready(t, p, base, "")
	first := onlyWorker(t, p, exe)
	duplicate := startLauncher(t, exe, cwd2)
	_ = duplicate.wait(t, 5*time.Second)
	log, err := os.ReadFile(filepath.Join(cwd2, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(string(log)), "already running") {
		t.Fatalf("second launch did not report active installation: %s", log)
	}
	checkGone(t, duplicate)
	if current := onlyWorker(t, p, exe); current != first {
		t.Fatalf("second launch replaced original worker %v with %v", first, current)
	}
	err = request(s.plain, "POST", s.api+"/v1/restart", "anonymous", "", 202, nil)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "certificate required") {
		t.Fatalf("restart without client certificate: got %v, want TLS certificate-required alert", err)
	}
	if err := request(s.plain, "POST", s.business+"/v1/restart", "wrong-port", "", 404, nil); err != nil {
		t.Fatal(err)
	}
	if w := onlyWorker(t, p, exe); w != first {
		t.Fatalf("unauthenticated request replaced worker: %v", w)
	}

	s.operate(t, "restart", "", "restart-1", "succeeded")
	s.ready(t, p, base, "")
	if w := onlyWorker(t, p, exe); w == first {
		t.Fatal("restart did not replace the boot worker")
	}
	s.operate(t, "deploy", next, "deploy-2", "succeeded")
	s.ready(t, p, next, base)
	candidatePath := filepath.Join(install, ".ammusic", "versions", next, "ammusic.exe")
	deployed := onlyWorker(t, p, candidatePath)
	// A validly signed manifest advertises a version the executable does not
	// report. This fails after the previous worker has already been stopped.
	failed := s.operate(t, "deploy", wrong, "deploy-wrong", "failed")
	if !strings.Contains(failed.Error, wrong) {
		t.Fatalf("expected version mismatch for %q, got %+v", wrong, failed)
	}
	s.ready(t, p, next, base)
	if restored := onlyWorker(t, p, candidatePath); restored == deployed {
		t.Fatal("bad candidate did not exercise stop and recovery")
	}
	s.operate(t, "rollback", "", "rollback-1", "succeeded")
	s.ready(t, p, base, next)
	onlyWorker(t, p, exe)

	// The 100 response proves the handler started reading this request. Wait
	// until the worker closes its listener, then finish the body. Receiving
	// the final business response distinguishes draining from a forced kill.
	address := business.Addr().String()
	conn, err := net.DialTimeout("tcp4", address, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: %s\r\nContent-Length: 1\r\nExpect: 100-continue\r\nConnection: close\r\n\r\n", address); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	interim, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	interim.Body.Close()
	if interim.StatusCode != http.StatusContinue {
		t.Fatalf("pending request: %s", interim.Status)
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(p.cmd.Process.Pid)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "worker listener to close during drain", func() error {
		probe, err := net.DialTimeout("tcp4", address, 100*time.Millisecond)
		if errors.Is(err, windows.WSAECONNREFUSED) {
			return nil
		}
		if err != nil {
			return err
		}
		probe.Close()
		return errors.New("still accepting connections")
	})
	if _, err := io.WriteString(conn, "x"); err != nil {
		t.Fatal(err)
	}
	final, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("request lost during shutdown: %v", err)
	}
	var drained struct{ Service string }
	err = json.NewDecoder(final.Body).Decode(&drained)
	final.Body.Close()
	if err != nil || final.StatusCode != 200 || drained.Service != "AMmusic-backend" {
		t.Fatalf("drained response: HTTP %d, service %q, error %v", final.StatusCode, drained.Service, err)
	}
	if err := p.wait(t, 10*time.Second); err != nil {
		t.Fatalf("graceful launcher exit: %v", err)
	}
	checkGone(t, p)
	for _, addr := range []string{management.Addr().String(), business.Addr().String()} {
		l, err := net.Listen("tcp4", addr)
		if err != nil {
			t.Fatalf("port %s still occupied after launcher exit: %v", addr, err)
		}
		l.Close()
	}
}
