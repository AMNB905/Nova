// Package cookie manages process-wide source credentials. Versioned JSON files
// are authoritative when a directory is configured; KV is a compatible cache.
package cookie

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cache"
)

const (
	QQ    = "qqCookie"
	WY    = "wyCookie"
	WYQR  = "wyQrCookie"
	QS    = "qsCookie"
	BD    = "bdCredentials"
	KG    = "kgCookie"
	KGStd = "kgStandardCookie"
)

var ErrPersistence = errors.New("credential persistence failed")

type record struct {
	Format    int    `json:"format"`
	State     string `json:"state"`
	Value     string `json:"value,omitempty"`
	Version   string `json:"version"`
	UpdatedAt int64  `json:"updatedAt"`
}

// Snapshot.Value is secret and must never be included in list or log output.
type Snapshot struct {
	Value     string   `json:"-"`
	Source    string   `json:"source"`
	Version   string   `json:"version"`
	UpdatedAt int64    `json:"updatedAtUnix"`
	Managed   bool     `json:"managed"`
	Persisted bool     `json:"persisted"`
	Warnings  []string `json:"warnings"`
}

type fallback struct {
	source string
	read   func() (string, error)
}

type Store struct {
	kv        cache.KV
	fileDir   string
	configMu  sync.RWMutex
	sourceMu  [7]sync.RWMutex
	defaults  map[string]string
	fallbacks map[string]fallback
}

func New(kv cache.KV, fileDir string) *Store {
	return &Store{kv: kv, fileDir: fileDir, defaults: make(map[string]string), fallbacks: make(map[string]fallback)}
}

func validName(name string) bool {
	switch name {
	case QQ, WY, WYQR, QS, BD, KG, KGStd:
		return true
	}
	return false
}

func (s *Store) sourceLock(name string) *sync.RWMutex {
	index := 0
	switch name {
	case WY:
		index = 1
	case WYQR:
		index = 2
	case QS:
		index = 3
	case BD:
		index = 4
	case KG:
		index = 5
	case KGStd:
		index = 6
	}
	return &s.sourceMu[index]
}

func (s *Store) SetDefault(name, value string) {
	if s == nil || !validName(name) {
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.defaults[name] = value
}

// SetFallback supplies a deployment-specific source (for example a legacy QS
// cookie file). It is only read when no managed override exists.
func (s *Store) SetFallback(name, source string, read func() (string, error)) {
	if s == nil || !validName(name) || read == nil {
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.fallbacks[name] = fallback{source: source, read: read}
}

func (s *Store) key(name string) string        { return "cookie:" + name }
func (s *Store) recordKey(name string) string  { return "cookie:v2:" + name }
func (s *Store) recordPath(name string) string { return filepath.Join(s.fileDir, name+".json") }

// ReadBoundedFile avoids loading arbitrarily large deployment files.
func ReadBoundedFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxSecretBytes*6+4097))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxSecretBytes*6+4096 {
		return nil, fmt.Errorf("%w: file exceeds size limit", ErrInvalid)
	}
	return data, nil
}

func decodeRecord(raw []byte) (record, error) {
	var value record
	if json.Unmarshal(raw, &value) != nil || value.Format != 1 || value.Version == "" || value.UpdatedAt <= 0 || (value.State != "override" && value.State != "reset") {
		return record{}, fmt.Errorf("%w: invalid credential record", ErrPersistence)
	}
	if value.State == "override" && (value.Value == "" || len(value.Value) > MaxSecretBytes) {
		return record{}, fmt.Errorf("%w: invalid credential record", ErrPersistence)
	}
	return value, nil
}

func syntaxValue(name, raw string) (string, error) {
	if name == BD {
		return NormalizeFor(name, raw)
	}
	return normalizeCookie(raw)
}

func (s *Store) defaultLocked(name string) (Snapshot, error) {
	out := Snapshot{Source: "none", Warnings: []string{}}
	s.configMu.RLock()
	value := s.defaults[name]
	f, hasFallback := s.fallbacks[name]
	s.configMu.RUnlock()
	if value != "" {
		out.Source = "config"
	}
	if value == "" {
		if hasFallback {
			var err error
			value, err = f.read()
			if err != nil {
				return out, fmt.Errorf("%w: deployment credential unavailable", ErrPersistence)
			}
			if value != "" {
				out.Source = f.source
			}
		}
	}
	if value == "" {
		return out, nil
	}
	v, err := syntaxValue(name, value)
	if err != nil {
		return out, err
	}
	out.Value, out.Version = v, "configuration"
	return out, nil
}

func (s *Store) fromRecordLocked(name string, value record, persisted bool) (Snapshot, error) {
	out := Snapshot{Source: "managed", Value: value.Value, Version: value.Version, UpdatedAt: value.UpdatedAt, Managed: true, Persisted: persisted, Warnings: []string{}}
	if value.State == "reset" {
		var err error
		out, err = s.defaultLocked(name)
		out.Version, out.UpdatedAt, out.Persisted = value.Version, value.UpdatedAt, persisted
		return out, err
	}
	v, err := NormalizeFor(name, value.Value)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: invalid stored source credential", ErrPersistence)
	}
	out.Value = v
	return out, nil
}

