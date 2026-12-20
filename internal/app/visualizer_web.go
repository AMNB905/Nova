package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// serveVisualizerWeb serves the cloud-hosted original Folia visualizer-web bundle from
// data/visualizer-web. Nova downloads packs listed in nova/manifest.json on demand and
// serves its local cache to the WebView; this endpoint is the source of truth.
func (a *App) serveVisualizerWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a == nil || a.cfg == nil || a.cfg.DataDir == "" {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/visualizer-web/")
	if strings.HasSuffix(r.URL.Path, "/") {
		if rel != "" {
			http.NotFound(w, r)
			return
		}
		rel = "index.html"
	}
	clean, ok := cleanMVPath(rel)
	if !ok {
		http.NotFound(w, r)
		return
	}
	root := filepath.Join(a.cfg.DataDir, "visualizer-web")
	target := filepath.Join(root, filepath.FromSlash(clean))
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(target)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Header().Set("Content-Type", visualizerWebContentType(clean))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", visualizerWebCacheControl(clean))
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}

func visualizerWebContentType(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.HasSuffix(lower, ".html"), strings.HasSuffix(lower, ".htm"):
		return "text/html; charset=utf-8"
	case strings.HasSuffix(lower, ".js"), strings.HasSuffix(lower, ".mjs"):
		return "text/javascript; charset=utf-8"
	case strings.HasSuffix(lower, ".css"):
		return "text/css; charset=utf-8"
	case strings.HasSuffix(lower, ".json"):
		return "application/json; charset=utf-8"
	case strings.HasSuffix(lower, ".zip"):
		return "application/zip"
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	case strings.HasSuffix(lower, ".svg"):
		return "image/svg+xml"
	case strings.HasSuffix(lower, ".woff2"):
		return "font/woff2"
	case strings.HasSuffix(lower, ".woff"):
		return "font/woff"
	case strings.HasSuffix(lower, ".mp3"):
		return "audio/mpeg"
	case strings.HasSuffix(lower, ".wav"):
		return "audio/wav"
	case strings.HasSuffix(lower, ".ogg"):
		return "audio/ogg"
	default:
		return "application/octet-stream"
	}
}

func visualizerWebCacheControl(rel string) string {
	switch {
	case strings.HasPrefix(rel, "assets/"), strings.HasPrefix(rel, "nova/packs/"):
		return "public, max-age=31536000, immutable"
	case strings.HasPrefix(rel, "nova/previews/"):
		return "public, max-age=3600"
	case strings.HasSuffix(strings.ToLower(rel), ".jpg"),
		strings.HasSuffix(strings.ToLower(rel), ".png"),
		strings.HasSuffix(strings.ToLower(rel), ".webp"),
		strings.HasSuffix(strings.ToLower(rel), ".svg"):
		return "public, max-age=3600"
	default:
		return "no-cache"
	}
}
