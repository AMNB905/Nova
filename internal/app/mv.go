package app

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// serveMV serves the cloud-hosted Lyric MV static bundle from data/mv.
//
// Layout (produced by lyric-mv's `npm run pack:cloud`):
//   - data/mv/index.html          effect gallery / workbench
//   - data/mv/player.html         embeddable WebView player for Nova
//   - data/mv/manifest.json       effect catalog (ids, hashes, sizes, previews)
//   - data/mv/effects/*.js        one self-contained ES module per effect (hashed filenames)
//   - data/mv/previews/*.jpg      effect thumbnails
//
// The handler is deliberately explicit about MIME types and caching: Windows hosts often map
// .js to text/plain, which would break ES module loading in the WebView.
func (a *App) serveMV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a == nil || a.cfg == nil || a.cfg.DataDir == "" {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/mv/")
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
	root := filepath.Join(a.cfg.DataDir, "mv")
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

	// Nova App 的本地歌词 MV 壳页面从 appassets 域名读取云端清单与效果脚本，需要允许跨域
	// GET；资源本身是公开静态内容，不含任何用户数据。
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Header().Set("Content-Type", mvContentType(clean))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", mvCacheControl(clean))
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}

// cleanMVPath validates a request path relative to data/mv and rejects traversal,
// hidden files and raw backslashes.
func cleanMVPath(rel string) (string, bool) {
	if rel == "" || strings.ContainsAny(rel, "\\:\x00") || strings.HasPrefix(rel, "/") {
		return "", false
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned != rel || strings.HasPrefix(cleaned, "../") || cleaned == ".." || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	for _, segment := range strings.Split(cleaned, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") {
			return "", false
		}
	}
	return cleaned, true
}

func mvContentType(rel string) string {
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
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	case strings.HasSuffix(lower, ".svg"):
		return "image/svg+xml"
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

func mvCacheControl(rel string) string {
	switch {
	case strings.HasPrefix(rel, "effects/"), strings.HasPrefix(rel, "assets/"):
		// Content-addressed filenames: safe to cache forever; a new build ships new names.
		return "public, max-age=31536000, immutable"
	case strings.HasSuffix(strings.ToLower(rel), ".jpg"), strings.HasSuffix(strings.ToLower(rel), ".png"), strings.HasSuffix(strings.ToLower(rel), ".webp"):
		return "public, max-age=3600"
	default:
		// HTML/JSON must always be revalidated so manifest updates and new player versions land.
		return "no-cache"
	}
}
