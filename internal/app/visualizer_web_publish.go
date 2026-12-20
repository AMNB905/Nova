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
	"time"

	"ammusic/internal/httpx"
	"ammusic/internal/vwbundle"
)

const visualizerWebPublishPath = "/v1/visualizer-web-bundle"

// handleVisualizerWebPublish accepts signed visualizer-web bundle uploads directly on the
// worker port, mirroring the MV bundle publish path for environments where the launcher
// process has not been upgraded yet.
func (a *App) handleVisualizerWebPublish(w http.ResponseWriter, r *http.Request) {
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
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "visualizer-web publishing is not configured"})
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
	canonical := strings.Join([]string{r.Method, visualizerWebPublishPath, tsRaw, nonce, bodyHash}, "\n")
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

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, vwbundle.MaxUpload+1))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			httpx.JSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "visualizer-web bundle exceeds 32 MB"})
		} else {
			httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "could not read visualizer-web bundle"})
		}
		return
	}
	if len(body) == 0 {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "empty visualizer-web bundle"})
		return
	}
	if len(body) > vwbundle.MaxUpload {
		httpx.JSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "visualizer-web bundle exceeds 32 MB"})
		return
	}
	sum := sha256.Sum256(body)
	actualHash := hex.EncodeToString(sum[:])
	if !hmac.Equal([]byte(actualHash), []byte(bodyHash)) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "body sha256 does not match X-Ops-Content-SHA256"})
		return
	}

	a.mvPublish.mu.Lock()
	result, err := vwbundle.Publish(a.cfg.DataDir, body)
	a.mvPublish.mu.Unlock()
	if err != nil {
		code, message := vwbundle.Status(err)
		httpx.JSON(w, code, map[string]string{"error": message})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"status":            "published",
		"version":           result.Version,
		"revision":          result.Revision,
		"modeCount":         result.ModeCount,
		"files":             result.Files,
		"bytes":             result.Bytes,
		"uncompressedBytes": result.UncompressedBytes,
		"sha256":            result.SHA256,
		"url":               "https://music.xiaorou.top/visualizer-web/",
		"manifestUrl":       "https://music.xiaorou.top/visualizer-web/nova/manifest.json",
		"previousBackedUp":  result.PreviousBackedUp,
	})
}
