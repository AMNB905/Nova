package bd

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cookie"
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
	path    string
	managed *cookie.Store

	mu     sync.RWMutex
	cached *Credentials
	mtime  int64
}

func newCredStore(path string) *credStore {
	if strings.TrimSpace(path) == "" {
		path = defaultCredFile
	}
	s := &credStore{path: path, managed: cookie.New(nil, path+".managed")}
	s.managed.SetFallback(cookie.BD, "deployment-file", func() (string, error) {
		value := s.baseCreds()
		if value == nil {
			return "", nil
		}
		raw, err := json.Marshal(cookie.BodianSecret{UID: value.UID, Token: value.Token, DevID: value.DevID})
		return string(raw), err
	})
	return s
}

// Creds resolves the same managed record used by the System adapter. The
// original deployment file remains the fallback restored by ResetCredentials.
func (s *credStore) Creds() *Credentials {
	out, err := s.managed.Resolve(context.Background(), cookie.BD)
	if err != nil || out.Value == "" {
		return nil
	}
	var value Credentials
	if json.Unmarshal([]byte(out.Value), &value) != nil {
		return nil
	}
	if out.Managed {
		value.UpdatedAt = time.Unix(out.UpdatedAt, 0).UTC().Format(time.RFC3339)
	} else if baseline := s.baseCreds(); baseline != nil {
		value.UpdatedAt = baseline.UpdatedAt
	}
	return &value
}

// baseCreds hot-reloads the legacy deployment file.
func (s *credStore) baseCreds() *Credentials {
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
	raw, err := cookie.ReadBoundedFile(path)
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

// Save publishes a managed override; it never truncates the deployment file.
func (s *credStore) Save(c *Credentials, now time.Time) error {
	if c == nil {
		return cookie.ErrInvalid
	}
	raw, err := json.Marshal(cookie.BodianSecret{UID: c.UID, Token: c.Token, DevID: c.DevID})
	if err != nil {
		return err
	}
	_, err = s.managed.SaveDetailed(context.Background(), cookie.BD, string(raw))
	return err
}

// CredentialSnapshot exposes provenance plus a JSON secret to the admin adapter.
// Value must only be included in the explicitly authenticated get action.
func CredentialSnapshot(ctx context.Context, path string) (cookie.Snapshot, error) {
	return newCredStore(path).managed.Resolve(ctx, cookie.BD)
}

func SaveCredentials(ctx context.Context, path, raw string) (cookie.Snapshot, error) {
	return newCredStore(path).managed.SaveDetailed(ctx, cookie.BD, raw)
}

func ResetCredentials(ctx context.Context, path string) (cookie.Snapshot, error) {
	return newCredStore(path).managed.Reset(ctx, cookie.BD)
}
