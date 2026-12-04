// Package cookie implements the音源 cookie override store used by qq/wy/sy.
// In the PHP backend the authoritative copy lives in System/data/cookies.php;
// here it lives in Redis (or the in-process KV fallback) with an optional
// plain-text file fallback for hand-edited deployments.
package cookie

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"ammusic/internal/cache"
)

const (
	QQ   = "qqCookie"
	WY   = "wyCookie"
	WYQR = "wyQrCookie"
)

type Store struct {
	kv       cache.KV
	fileDir  string
	defaults map[string]string
}

func New(kv cache.KV, fileDir string) *Store {
	return &Store{kv: kv, fileDir: fileDir, defaults: map[string]string{}}
}

// SetDefault supplies a value used when neither KV nor the file has one.
func (s *Store) SetDefault(name, value string) {
	if s != nil && value != "" {
		s.defaults[name] = value
	}
}

// Normalize mirrors System/CookieStore.php::cookieNormalizeText. It returns
// "" when no valid k=v pair is present.
func Normalize(raw string) string {
	text := strings.TrimPrefix(raw, "\xEF\xBB\xBF")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.Trim(text, " \t\n\"'")
	lines := strings.Split(text, "\n")
	pairs := make([]string, 0, 8)
	index := map[string]int{}
	set := func(k, v string) {
		k = strings.TrimSpace(k)
		if k == "" {
			return
		}
		if i, ok := index[k]; ok {
			pairs[i] = k + "=" + v
			return
		}
		index[k] = len(pairs)
		pairs = append(pairs, k+"="+v)
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.Contains(line, ";") {
			for _, part := range strings.Split(line, ";") {
				part = strings.TrimSpace(part)
				if i := strings.IndexByte(part, '='); i > 0 {
					set(part[:i], strings.TrimSpace(part[i+1:]))
				}
			}
			continue
		}
		if i := strings.IndexByte(line, '='); i > 0 {
			set(line[:i], strings.TrimSpace(line[i+1:]))
			continue
		}
		fields := strings.Fields(line)
		if n := len(fields); n >= 6 && fields[n-2] != "" {
			set(fields[n-2], fields[n-1])
		}
	}
	return strings.Join(pairs, "; ")
}

// Mask mirrors the admin panel display.
func Mask(v string) string {
	if v == "" {
		return ""
	}
	if len(v) <= 12 {
		return strings.Repeat("*", len(v))
	}
	return v[:8] + "******" + v[len(v)-4:]
}

func (s *Store) key(name string) string { return "cookie:" + name }

// Get returns the normalized cookie. Sources in order: KV, hand-edited file.
// Non-empty file values are absorbed into KV, like the PHP txt fallback.
func (s *Store) Get(ctx context.Context, name string) string {
	if s == nil {
		return ""
	}
	if v, err := s.kv.Get(ctx, s.key(name)); err == nil && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if s.fileDir != "" {
		path := filepath.Join(s.fileDir, name+".txt")
		if b, err := os.ReadFile(path); err == nil {
			if v := Normalize(string(b)); v != "" && !strings.HasPrefix(strings.TrimSpace(string(b)), "<!--") {
				_ = s.kv.Set(ctx, s.key(name), v, 0)
				return v
			}
		}
	}
	if v := s.defaults[name]; v != "" {
		return v
	}
	return ""
}

// GetRaw returns the stored value without the file fallback, plus updatedAt.
func (s *Store) GetRaw(ctx context.Context, name string) (string, int64, bool) {
	if s == nil {
		return "", 0, false
	}
	v, err := s.kv.Get(ctx, s.key(name))
	if err != nil || v == "" {
		return "", 0, false
	}
	return v, 0, true
}

// Save normalizes and stores the cookie, best-effort writing the txt mirror.
func (s *Store) Save(ctx context.Context, name, raw string) (string, bool) {
	v := Normalize(raw)
	if v == "" {
		return "", false
	}
	if err := s.kv.Set(ctx, s.key(name), v, 0); err != nil {
		return "", false
	}
	if s.fileDir != "" {
		_ = os.MkdirAll(s.fileDir, 0o775)
		_ = os.WriteFile(filepath.Join(s.fileDir, name+".txt"), []byte(v), 0o644)
	}
	return v, true
}

func (s *Store) Delete(ctx context.Context, name string) {
	_ = s.kv.Del(ctx, s.key(name))
	if s.fileDir != "" {
		_ = os.Remove(filepath.Join(s.fileDir, name+".txt"))
	}
}
