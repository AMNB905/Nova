package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"ammusic/internal/boot"
	"golang.org/x/sys/windows"
)

type processWorker struct {
	root, bootstrap string
	options         options
	env             []string
	grace           time.Duration

	mu    sync.Mutex // serialize start, stop and replacement
	child *childProcess
	ready atomic.Pointer[childProcess]
}

type childProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	done    chan struct{}
	exitErr error // readable after done closes
}

func (w *processWorker) Ready() bool {
	child := w.ready.Load()
	if child == nil {
		return false
	}
	select {
	case <-child.done:
		return false
	default:
		return true
	}
}

func (w *processWorker) Start(ctx context.Context, executable, expectedVersion string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateWorkerPath(w.root, w.bootstrap, executable, expectedVersion); err != nil {
		return err
	}
	if w.child != nil {
		select {
		case <-w.child.done:
			w.child = nil
		default:
			return errors.New("backend is already running")
		}
	}
	args := []string{workerArg}
	if w.options.configPath != "" {
		args = append(args, "-config", w.options.configPath)
	}
	if w.options.addr != "" {
		args = append(args, "-addr", w.options.addr)
	}
	cmd := exec.Command(executable, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = w.root, w.env, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, replyPipe, err := os.Pipe()
	if err != nil {
		in.Close()
		return err
	}
	defer out.Close()
	cmd.Stdout = replyPipe
	err = cmd.Start()
	replyPipe.Close()
	if err != nil {
		in.Close()
		return fmt.Errorf("start backend process: %w", err)
	}
	// The worker blocks on stdin before loading config or starting the app. A
	// launcher crash in this interval gives it EOF instead of activation.
	closeJob, err := boot.AttachJob(cmd.Process.Pid)
	if err != nil {
		in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("attach backend to launcher job: %w", err)
	}
	child := &childProcess{cmd: cmd, stdin: in, done: make(chan struct{})}
	w.child = child
	go func() {
		child.exitErr = cmd.Wait()
		closeJob()
		close(child.done)
	}()
	if _, err = in.Write([]byte{1}); err == nil {
		reply := make(chan error, 1)
		go func() { reply <- readReady(out, expectedVersion) }()
		select {
		case err = <-reply:
		case <-ctx.Done():
			err = ctx.Err()
		case <-child.done:
			err = errors.New("backend exited before readiness")
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		w.ready.Store(child)
		select {
		case <-child.done:
			err = errors.New("backend exited during startup")
		default:
			return nil
		}
	}
	w.ready.Store(nil)
	in.Close()
	if killErr := killAndWait(child); killErr != nil {
		return errors.Join(err, killErr)
	}
	w.child = nil
	return errors.Join(fmt.Errorf("backend readiness: %w", err), child.exitErr)
}

func readReady(out io.Reader, expected string) error {
	line, err := bufio.NewReaderSize(out, 512).ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("read startup reply: %w", err)
	}
	if string(line) != "AMMUSIC/1 "+expected+"\n" {
		return fmt.Errorf("unexpected startup reply for expected backend version %q", expected)
	}
	return nil
}

func (w *processWorker) Stop(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	child := w.child
	if child == nil {
		return nil
	}
	w.ready.Store(nil)
	_ = child.stdin.Close()
	grace, cancel := context.WithTimeout(ctx, w.grace+2*time.Second)
	defer cancel()
	select {
	case <-child.done:
	case <-grace.Done():
		if err := killAndWait(child); err != nil {
			return err
		}
	}
	w.child = nil
	return nil
}

func killAndWait(child *childProcess) error {
	// Windows may return ACCESS_DENIED if the process has just exited but
	// Wait hasn't published its result yet. Confirm exit in either case.
	killErr := child.cmd.Process.Kill()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-child.done:
		return nil
	case <-timer.C:
		return errors.Join(errors.New("timed out waiting for backend to exit after termination request"), killErr)
	}
}
