package bd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Credentials is the on-disk credential record (data/bodian/credentials.json in
// the Node deployment). devId is omitted when empty, exactly like
// JSON.stringify dropping an undefined value.
type Credentials struct {
	UID       string `json:"uid"`
	Token     string `json:"token"`
	DevID     string `json:"devId,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// credStore hot-reloads credentials.json using an mtime cache, like
// getCreds() in bodian-server.mjs, and is safe for concurrent use.
type credStore struct {
	path string

	mu     sync.RWMutex
	cached *Credentials
	mtime  int64
}

func newCredStore(path string) *credStore { return &credStore{path: path} }

// Creds returns the current credentials or nil when the file is missing or
// unusable (uid/token empty).
func (s *credStore) Creds() *Credentials {
	s.mu.RLock()
	cached, cachedMtime := s.cached, s.mtime
	s.mu.RUnlock()

	st, err := os.Stat(s.path)
	if err != nil {
		s.mu.Lock()
		s.cached, s.mtime = nil, 0
		s.mu.Unlock()
		return nil
	}
	mtime := st.ModTime().UnixNano()
	if cached != nil && mtime == cachedMtime {
		return cached
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	st, err = os.Stat(s.path)
	if err != nil {
		s.cached, s.mtime = nil, 0
		return nil
	}
	mtime = st.ModTime().UnixNano()
	if s.cached != nil && mtime == s.mtime {
		return s.cached
	}
	c := loadCredFile(s.path)
	s.cached, s.mtime = c, mtime
	return c
}

// invalidate drops the cache; the next Creds() call re-stats the file.
func (s *credStore) invalidate() {
	s.mu.Lock()
	s.cached, s.mtime = nil, 0
	s.mu.Unlock()
}

func loadCredFile(path string) *Credentials {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil
	}
	if !truthy(m["uid"]) || !truthy(m["token"]) {
		return nil
	}
	return &Credentials{
		UID:       asString(m["uid"]),
		Token:     asString(m["token"]),
		DevID:     asString(m["devId"]),
		UpdatedAt: asString(m["updatedAt"]),
	}
}

// stamp mirrors new Date().toISOString().replace(/[:.]/g, "-").
func stamp(t time.Time) string {
	return strings.NewReplacer(":", "-", ".", "-").Replace(t.UTC().Format("2006-01-02T15:04:05.000Z"))
}

// Save writes the credential file, keeping up to 10 timestamped backups of the
// previous contents. Backup failures are ignored (as in the JS try/catch).
func (s *credStore) Save(c *Credentials, now time.Time) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(s.path); err == nil {
		if data, rerr := os.ReadFile(s.path); rerr == nil {
			backup := filepath.Join(dir, "credentials-"+stamp(now)+".json")
			_ = os.WriteFile(backup, data, 0o644)
		}
	}
	if entries, err := os.ReadDir(dir); err == nil {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "credentials-") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for len(names) > 10 {
			_ = os.Remove(filepath.Join(dir, names[0]))
			names = names[1:]
		}
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path, raw, 0o644); err != nil {
		return err
	}
	s.invalidate()
	return nil
}
