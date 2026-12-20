package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/mvbundle"
)

const (
	mvPublishPath     = "/v1/mv-bundle"
	mvPublishWindow   = 300 * time.Second
	mvPublishNonceTTL = 600
)

// mvPublisher guards the worker-side MV bundle publish endpoint. The launcher process
// (ops.xiaorou.top) stays on older binaries until manually upgraded, so the worker also
// accepts signed bundle uploads directly on the public backend port with the same HMAC
// token scheme as the management API.
type mvPublisher struct {
	mu      sync.Mutex // serializes publishes
	nonceMu sync.Mutex
	nonces  map[string]int64
}

func newMVPublish() *mvPublisher {
	return &mvPublisher{nonces: make(map[string]int64)}
}

func (p *mvPublisher) acceptNonce(nonce string, now int64) bool {
	p.nonceMu.Lock()
	defer p.nonceMu.Unlock()
	if exp, ok := p.nonces[nonce]; ok && exp > now {
		return false
	}
	if len(p.nonces) > 8192 {
		for k, v := range p.nonces {
			if v <= now {
				delete(p.nonces, k)
			}
		}
	}
	p.nonces[nonce] = now + mvPublishNonceTTL
	return true
}

func (a *App) handleMVPublish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpx.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	token := ""
	if a != nil && a.cfg != nil {
		token = strings.TrimSpace(a.cfg.Management.Token)
	}
	if len(token) < 32 || a.mvPublish == nil {
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "mv publishing is not configured"})
		return
	}

	tsRaw := r.Header.Get("X-Ops-Timestamp")
	nonce := r.Header.Get("X-Ops-Nonce")
	sigRaw := strings.ToLower(r.Header.Get("X-Ops-Signature"))
	bodyHash := strings.ToLower(r.Header.Get("X-Ops-Content-SHA256"))
	if !validMVTimestamp(tsRaw) || !validMVNonce(nonce) || !isHex64(sigRaw) || !isHex64(bodyHash) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid X-Ops-* signature headers"})
		return
	}
	ts, _ := strconv.ParseInt(tsRaw, 10, 64)
	now := time.Now().Unix()
	if diff := now - ts; diff > int64(mvPublishWindow.Seconds()) || diff < -int64(mvPublishWindow.Seconds()) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "X-Ops-Timestamp outside allowed window"})
		return
	}
	canonical := strings.Join([]string{r.Method, mvPublishPath, tsRaw, nonce, bodyHash}, "\n")
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(canonical))
	wantSig := mac.Sum(nil)
	gotSig, err := hex.DecodeString(sigRaw)
	if err != nil || subtle.ConstantTimeCompare(gotSig, wantSig) != 1 {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	if !a.mvPublish.acceptNonce(nonce, now) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "replayed X-Ops-Nonce"})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mvbundle.MaxUpload+1))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			httpx.JSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "mv bundle exceeds 16 MB"})
		} else {
			httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "could not read mv bundle"})
		}
		return
	}
	if len(body) == 0 {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "empty mv bundle"})
		return
	}
	if len(body) > mvbundle.MaxUpload {
		httpx.JSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "mv bundle exceeds 16 MB"})
		return
	}
	sum := sha256.Sum256(body)
	actualHash := hex.EncodeToString(sum[:])
	if !hmac.Equal([]byte(actualHash), []byte(bodyHash)) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "body sha256 does not match X-Ops-Content-SHA256"})
		return
	}

	a.mvPublish.mu.Lock()
	result, err := mvbundle.Publish(a.cfg.DataDir, body)
	a.mvPublish.mu.Unlock()
	if err != nil {
		code, message := mvbundle.Status(err)
		httpx.JSON(w, code, map[string]string{"error": message})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"status":            "published",
		"version":           result.Version,
		"effectCount":       result.EffectCount,
		"files":             result.Files,
		"bytes":             result.Bytes,
		"uncompressedBytes": result.UncompressedBytes,
		"sha256":            result.SHA256,
		"url":               "https://music.xiaorou.top/mv/",
		"playerUrl":         "https://music.xiaorou.top/mv/player.html",
		"manifestUrl":       "https://music.xiaorou.top/mv/manifest.json",
		"previousBackedUp":  result.PreviousBackedUp,
	})
}

func validMVTimestamp(raw string) bool {
	if raw == "" || len(raw) > 12 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

func validMVNonce(nonce string) bool {
	if len(nonce) < 8 || len(nonce) > 64 {
		return false
	}
	for i := 0; i < len(nonce); i++ {
		c := nonce[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
