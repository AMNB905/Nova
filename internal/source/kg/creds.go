package kg

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxCredentialBytes = 64 << 10

// credStore persists the Kugou cookie at a single deployment file so the same
// value survives restarts and is hot-reloaded on every request.
type credStore struct {
	path string
	mu   sync.Mutex
}

func newCredStore(path string) *credStore {
	return &credStore{path: path}
}

func (c *credStore) Cookie() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c == nil || c.path == "" {
		return ""
	}
	fi, err := os.Stat(c.path)
	if err != nil || fi.Size() > maxCredentialBytes {
		return ""
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return ""
	}
	value := strings.TrimSpace(string(raw))
	// A JSON object is accepted for convenience: {"cookie":"..."}.
	if strings.HasPrefix(value, "{") {
		if obj, ok := decodeJSONObject([]byte(value)); ok {
			value = strings.TrimSpace(jFirstText(obj, "cookie"))
		}
	}
	return value
}

func (c *credStore) State() string {
	if c.Cookie() == "" {
		return "missing"
	}
	return "loaded"
}

func (c *credStore) Save(cookie string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == "" {
		return errors.New("凭证文件路径未配置")
	}
	if len(cookie) > maxCredentialBytes {
		return errors.New("凭证内容过大")
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	if old, err := os.ReadFile(c.path); err == nil && len(old) > 0 {
		backup := c.path + ".bak-" + time.Now().Format("20060102-150405")
		_ = os.WriteFile(backup, old, 0o600)
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(cookie), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

func (c *credStore) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == "" {
		return nil
	}
	err := os.Remove(c.path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// FileInfo reports the persisted cookie file metadata.
func (c *credStore) FileInfo() (bool, int64, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c == nil || c.path == "" {
		return false, 0, time.Time{}
	}
	fi, err := os.Stat(c.path)
	if err != nil || fi.IsDir() {
		return false, 0, time.Time{}
	}
	return true, fi.Size(), fi.ModTime()
}
