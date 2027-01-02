// Package kg ports the Kugou Music (酷狗音乐 /kugou) and Kugou Music Concept
// (酷狗概念版 /kg) source modules extracted from Songguo-SONG (松果音乐 v1.0.39)
// to Go. Both modules share one implementation and one song identity space; each
// mount keeps its own credential file and client protocol parameters.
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
//   - daily recommendations, daily concept check-in (with server-side
//     automatic daily claiming), collected albums, followed artists and VIP state
//
// Routes are mounted under /kg (酷狗概念版) and /kugou (酷狗音乐).
package kg

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/httpx"
)

const (
	defaultCookieFile         = "data/kugou/cookie.txt"
	defaultStandardCookieFile = "data/kugou/cookie_standard.txt"
	defaultAdminFile          = "data/kugou/admin_token.txt"
)

// defaultServices holds the process-wide instances created by Register. It lets
// the admin backend reuse QR login and credential management directly.
var (
	defaultServicesMu sync.RWMutex
	defaultServices   = map[string]*service{}
)

var rootEndpoints = []string{
	"/api/health", "/api/session", "/api/credentials",
	"/api/search", "/api/search/album",
	"/api/artist/search", "/api/artist", "/api/artist/songs", "/api/artist/albums",
	"/api/album", "/api/album/songs",
	"/api/playlist/search", "/api/playlist/public", "/api/playlist/import", "/api/playlist/songs",
	"/api/link", "/api/lyrics", "/api/climax", "/api/encyclopedia",
	"/api/comments", "/api/comments/replies",
	"/api/playlists", "/api/playlist/create", "/api/playlist/delete", "/api/playlist/add", "/api/playlist/remove",
	"/api/like", "/api/daily", "/api/feed", "/api/theme", "/api/checkin", "/api/checkin/status",
	"/api/albums/collected", "/api/album/collect",
	"/api/artists/followed", "/api/artist/follow",
	"/api/qr/create", "/api/qr/check", "/api/qr/image",
	"/api/recognize", "/api/recognize/v1", "/api/recognize/v2", "/api/recognize/second",
	"/api/rank/list", "/api/rank/info", "/api/rank/song", "/api/rank/songs", "/api/rank/vols",
	"/api/recommend/playlists",
	"/api/history/list", "/api/history/version",
	"/api/music/ext", "/api/music/ext_info", "/api/link/recognize",
}

type service struct {
	client      *http.Client
	kv          cache.KV
	creds       *credStore
	adminFile   string
	catalog     *responseCache
	qr          *qrStore
	commentsMid string
	edition     Edition
	prefix      string

	// recognizeClient / ffmpegPath back the Kugou fingerprint (听歌识曲) routes.
	recognizeClient *http.Client
	ffmpegPath      string

	checkInMu        chan struct{}
	checkInRetry     map[string]time.Time
	checkInDone      map[string]bool
	checkInWake      chan struct{}
	checkInStateMu   sync.Mutex
	checkInStatePath string
}

func kugouPaths(d *deps.Deps) (cookieFile, standardFile, adminFile string) {
	if d == nil {
		d = &deps.Deps{}
	}
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.Default()
	}
	cookieFile = strings.TrimSpace(cfg.Kugou.CookieFile)
	if cookieFile == "" {
		cookieFile = defaultCookieFile
	}
	standardFile = strings.TrimSpace(cfg.Kugou.StandardCookieFile)
	if standardFile == "" {
		standardFile = filepath.Join(filepath.Dir(cookieFile), "cookie_standard.txt")
		if filepath.Clean(cookieFile) == filepath.Clean(defaultCookieFile) {
			standardFile = defaultStandardCookieFile
		}
	}
	adminFile = strings.TrimSpace(cfg.Kugou.AdminTokenFile)
	if adminFile == "" {
		adminFile = defaultAdminFile
	}
	return cookieFile, standardFile, adminFile
}

func newServiceWith(d *deps.Deps, edition Edition, cookieFile, adminFile, prefix string) *service {
	if d == nil {
		d = &deps.Deps{}
	}
	statePath := ""
	if edition.StoredValue == Concept.StoredValue {
		statePath = filepath.Join(filepath.Dir(cookieFile), "checkin_state.json")
	}
	ffmpegPath := ""
	if cfg := d.Cfg; cfg != nil {
		ffmpegPath = strings.TrimSpace(cfg.FFmpegPath)
	}
	return &service{
		client: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		recognizeClient:  &http.Client{Timeout: recognizeDefaultTimeout},
		ffmpegPath:       ffmpegPath,
		kv:               d.KV,
		creds:            newCredStore(cookieFile),
		adminFile:        adminFile,
		catalog:          newResponseCache(80, 5*time.Minute),
		qr:               newQRStore(),
		commentsMid:      bigIntFromBytesDecimal(md5Bytes(randomUUIDv4())),
		edition:          edition,
		prefix:           prefix,
		checkInMu:        make(chan struct{}, 1),
		checkInRetry:     make(map[string]time.Time),
		checkInDone:      make(map[string]bool),
		checkInWake:      make(chan struct{}, 1),
		checkInStatePath: statePath,
	}
}

// newService builds the default Concept edition service (used by tests).
func newService(d *deps.Deps) *service {
	cookieFile, _, adminFile := kugouPaths(d)
	return newServiceWith(d, Concept, cookieFile, adminFile, "/kg")
}

func setDefaultService(s *service) {
	if s == nil {
		return
	}
	defaultServicesMu.Lock()
	defaultServices[s.edition.StoredValue] = s
	defaultServicesMu.Unlock()
}

func serviceFor(edition Edition) *service {
	defaultServicesMu.RLock()
	defer defaultServicesMu.RUnlock()
	return defaultServices[edition.StoredValue]
}

// Register mounts the Kugou Concept routes under /kg and the standard Kugou
// routes under /kugou on mux.
func Register(mux *http.ServeMux, d *deps.Deps) {
	cookieFile, standardFile, adminFile := kugouPaths(d)
	concept := newServiceWith(d, Concept, cookieFile, adminFile, "/kg")
	standard := newServiceWith(d, Standard, standardFile, adminFile, "/kugou")
	setDefaultService(concept)
	setDefaultService(standard)
	concept.mount(mux)
	standard.mount(mux)
}

func (s *service) mount(mux *http.ServeMux) {
	mux.HandleFunc(s.prefix, s.handle)
	mux.HandleFunc(s.prefix+"/", s.handle)
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	for len(p) > 1 && strings.HasSuffix(p, "/") {
		p = p[:len(p)-1]
	}
	if p == "" {
		p = "/"
	}
	prefix := s.prefix
	if prefix == "" {
		prefix = "/kg"
	}
	switch {
	case p == prefix:
		p = "/"
	case strings.HasPrefix(p, prefix+"/"):
		p = p[len(prefix):]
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
		}{"am-kugou", 1, s.edition.StoredValue, rootEndpoints})
		return
	}
	if p == "/api/health" || p == "/healthz" {
		s.handleHealth(w, r)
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

func (s *service) handleHealth(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionInfo()
	if sess.LoggedIn && !sess.VIPKnown {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		root := s.kugouVipInfo(ctx, s.creds.Cookie())
		cancel()
		if known, isVIP := kugouVipState(root, s.edition); known {
			sess.VIPKnown = true
			if isVIP {
				sess.VIPType = 1
			} else {
				sess.VIPType = 0
			}
		}
	}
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
