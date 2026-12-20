package ops

import (
	"errors"
	"io"
	"mime"
	"net/http"

	"ammusic/internal/mvbundle"
)

const maxMVUpload = mvbundle.MaxUpload

// handleMVBundle receives a zip produced by lyric-mv `npm run pack:cloud`, then delegates
// validation and atomic publishing to internal/mvbundle (stored under DataDir/mv).
func (h *apiHandler) handleMVBundle(w http.ResponseWriter, r *http.Request) {
	if !apiMethod(w, r, http.MethodPost) {
		return
	}
	if h.dataDir == "" {
		apiError(w, http.StatusServiceUnavailable, "mv directory is not configured")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/zip" && mediaType != "application/x-zip-compressed" && mediaType != "application/octet-stream") {
		apiError(w, http.StatusUnsupportedMediaType, "expected application/zip body")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMVUpload+1))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			apiError(w, http.StatusRequestEntityTooLarge, "mv bundle exceeds 16 MB")
		} else {
			apiError(w, http.StatusBadRequest, "could not read mv bundle")
		}
		return
	}
	if len(body) == 0 {
		apiError(w, http.StatusBadRequest, "empty mv bundle")
		return
	}
	if len(body) > maxMVUpload {
		apiError(w, http.StatusRequestEntityTooLarge, "mv bundle exceeds 16 MB")
		return
	}
	h.uploadMu.Lock()
	result, err := mvbundle.Publish(h.dataDir, body)
	h.uploadMu.Unlock()
	if err != nil {
		code, message := mvbundle.Status(err)
		apiError(w, code, message)
		return
	}
	apiJSON(w, http.StatusOK, map[string]any{
		"status":            "published",
		"version":           result.Version,
		"effectCount":       result.EffectCount,
		"files":             result.Files,
		"bytes":             result.Bytes,
		"uncompressedBytes": result.UncompressedBytes,
		"sha256":            result.SHA256,
		"url":               appBaseURL + "/mv/",
		"playerUrl":         appBaseURL + "/mv/player.html",
		"manifestUrl":       appBaseURL + "/mv/manifest.json",
		"previousBackedUp":  result.PreviousBackedUp,
	})
}
