package ops

import (
	"errors"
	"io"
	"mime"
	"net/http"

	"ammusic/internal/vwbundle"
)

const maxVisualizerWebUpload = vwbundle.MaxUpload

// handleVisualizerWebBundle receives a zip produced by nova lyric MV tooling and delegates
// validation and atomic publishing to internal/vwbundle (stored under DataDir/visualizer-web).
func (h *apiHandler) handleVisualizerWebBundle(w http.ResponseWriter, r *http.Request) {
	if !apiMethod(w, r, http.MethodPost) {
		return
	}
	if h.dataDir == "" {
		apiError(w, http.StatusServiceUnavailable, "visualizer-web directory is not configured")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/zip" && mediaType != "application/x-zip-compressed" && mediaType != "application/octet-stream") {
		apiError(w, http.StatusUnsupportedMediaType, "expected application/zip body")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVisualizerWebUpload+1))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			apiError(w, http.StatusRequestEntityTooLarge, "visualizer-web bundle exceeds 32 MB")
		} else {
			apiError(w, http.StatusBadRequest, "could not read visualizer-web bundle")
		}
		return
	}
	if len(body) == 0 {
		apiError(w, http.StatusBadRequest, "empty visualizer-web bundle")
		return
	}
	if len(body) > maxVisualizerWebUpload {
		apiError(w, http.StatusRequestEntityTooLarge, "visualizer-web bundle exceeds 32 MB")
		return
	}
	h.uploadMu.Lock()
	result, err := vwbundle.Publish(h.dataDir, body)
	h.uploadMu.Unlock()
	if err != nil {
		code, message := vwbundle.Status(err)
		apiError(w, code, message)
		return
	}
	apiJSON(w, http.StatusOK, map[string]any{
		"status":            "published",
		"version":           result.Version,
		"revision":          result.Revision,
		"modeCount":         result.ModeCount,
		"files":             result.Files,
		"bytes":             result.Bytes,
		"uncompressedBytes": result.UncompressedBytes,
		"sha256":            result.SHA256,
		"url":               appBaseURL + "/visualizer-web/",
		"manifestUrl":       appBaseURL + "/visualizer-web/nova/manifest.json",
		"previousBackedUp":  result.PreviousBackedUp,
	})
}
