package boot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func openService(scm windows.Handle, name string, access uint32) (*mgr.Service, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenService(scm, p, access)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: name, Handle: h}, nil
}

// StartServices only requests START access for a stopped service. All handles
// are local SCM handles. Closing a handle has no effect on service lifetime.
func StartServices(ctx context.Context, names []string) (map[string]string, error) {
	states := make(map[string]string, len(names))
	if len(names) == 0 {
		return states, nil
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		chars, err := windows.UTF16FromString(name)
		if err != nil || len(chars) <= 1 || len(chars) > 257 || strings.TrimSpace(name) != name || strings.ContainsAny(name, `/\`) {
			return nil, fmt.Errorf("invalid local Windows service name %q", name)
		}
		if seen[strings.ToLower(name)] {
			return nil, fmt.Errorf("duplicate Windows service %q", name)
		}
		seen[strings.ToLower(name)] = true
	}
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, fmt.Errorf("open local service control manager: %w", err)
	}
	defer windows.CloseServiceHandle(scm)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s, err := openService(scm, name, windows.SERVICE_QUERY_STATUS)
		if err != nil {
			return nil, fmt.Errorf("open local service %q for status: %w", name, err)
		}
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = ensureRunning(bounded, s.Query, func() error {
			starter, err := openService(scm, name, windows.SERVICE_START)
			if err != nil {
				return err
			}
			defer starter.Close()
			return starter.Start()
		}, 250*time.Millisecond)
		cancel()
		s.Close()
		if err != nil {
			return nil, fmt.Errorf("ensure local service %q is running: %w", name, err)
		}
		states[name] = "running"
	}
	return states, nil
}

func ensureRunning(ctx context.Context, query func() (svc.Status, error), start func() error, interval time.Duration) error {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	starting := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s, err := query()
		if err != nil {
			return err
		}
		switch s.State {
		case svc.Running:
			return nil
		case svc.Stopped:
			if starting {
				return fmt.Errorf("service stopped during startup (win32=%d service=%d)", s.Win32ExitCode, s.ServiceSpecificExitCode)
			}
			if err := start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
				return fmt.Errorf("start service: %w", err)
			}
			starting = true
		case svc.StartPending:
			starting = true
		case svc.StopPending, svc.ContinuePending:
			// Another SCM client is already changing state.
		default:
			return fmt.Errorf("service is %s", serviceState(s.State))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func serviceState(s svc.State) string {
	switch s {
	case svc.Running:
		return "running"
	case svc.StartPending:
		return "start-pending"
	case svc.Stopped:
		return "stopped"
	case svc.StopPending:
		return "stop-pending"
	case svc.ContinuePending:
		return "continue-pending"
	case svc.PausePending:
		return "pause-pending"
	case svc.Paused:
		return "paused"
	default:
		return fmt.Sprintf("unknown (%d)", s)
	}
}

// ServiceStatus returns a query-only callback. Local SCM RPCs cannot be
// canceled, so cap concurrent probes at one and bound the caller's wait.
// Nil selects the supervisor's startup snapshot when a probe is unavailable.
func ServiceStatus(names []string) func(context.Context) map[string]string {
	if len(names) == 0 {
		return nil
	}
	names = append([]string(nil), names...)
	probe := make(chan struct{}, 1)
	return func(ctx context.Context) map[string]string {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		select {
		case probe <- struct{}{}:
		default:
			return nil
		}
		done := make(chan map[string]string, 1)
		go func() {
			defer func() { <-probe }()
			scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
			if err != nil {
				done <- nil
				return
			}
			defer windows.CloseServiceHandle(scm)
			states := make(map[string]string, len(names))
			for _, name := range names {
				if ctx.Err() != nil {
					done <- nil
					return
				}
				states[name] = "unavailable"
				s, err := openService(scm, name, windows.SERVICE_QUERY_STATUS)
				if err != nil {
					continue
				}
				status, err := s.Query()
				s.Close()
				if err == nil {
					states[name] = serviceState(status.State)
				}
			}
			done <- states
		}()
		select {
		case <-ctx.Done():
			return nil
		case states := <-done:
			return states
		}
	}
}
