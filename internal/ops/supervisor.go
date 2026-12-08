// Package ops manages the lifetime and committed version of the music backend.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/release"
)

type Config struct {
	Root, Bootstrap, Version                 string
	Address, CertFile, KeyFile, ClientCAFile string
	ReleaseURL, PublicKeyFile                string
	Token, SigningKeyFile, ReleaseDir        string
	// DataDir is the backend data directory; the app-release endpoint writes
	// APK installers under DataDir/dl and updates DataDir/update/update.json.
	DataDir          string
	Dependencies     map[string]string
	DependencyStatus func(context.Context) map[string]string
}

type Worker interface {
	Start(ctx context.Context, executable, expectedVersion string) error
	Stop(context.Context) error
	Ready() bool
}

type Operation struct {
	ID       string     `json:"id"`
	Actor    string     `json:"actor"`
	Action   string     `json:"action"`
	Version  string     `json:"version,omitempty"`
	Status   string     `json:"status"`
	Error    string     `json:"error,omitempty"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
}

// An empty version selects the original launcher executable as the worker.
// A nil Previous means that no rollback target has been established yet.
type journal struct {
	Current    string      `json:"current"`
	Previous   *string     `json:"previous,omitempty"`
	Operations []Operation `json:"operations,omitempty"`
}

type controller struct {
	cfg                    Config
	worker                 Worker
	ctx                    context.Context
	stateFile, versionsDir string
	mu                     sync.Mutex
	state                  journal
	busy                   bool
	wg                     sync.WaitGroup
}

func newController(ctx context.Context, cfg Config, w Worker) (*controller, error) {
	dir := filepath.Join(cfg.Root, ".ammusic")
	c := &controller{cfg: cfg, worker: w, ctx: ctx, stateFile: filepath.Join(dir, "state.json"), versionsDir: filepath.Join(dir, "versions")}
	raw, err := os.ReadFile(c.stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &c.state); err != nil {
		return nil, fmt.Errorf("read launcher state: %w", err)
	}
	if (c.state.Current != "" && !release.ValidVersion(c.state.Current)) || (c.state.Previous != nil && *c.state.Previous != "" && !release.ValidVersion(*c.state.Previous)) {
		return nil, errors.New("invalid version in launcher state")
	}
	// The committed pointer and final operation result are written together. An
	// interrupted request therefore always boots the last committed version.
	for i := range c.state.Operations {
		op := &c.state.Operations[i]
		if op.Status == "running" {
			now := time.Now().UTC()
			op.Status = "interrupted"
			op.Error = "launcher stopped before commit"
			op.Finished = &now
		}
	}
	if err := c.persist(c.state); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *controller) persist(s journal) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return cookie.AtomicWriteFile(c.stateFile, b)
}
func (c *controller) label(v string) string {
	if v == "" {
		return c.cfg.Version
	}
	return v
}
func (c *controller) path(v string) (string, error) {
	if v == "" {
		return c.cfg.Bootstrap, nil
	}
	return release.VerifyLocal(c.cfg.PublicKeyFile, c.versionsDir, v)
}
func (c *controller) start(ctx context.Context, path, version string) error {
	bounded, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	return c.worker.Start(bounded, path, c.label(version))
}
func (c *controller) stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return c.worker.Stop(ctx)
}
func (c *controller) bootVersion(v string) error {
	p, err := c.path(v)
	if err != nil {
		return err
	}
	return c.start(c.ctx, p, v)
}
func (c *controller) boot() error {
	err := c.bootVersion(c.state.Current)
	if err == nil {
		return nil
	}
	if c.state.Previous == nil || c.ctx.Err() != nil {
		return err
	}
	slog.Error("committed backend unavailable; restoring previous version", "version", c.label(c.state.Current), "err", err)
	if stopErr := c.stop(); stopErr != nil {
		return errors.Join(err, stopErr)
	}
	previous := *c.state.Previous
	if restoreErr := c.bootVersion(previous); restoreErr != nil {
		return errors.Join(err, restoreErr)
	}
	c.state.Current = previous
	c.state.Previous = nil
	return c.persist(c.state)
}

func Run(parent context.Context, cfg Config, w Worker) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	c, err := newController(ctx, cfg, w)
	if err != nil {
		return err
	}
	defer func() {
		if err := c.stop(); err != nil {
			slog.Error("stop backend", "err", err)
		}
	}()
	if err = c.boot(); err != nil {
		return fmt.Errorf("start backend: %w", err)
	}
	closeAPI, serveErr, err := startAPI(ctx, cfg, c)
	if err != nil {
		return err
	}
	defer func() { cancel(); closeAPI(); c.wg.Wait() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-serveErr:
			if ctx.Err() != nil {
				return nil
			}
			if err == nil {
				return errors.New("management listener stopped")
			}
			return err
		case <-tick.C:
			if cfg.Address == "" && !w.Ready() {
				return errors.New("backend exited unexpectedly")
			}
		}
	}
}

func (c *controller) status() any {
	dependencies := c.cfg.Dependencies
	source := "startup"
	if c.cfg.DependencyStatus != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
		if current := c.cfg.DependencyStatus(ctx); current != nil {
			dependencies = current
			source = "live"
		}
		cancel()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var previous *string
	if c.state.Previous != nil {
		s := c.label(*c.state.Previous)
		previous = &s
	}
	return struct {
		Version          string            `json:"version"`
		Previous         *string           `json:"previous,omitempty"`
		Ready            bool              `json:"ready"`
		Busy             bool              `json:"busy"`
		Dependencies     map[string]string `json:"dependencies"`
		DependencySource string            `json:"dependencySource"`
	}{c.label(c.state.Current), previous, c.worker.Ready(), c.busy, dependencies, source}
}
func (c *controller) lookup(actor, id string) (Operation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.find(actor, id)
}
func (c *controller) find(actor, id string) (Operation, bool) {
	for _, op := range c.state.Operations {
		if op.Actor == actor && op.ID == id {
			return op, true
		}
	}
	return Operation{}, false
}

func (c *controller) submit(actor, id, action, version string) (Operation, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if op, ok := c.find(actor, id); ok {
		if op.Action != action || op.Version != version {
			return Operation{}, 409, errors.New("operation ID already used for different parameters")
		}
		return op, 200, nil
	}
	if c.ctx.Err() != nil {
		return Operation{}, 503, errors.New("launcher is stopping")
	}
	if c.busy {
		return Operation{}, 409, errors.New("another operation is in progress")
	}
	switch action {
	case "restart":
	case "rollback":
		if c.state.Previous == nil {
			return Operation{}, 409, errors.New("no previous version")
		}
	case "deploy":
		if !release.ValidVersion(version) {
			return Operation{}, 400, errors.New("invalid version")
		}
		if c.cfg.ReleaseURL == "" || c.cfg.PublicKeyFile == "" {
			return Operation{}, 503, errors.New("release source and verification key are required")
		}
	default:
		return Operation{}, 400, errors.New("unknown operation")
	}
	op := Operation{Actor: actor, ID: id, Action: action, Version: version, Status: "running", Started: time.Now().UTC()}
	s := c.state
	const history = 256
	ops := s.Operations
	if len(ops) >= history {
		ops = ops[len(ops)-history+1:]
	}
	s.Operations = append(append([]Operation(nil), ops...), op)
	if err := c.persist(s); err != nil {
		slog.Error("save operation", "err", err)
		return Operation{}, 500, errors.New("cannot save operation")
	}
	c.state = s
	c.busy = true
	slog.Info("backend operation accepted", "actor", actor, "id", id, "action", action, "version", version)
	c.wg.Add(1)
	go func() { defer c.wg.Done(); c.execute(op, s) }()
	return op, http.StatusAccepted, nil
}

func (c *controller) execute(op Operation, s journal) {
	old := s.Current
	target := old
	if op.Action == "deploy" {
		target = op.Version
	} else if op.Action == "rollback" {
		target = *s.Previous
	}
	var path string
	var err error
	if op.Action == "deploy" {
		ctx, cancel := context.WithTimeout(c.ctx, 5*time.Minute)
		path, err = release.Stage(ctx, c.cfg.ReleaseURL, c.cfg.PublicKeyFile, c.versionsDir, target)
		cancel()
	} else {
		path, err = c.path(target)
	}
	switched := false
	if err == nil && c.ctx.Err() == nil && (target != old || op.Action == "restart" || !c.worker.Ready()) {
		if err = c.stop(); err == nil {
			switched = true
			err = c.start(c.ctx, path, target)
		}
	}
	if err == nil {
		err = c.ctx.Err()
	}
	if err == nil && target != old {
		s.Previous = &old
		s.Current = target
	}
	if err == nil {
		err = c.finish(s, op, nil)
	}
	if err != nil {
		if switched && c.ctx.Err() == nil {
			if stopErr := c.stop(); stopErr != nil {
				err = errors.Join(err, stopErr)
			} else if restoreErr := c.bootVersion(old); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore previous backend: %w", restoreErr))
			}
		}
		c.mu.Lock()
		s = c.state
		c.mu.Unlock()
		if journalErr := c.finish(s, op, err); journalErr != nil {
			slog.Error("cannot persist failed operation", "id", op.ID, "err", journalErr)
		}
	}
	c.mu.Lock()
	c.busy = false
	c.mu.Unlock()
}

func (c *controller) finish(s journal, op Operation, cause error) error {
	now := time.Now().UTC()
	op.Finished = &now
	op.Status = "succeeded"
	if cause != nil {
		op.Status = "failed"
		op.Error = cause.Error()
	}
	s.Operations = append([]Operation(nil), s.Operations...)
	s.Operations[len(s.Operations)-1] = op
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.persist(s)
	if err == nil || cause != nil {
		c.state = s
	}
	slog.Info("backend operation finished", "actor", op.Actor, "id", op.ID, "action", op.Action, "version", op.Version, "status", op.Status, "err", cause)
	return err
}
