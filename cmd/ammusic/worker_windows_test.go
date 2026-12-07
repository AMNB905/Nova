package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Re-enter the real entry point in a subprocess without building a second exe.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == workerArg {
		main()
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "test-launcher-crash" {
		exe, err := os.Executable()
		if err != nil {
			panic(err)
		}
		w := &processWorker{root: os.Args[2], bootstrap: exe, options: options{addr: "127.0.0.1:0"}}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := w.Start(ctx, exe, version); err != nil {
			panic(err)
		}
		fmt.Fprintln(os.Stdout, w.child.cmd.Process.Pid)
		io.Copy(io.Discard, os.Stdin)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func testWorker(t *testing.T) *processWorker {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, []byte(`{"addr":"127.0.0.1:0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// Keep subprocesses independent of any deployment credentials on this host.
	env := []string{"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir()}
	w := &processWorker{root: root, bootstrap: exe, env: env, grace: time.Second}
	t.Cleanup(func() {
		if err := w.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return w
}

func TestWorkerStartupAndEOF(t *testing.T) {
	w := testWorker(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	w.options.addr = ln.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.Start(ctx, w.bootstrap, version); err == nil || w.Ready() {
		t.Fatal("occupied backend port reported ready")
	}
	ln.Close()
	startup, endStartup := context.WithCancel(ctx)
	defer endStartup()
	if err := w.Start(startup, w.bootstrap, version); err != nil {
		t.Fatal(err)
	}
	endStartup()
	if !w.Ready() {
		t.Fatal("worker lost readiness at end of startup context")
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + w.options.addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	client.CloseIdleConnections()
	if resp.StatusCode != 200 {
		t.Fatalf("backend HTTP status %d", resp.StatusCode)
	}
	if err := w.Start(ctx, w.bootstrap, version); err == nil {
		t.Fatal("duplicate child accepted")
	}
	child := w.child
	if err := w.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if child.exitErr != nil || w.Ready() {
		t.Fatalf("expected graceful exit, got %v, ready=%v", child.exitErr, w.Ready())
	}
	if err := w.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Start(ctx, w.bootstrap, version); err != nil {
		t.Fatalf("restart: %v", err)
	}
}

func TestWorkerRejectsVersionAndPath(t *testing.T) {
	w := testWorker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.Start(ctx, w.bootstrap, "wrong"); err == nil {
		t.Fatal("bootstrap accepted wrong version")
	}
	if err := w.Start(ctx, filepath.Join(w.root, "other.exe"), version); err == nil {
		t.Fatal("accepted executable outside release store")
	}
	if err := readReady(strings.NewReader("AMMUSIC/1 old\n"), "new"); err == nil {
		t.Fatal("accepted incorrect worker version")
	}
	if err := readReady(strings.NewReader(strings.Repeat("x", 1024)+"\n"), version); err == nil {
		t.Fatal("accepted oversized reply")
	}
	// Simulate a verified artifact whose build-time version differs from its manifest.
	dir := filepath.Join(w.root, ".ammusic", "versions", "new")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ammusic.exe")
	src, err := os.Open(w.bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(dst, src)
	closeErr := dst.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("copy test worker: %v, %v", err, closeErr)
	}
	if err := w.Start(ctx, path, "new"); err == nil || !strings.Contains(err.Error(), "unexpected startup reply") || w.Ready() {
		t.Fatalf("version mismatch: %v", err)
	}
}

func TestWorkerExitsOnParentCrash(t *testing.T) {
	w := testWorker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.bootstrap, "test-launcher-crash", w.root)
	cmd.Env, cmd.Stderr = w.env, os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	var pid uint32
	if _, err := fmt.Fscanln(out, &pid); err != nil {
		t.Fatal(err)
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	state, err := windows.WaitForSingleObject(child, 3000)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("child survived parent termination, wait=%d err=%v", state, err)
	}
}

func TestWorkerEnvironmentPaths(t *testing.T) {
	abs, err := filepath.Abs("relative")
	if err != nil {
		t.Fatal(err)
	}
	env, err := workerEnvironment([]string{"am_data_dir=relative", "AM_FFMPEG=ffmpeg", "OTHER=relative"})
	if err != nil {
		t.Fatal(err)
	}
	if env[0] != "am_data_dir="+abs || env[1] != "AM_FFMPEG=ffmpeg" || env[2] != "OTHER=relative" {
		t.Fatal(strconv.Quote(strings.Join(env, ",")))
	}
}
