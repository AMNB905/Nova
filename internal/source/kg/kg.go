// Package kg ports the Kugou Music Concept (酷狗概念版) source module extracted
// from Songguo-SONG (松果音乐 v1.0.39) to Go.
//
// It covers the whole Kugou business surface used by the client:
//   - dual client editions (concept / standard) sharing one song identity space
//   - song search, album search, artist/album/playlist catalog
//   - playback URL resolution (v5 lite, H5 v5, v6 privileged, legacy) with
//     quality fallback, trial detection and KMR metadata enrichment
//   - KRC / LRC lyrics, word timings and inline translations
//   - comments and replies
//   - QR login (with device registration) and account binding
//   - cloud playlists (list/create/delete/add/remove), liked songs
//   - daily recommendations, daily concept check-in, collected albums,
//     followed artists and VIP state
//
// Routes are mounted under /kg (mirroring the /bd, /qq style modules).
package kg

import (
	"net/http"
	"strings"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
)

const (
	defaultCookieFile = "data/kugou/cookie.txt"
	defaultAdminFile  = "data/kugou/admin_token.txt"
)

// defaultService is the process-wide instance created by Register. It lets the
// admin backend reuse QR login and credential management directly.
var defaultService *service

var rootEndpoints = []string{
	"/api/health", "/api/session", "/api/credentials",
	"/api/search", "/api/search/album",
	"/api/artist/search", "/api/artist", "/api/artist/songs", "/api/artist/albums",
	"/api/album", "/api/album/songs",
	"/api/playlist/search", "/api/playlist/public", "/api/playlist/songs",
	"/api/link", "/api/lyrics",
	"/api/comments", "/api/comments/replies",
	"/api/playlists", "/api/playlist/create", "/api/playlist/delete", "/api/playlist/add", "/api/playlist/remove",
	"/api/like", "/api/daily", "/api/checkin",
	"/api/albums/collected", "/api/album/collect",
	"/api/artists/followed", "/api/artist/follow",
	"/api/qr/create", "/api/qr/check", "/api/qr/image",
}

type service struct {
	client      *http.Client
	kv          cache.KV
	creds       *credStore
	adminFile   string
	catalog     *responseCache
	qr          *qrStore
	commentsMid string

	checkInMu    chan struct{}
	checkInRetry map[string]time.Time
	checkInDone  map[string]bool
}

// Register mounts the Kugou Concept routes under /kg on mux.
func Register(mux *http.ServeMux, d *deps.Deps) {
	s := newService(d)
	defaultService = s
	mux.HandleFunc("/kg", s.handle)
	mux.HandleFunc("/kg/", s.handle)
}

func newService(d *deps.Deps) *service {
	if d == nil {
		d = &deps.Deps{}
	}
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.Default()
	}
	cookieFile := strings.TrimSpace(cfg.Kugou.CookieFile)
	if cookieFile == "" {
		cookieFile = defaultCookieFile
	}
	adminFile := strings.TrimSpace(cfg.Kugou.AdminTokenFile)
	if adminFile == "" {
		adminFile = defaultAdminFile
	}
	s := &service{
		client: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		kv:           d.KV,
		creds:        newCredStore(cookieFile),
		adminFile:    adminFile,
		catalog:      newResponseCache(80, 5*time.Minute),
		qr:           newQRStore(),
		commentsMid:  bigIntFromBytesDecimal(md5Bytes(randomUUIDv4())),
		checkInMu:    make(chan struct{}, 1),
		checkInRetry: make(map[string]time.Time),
		checkInDone:  make(map[string]bool),
	}
	return s
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	for len(p) > 1 && strings.HasSuffix(p, "/") {
		p = p[:len(p)-1]
	}
	if p == "" {
		p = "/"
	}
	switch {
	case p == "/kg":
		p = "/"
	case strings.HasPrefix(p, "/kg/"):
		p = p[len("/kg"):]
	}
	s.route(w, r, p)
}

func (s *service) route(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/" {
		httpx.OK200(w, struct {
			Service   string   `json:"service"`
			Version   int      `json:"version"`
			Edition   string   `json:"edition"`
			Endpoints []string `json:"endpoints"`
		}{"am-kugou", 1, editionFromCookie(s.creds.Cookie()).StoredValue, rootEndpoints})
		return
	}
	if p == "/api/health" || p == "/healthz" {
		s.handleHealth(w)
		return
	}
	if p == "/api/credentials" {
		s.handleCredentials(w, r)
		return
	}
	if p == "/api/logout" {
		s.handleLogout(w, r)
		return
	}
	if p == "/api/qr/image" {
		s.handleQRImage(w, r)
		return
	}
	s.handleAPI(w, r, p)
}

func (s *service) handleHealth(w http.ResponseWriter) {
	sess := s.sessionInfo()
	httpx.OK200(w, struct {
		OK        bool   `json:"ok"`
		LoggedIn  bool   `json:"loggedIn"`
		UserID    string `json:"userId,omitempty"`
		Nickname  string `json:"nickname,omitempty"`
		Edition   string `json:"edition"`
		VIP       bool   `json:"vip"`
		VIPKnown  bool   `json:"vipKnown"`
		VIPType   int    `json:"vipType"`
		CredState string `json:"credentialState"`
	}{
		OK:        true,
		LoggedIn:  sess.LoggedIn,
		UserID:    sess.UserID,
		Nickname:  sess.Nickname,
		Edition:   sess.Edition,
		VIP:       sess.VIPType > 0,
		VIPKnown:  sess.VIPKnown,
		VIPType:   sess.VIPType,
		CredState: s.creds.State(),
	})
}
