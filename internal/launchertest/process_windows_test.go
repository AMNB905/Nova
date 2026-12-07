//go:build windows && amd64

package launchertest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A GUI runner can start go test without a console. Allocate one for this
// process if needed, so CTRL_BREAK can target only the launcher's process group.
func ensureConsole(t *testing.T) {
	t.Helper()
	if cp, _ := windows.GetConsoleCP(); cp != 0 {
		return
	}
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	if ok, _, err := kernel.NewProc("AllocConsole").Call(); ok == 0 {
		t.Fatalf("allocate test console: %v", err)
	}
	t.Cleanup(func() { kernel.NewProc("FreeConsole").Call() })
}

type launcher struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error // set before done closes
}

func startLauncher(t *testing.T, exe, cwd string) *launcher {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Dir = cwd
	// Keep machine-specific application config, service names, credentials,
	// proxy URLs, and data paths out of every launcher and worker process.
	cmd.Env = []string{"SYSTEMROOT=" + os.Getenv("SystemRoot"), "WINDIR=" + os.Getenv("SystemRoot"), "TEMP=" + cwd, "TMP=" + cwd, "PATH=" + filepath.Join(os.Getenv("SystemRoot"), "System32")}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	log, err := os.Create(filepath.Join(cwd, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	p := &launcher{cmd: cmd, done: make(chan struct{})}
	t.Cleanup(func() {
		log.Close()
		if t.Failed() {
			text, err := os.ReadFile(log.Name())
			if err == nil {
				t.Logf("%s:\n%s", log.Name(), text)
			}
		}
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
			return
		default:
		}
		_ = cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Error("launcher still running after cleanup")
		}
	})
	return p
}

func (p *launcher) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(timeout):
		t.Fatalf("launcher PID %d did not exit within %s", p.cmd.Process.Pid, timeout)
		return nil
	}
}

type workerImage struct {
	pid  uint32
	path string
}

// Inspect by parent PID before opening any worker handles. Only processes
// spawned by the launcher under test should be observed or cleaned up.
func children(t *testing.T, parent int) []workerImage {
	t.Helper()
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var found []workerImage
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ParentProcessID != uint32(parent) || !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "ammusic.exe") {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var image [32768]uint16
		n := uint32(len(image))
		err = windows.QueryFullProcessImageName(h, 0, &image[0], &n)
		windows.CloseHandle(h)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, workerImage{entry.ProcessID, windows.UTF16ToString(image[:n])})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		t.Fatal(err)
	}
	return found
}

func onlyWorker(t *testing.T, p *launcher, path string) workerImage {
	t.Helper()
	f := children(t, p.cmd.Process.Pid)
	if len(f) != 1 {
		t.Fatalf("launcher PID %d children = %v, want one running %s", p.cmd.Process.Pid, f, path)
	}
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(f[0].path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(want, got) {
		t.Fatalf("worker image %s, want %s", f[0].path, path)
	}
	return f[0]
}

func waitUntil(t *testing.T, description string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", description, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func checkGone(t *testing.T, p *launcher) {
	t.Helper()
	waitUntil(t, "wait for backend processes to exit", func() error {
		if f := children(t, p.cmd.Process.Pid); len(f) > 0 {
			return fmt.Errorf("remaining children %v", f)
		}
		return nil
	})
}