// Resolve returns a credential and provenance. A reset record is a durable
// tombstone: stale KV values or old txt mirrors can never resurrect an override.
func (s *Store) Resolve(ctx context.Context, name string) (Snapshot, error) {
	if s == nil || !validName(name) {
		return Snapshot{}, fmt.Errorf("%w: unknown source or unavailable store", ErrInvalid)
	}
	gate := s.sourceLock(name)
	gate.RLock()
	defer gate.RUnlock()
	return s.resolveLocked(ctx, name)
}

func (s *Store) resolveLocked(ctx context.Context, name string) (Snapshot, error) {
	warnings := []string{}
	if s.fileDir != "" {
		raw, err := ReadBoundedFile(s.recordPath(name))
		if err == nil {
			value, err := decodeRecord(raw)
			if err != nil {
				return Snapshot{}, err
			}
			return s.fromRecordLocked(name, value, true)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, fmt.Errorf("%w: credential file unreadable", ErrPersistence)
		}
	}
	if s.kv != nil {
		if raw, err := s.kv.Get(ctx, s.recordKey(name)); err == nil && raw != "" {
			value, err := decodeRecord([]byte(raw))
			if err != nil {
				return Snapshot{}, err
			}
			return s.fromRecordLocked(name, value, false)
		} else if err != nil && !errors.Is(err, cache.ErrNotFound) {
			warnings = append(warnings, "KV 不可用，使用部署回退值")
		}
		if raw, err := s.kv.Get(ctx, s.key(name)); err == nil && strings.TrimSpace(raw) != "" {
			value, err := syntaxValue(name, raw)
			if err != nil {
				return Snapshot{}, err
			}
			return Snapshot{Value: value, Source: "legacy-kv", Version: "legacy-kv", Warnings: warnings}, nil
		}
	}
	if s.fileDir != "" {
		path := filepath.Join(s.fileDir, name+".txt")
		if raw, err := ReadBoundedFile(path); err == nil && strings.TrimSpace(string(raw)) != "" && !strings.HasPrefix(strings.TrimSpace(string(raw)), "<!--") {
			value, err := syntaxValue(name, string(raw))
			if err != nil {
				return Snapshot{}, err
			}
			version := "legacy-file"
			if st, err := os.Stat(path); err == nil {
				version += ":" + strconv.FormatInt(st.ModTime().UnixNano(), 10)
			}
			return Snapshot{Value: value, Source: "legacy-file", Version: version, Persisted: true, Warnings: warnings}, nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, fmt.Errorf("%w: legacy credential file unreadable", ErrPersistence)
		}
	}
	out, err := s.defaultLocked(name)
	out.Warnings = append(out.Warnings, warnings...)
	return out, err
}

func (s *Store) Get(ctx context.Context, name string) string {
	out, err := s.Resolve(ctx, name)
	if err != nil {
		slog.Warn("credential resolve failed", "source", name, "err", err)
		return ""
	}
	return out.Value
}

func (s *Store) GetRaw(ctx context.Context, name string) (string, int64, bool) {
	out, err := s.Resolve(ctx, name)
	return out.Value, out.UpdatedAt, err == nil && out.Managed
}

// AtomicWriteFile publishes a complete file in the same directory. It never
// removes the previous destination on a failed rename (including on Windows).
func AtomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".credential-*.tmp")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) commitLocked(ctx context.Context, name string, value record) ([]string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: record encoding failed", ErrPersistence)
	}
	warnings := []string{}
	if s.fileDir != "" {
		if err := AtomicWriteFile(s.recordPath(name), raw); err != nil {
			return nil, fmt.Errorf("%w: atomic credential file write failed", ErrPersistence)
		}
	} else if s.kv == nil {
		return nil, fmt.Errorf("%w: no persistence backend", ErrPersistence)
	}
	if s.kv != nil {
		if err := s.kv.Set(ctx, s.recordKey(name), string(raw), 0); err != nil {
			if s.fileDir == "" {
				return nil, fmt.Errorf("%w: KV write failed", ErrPersistence)
			}
			warnings = append(warnings, "KV 同步失败，已持久化至文件并在本实例生效")
		}
		// New readers use the single versioned record; the legacy key is only
		// removed after publishing it, never used to hold a second authority.
		if err := s.kv.Del(ctx, s.key(name)); err != nil {
			warnings = append(warnings, "旧 KV 镜像清理失败，版本记录优先")
		}
	}
	if s.fileDir != "" {
		if err := os.Remove(filepath.Join(s.fileDir, name+".txt")); err != nil && !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, "旧文本镜像清理失败，版本记录优先")
		}
	}
	return warnings, nil
}

