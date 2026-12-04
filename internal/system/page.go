package system

import (
	_ "embed"
	"net/http"
	"os"
	"path/filepath"
)

//go:embed web/admin.html
var defaultAdminHTML []byte

//go:embed web/performance.html
var defaultPerformanceHTML []byte

func (s *srv) performancePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(defaultPerformanceHTML)
}

// adminPage serves /System/admin.php. A deployment-provided page at
// <DataDir>/system/admin.html wins; otherwise the embedded functional page is
// used. The legacy admin.php body is never read from the PHP tree because it
// talks to PHP-only endpoints.
func (s *srv) adminPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body := defaultAdminHTML
	if custom, err := os.ReadFile(filepath.Join(s.dir, "admin.html")); err == nil && len(custom) > 0 {
		body = custom
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}
