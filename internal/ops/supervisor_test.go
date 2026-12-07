package ops

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

type testWorker struct {
	mu      sync.Mutex
	starts  []string
	ready   bool
	entered chan struct{}
	resume  chan struct{}
}

func (w *testWorker) Start(ctx context.Context, path, v string) error {
	w.mu.Lock()
	w.starts = append(w.starts, v)
	w.mu.Unlock()
	if w.entered != nil {
		w.entered <- struct{}{}
		select {
		case <-w.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ready = true
	return nil
}
func (w *testWorker) Stop(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ready = false
	return nil
}
func (w *testWorker) Ready() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.ready }
func testController(t *testing.T, w *testWorker) *controller {
	t.Helper()
	dir := t.TempDir()
	c, err := newController(context.Background(), Config{Root: dir, Bootstrap: filepath.Join(dir, "ammusic.exe"), Version: "baseline"}, w)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOperationSerializationAndPersistentReplay(t *testing.T) {
	w := &testWorker{entered: make(chan struct{}), resume: make(chan struct{})}
	c := testController(t, w)
	if _, code, err := c.submit("actor", "id", "restart", ""); code != 202 || err != nil {
		t.Fatal(code, err)
	}
	<-w.entered
	if _, code, err := c.submit("actor", "id", "restart", ""); code != 200 || err != nil {
		t.Fatal(code, err)
	}
	if _, code, _ := c.submit("actor", "id", "rollback", ""); code != 409 {
		t.Fatal(code)
	}
	if _, code, _ := c.submit("actor", "another", "restart", ""); code != 409 {
		t.Fatal(code)
	}
	if _, ok := c.lookup("other", "id"); ok {
		t.Fatal("operation visible to another identity")
	}
	close(w.resume)
	c.wg.Wait()
	if len(w.starts) != 1 {
		t.Fatal(w.starts)
	}
	reopened, err := newController(c.ctx, c.cfg, w)
	if err != nil {
		t.Fatal(err)
	}
	if op, code, err := reopened.submit("actor", "id", "restart", ""); err != nil || code != 200 || op.Status != "succeeded" {
		t.Fatal(op, code, err)
	}
}
func TestRecoverInterruptedSwitch(t *testing.T) {
	w := &testWorker{}
	c := testController(t, w)
	old := ""
	state := journal{Current: "missing", Previous: &old, Operations: []Operation{{Action: "deploy", ID: "interrupted", Status: "running"}}}
	if err := c.persist(state); err != nil {
		t.Fatal(err)
	}
	restarted, err := newController(c.ctx, c.cfg, w)
	if err != nil {
		t.Fatal(err)
	}
	if err = restarted.boot(); err != nil {
		t.Fatal(err)
	}
	if !w.Ready() || len(w.starts) != 1 || w.starts[0] != "baseline" || restarted.state.Current != "" || restarted.state.Previous != nil || restarted.state.Operations[0].Status != "interrupted" {
		t.Fatalf("recovery state %+v, starts %v", restarted.state, w.starts)
	}
}
func TestStagingFailurePreservesRunningWorker(t *testing.T) {
	w := &testWorker{ready: true}
	c := testController(t, w)
	c.cfg.ReleaseURL = "https://releases.invalid"
	c.cfg.PublicKeyFile = filepath.Join(c.cfg.Root, "missing-key")
	if _, code, err := c.submit("actor", "id", "deploy", "v1"); code != 202 || err != nil {
		t.Fatal(code, err)
	}
	c.wg.Wait()
	op, ok := c.lookup("actor", "id")
	if !ok || op.Status != "failed" || !w.Ready() || len(w.starts) != 0 || c.state.Current != "" {
		t.Fatal(op, w.starts)
	}
}
func TestFailedSwitchRestoresCommittedWorker(t *testing.T) {
	worker := &rejectOnce{}
	c := testController(t, &worker.testWorker)
	c.worker = worker
	if _, code, err := c.submit("actor", "id", "restart", ""); code != 202 || err != nil {
		t.Fatal(code, err)
	}
	c.wg.Wait()
	op, _ := c.lookup("actor", "id")
	if op.Status != "failed" || !worker.Ready() || worker.attempts != 2 {
		t.Fatal(op, worker.attempts)
	}
}

type rejectOnce struct {
	testWorker
	attempts int
}

func (w *rejectOnce) Start(ctx context.Context, path, version string) error {
	w.attempts++
	if w.attempts == 1 {
		return errors.New("readiness check failed")
	}
	return w.testWorker.Start(ctx, path, version)
}