func nextRecord(state, value string) (record, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return record{}, fmt.Errorf("%w: version generation failed", ErrPersistence)
	}
	return record{Format: 1, State: state, Value: value, Version: hex.EncodeToString(bytes[:]), UpdatedAt: time.Now().Unix()}, nil
}

func (s *Store) SaveDetailed(ctx context.Context, name, raw string) (Snapshot, error) {
	if s == nil {
		return Snapshot{}, fmt.Errorf("%w: store unavailable", ErrPersistence)
	}
	value, err := NormalizeFor(name, raw)
	if err != nil {
		return Snapshot{}, err
	}
	rec, err := nextRecord("override", value)
	if err != nil {
		return Snapshot{}, err
	}
	gate := s.sourceLock(name)
	gate.Lock()
	defer gate.Unlock()
	warnings, err := s.commitLocked(ctx, name, rec)
	if err != nil {
		return Snapshot{}, err
	}
	out, err := s.fromRecordLocked(name, rec, s.fileDir != "")
	out.Warnings = append(out.Warnings, warnings...)
	return out, err
}

func (s *Store) Save(ctx context.Context, name, raw string) (string, bool) {
	out, err := s.SaveDetailed(ctx, name, raw)
	return out.Value, err == nil
}

func (s *Store) Reset(ctx context.Context, name string) (Snapshot, error) {
	if s == nil || !validName(name) {
		return Snapshot{}, fmt.Errorf("%w: unknown source or unavailable store", ErrInvalid)
	}
	rec, err := nextRecord("reset", "")
	if err != nil {
		return Snapshot{}, err
	}
	gate := s.sourceLock(name)
	gate.Lock()
	defer gate.Unlock()
	warnings, err := s.commitLocked(ctx, name, rec)
	if err != nil {
		return Snapshot{}, err
	}
	out, err := s.fromRecordLocked(name, rec, s.fileDir != "")
	out.Warnings = append(out.Warnings, warnings...)
	if err != nil {
		out.Value = ""
		out.Warnings = append(out.Warnings, "管理覆盖已清除，但部署回退值不可用；请修正部署凭据")
		return out, nil
	}
	return out, nil
}

func (s *Store) Delete(ctx context.Context, name string) { _, _ = s.Reset(ctx, name) }

// Sync converges every durable credential so a save that happened while KV was
// unavailable cannot leave the deployment on an outdated value. The newest
// record wins, both mirrors are rewritten, and legacy raw keys (which take over
// whenever a versioned record is missing) are removed.
func (s *Store) Sync(ctx context.Context) []error {
	if s == nil {
		return nil
	}
	var errs []error
	for _, name := range []string{QQ, WY, WYQR, QS, BD} {
		if err := s.syncOne(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errs
}

func (s *Store) syncOne(ctx context.Context, name string) error {
	gate := s.sourceLock(name)
	gate.Lock()
	defer gate.Unlock()

	var fileRec *record
	if s.fileDir != "" {
		raw, err := ReadBoundedFile(s.recordPath(name))
		if err == nil {
			value, err := decodeRecord(raw)
			if err != nil {
				return err
			}
			fileRec = &value
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: credential file unreadable", ErrPersistence)
		}
	}
	if s.kv == nil {
		return nil
	}
	var kvRec *record
	if raw, err := s.kv.Get(ctx, s.recordKey(name)); err == nil && raw != "" {
		value, err := decodeRecord([]byte(raw))
		if err != nil {
			return err
		}
		kvRec = &value
	} else if err != nil && !errors.Is(err, cache.ErrNotFound) {
		return fmt.Errorf("%w: KV unavailable", ErrPersistence)
	}

	var winner *record
	switch {
	case fileRec != nil && kvRec != nil:
		if fileRec.UpdatedAt >= kvRec.UpdatedAt {
			winner = fileRec
		} else {
			winner = kvRec
		}
	case fileRec != nil:
		winner = fileRec
	case kvRec != nil:
		winner = kvRec
	default:
		return nil
	}
	raw, err := json.Marshal(*winner)
	if err != nil {
		return fmt.Errorf("%w: record encoding failed", ErrPersistence)
	}
	if s.fileDir != "" && (fileRec == nil || *fileRec != *winner) {
		if err := AtomicWriteFile(s.recordPath(name), raw); err != nil {
			return fmt.Errorf("%w: credential file write failed", ErrPersistence)
		}
	}
	if kvRec == nil || *kvRec != *winner {
		if err := s.kv.Set(ctx, s.recordKey(name), string(raw), 0); err != nil {
			return fmt.Errorf("%w: KV write failed", ErrPersistence)
		}
	}
	// Only a versioned record may remove the legacy mirrors; without one they
	// stay because they are the deployment's only source.
	if err := s.kv.Del(ctx, s.key(name)); err != nil {
		return fmt.Errorf("%w: legacy KV cleanup failed", ErrPersistence)
	}
	if s.fileDir != "" {
		if err := os.Remove(filepath.Join(s.fileDir, name+".txt")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: legacy file cleanup failed", ErrPersistence)
		}
	}
	return nil
}
