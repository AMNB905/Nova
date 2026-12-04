package rooms

import (
	"embed"
	"encoding/json"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

// The room page is the original single-file PHP page (room/index.php) with its
// four PHP blocks replaced by template values. It is fully self-contained
// (inline CSS/JS, no external assets), so nothing else needs to be copied.
//
//go:embed web/room.html
var roomAssets embed.FS

type roomPageData struct {
	Base   string
	Room   string
	Origin string
}

var roomPageTmpl *template.Template

func (h *handler) loadPage() error {
	if roomPageTmpl != nil {
		return nil
	}
	raw, err := roomAssets.ReadFile("web/room.html")
	if err != nil {
		return err
	}
	t, err := template.New("room").Parse(string(raw))
	if err != nil {
		return err
	}
	roomPageTmpl = t
	return nil
}

var digitsRe = regexp.MustCompile(`[^0-9]`)

// roomHandler serves /room/ and /room/index.php (the web listen-together page).
func (h *handler) roomHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if roomPageTmpl == nil {
		http.Error(w, "room page unavailable", http.StatusInternalServerError)
		return
	}
	roomID := digitsRe.ReplaceAllString(r.URL.Query().Get("r"), "")
	origin := ""
	if host := requestHost(r); host != "" {
		origin = requestScheme(r) + "://" + host
	}
	base, _ := json.Marshal(h.publicBase(r))
	room, _ := json.Marshal(roomID)
	originJSON, _ := json.Marshal(origin)

	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("X-Robots-Tag", "noindex")
	hd.Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	hd.Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = roomPageTmpl.Execute(w, roomPageData{Base: string(base), Room: string(room), Origin: string(originJSON)})
}

var voiceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\-]*$`)

// voiceHandler serves voice recordings from <DataDir>/voice.
func (h *handler) voiceHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/voice/")), "/")
	if name == "" || !voiceNameRe.MatchString(name) || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(h.voiceDir, name)
	if !strings.HasPrefix(filepath.Clean(full), filepath.Clean(h.voiceDir)+string(os.PathSeparator)) {
		http.NotFound(w, r)
		return
	}
	st, err := os.Stat(full)
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, full)
}
