package boot

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

func TestEnsureRunning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states []svc.State
		starts int
		fail   bool
	}{
		{"already running", []svc.State{svc.Running}, 0, false},
		{"another client is starting", []svc.State{svc.StartPending, svc.Running}, 0, false},
		{"stopped", []svc.State{svc.Stopped, svc.StartPending, svc.Running}, 1, false},
		{"failed to start", []svc.State{svc.Stopped, svc.Stopped}, 1, true},
		{"paused", []svc.State{svc.Paused}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starts, i := 0, 0
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := ensureRunning(ctx, func() (svc.Status, error) {
				state := tc.states[i]
				if i < len(tc.states)-1 {
					i++
				}
				return svc.Status{State: state}, nil
			}, func() error { starts++; return nil }, time.Millisecond)
			if (err != nil) != tc.fail || starts != tc.starts {
				t.Fatalf("start calls=%d err=%v", starts, err)
			}
		})
	}
}

func TestPendingServiceTimesOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	err := ensureRunning(ctx, func() (svc.Status, error) { return svc.Status{State: svc.StartPending}, nil }, func() error { t.Fatal("unexpected start"); return nil }, time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestInstallationMutex(t *testing.T) {
	root := t.TempDir()
	release, err := LockInstallation(root)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := LockInstallation(root); err == nil {
		duplicate()
		release()
		t.Fatal("duplicate installation lock")
	}
	release()
	release, err = LockInstallation(root)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestQueryRunningLocalService(t *testing.T) {
	// RpcSs is core Windows infrastructure. Only issue a status query here.
	states := ServiceStatus([]string{"RpcSs"})(context.Background())
	if states["RpcSs"] != "running" {
		t.Fatalf("query RpcSs: %v", states)
	}
	if ServiceStatus(nil) != nil {
		t.Fatal("empty service list should use startup snapshot")
	}
}
