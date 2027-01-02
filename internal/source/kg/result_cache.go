package kg

import (
	"context"
	"net/http"
	"strings"

	"ammusic/internal/cache"
)

// kgCacheableResults lists the read-only content endpoints that may reuse a
// short-lived cross-request result cache, mirroring the QQ / WY / BD / QS
// result caches. Playback links (/api/link), recommendation feeds (/api/feed),
// daily lists (/api/daily), comments, QR login, recognition and every
// user-state or mutating endpoint stay uncached so they always hit upstream.
var kgCacheableResults = map[string]bool{
	"/api/search":              true,
	"/api/search/album":        true,
	"/api/artist/search":       true,
	"/api/artist":              true,
	"/api/artist/songs":        true,
	"/api/artist/albums":       true,
	"/api/album":               true,
	"/api/album/songs":         true,
	"/api/playlist/search":     true,
	"/api/playlist/public":     true,
	"/api/playlist/songs":      true,
	"/api/lyrics":              true,
	"/api/climax":              true,
	"/api/encyclopedia":        true,
	"/api/rank/list":           true,
	"/api/rank/info":           true,
	"/api/rank/song":           true,
	"/api/rank/songs":          true,
	"/api/rank/vols":           true,
	"/api/recommend/playlists": true,
	"/api/music/ext":           true,
	"/api/music/ext_info":      true,
}

func (s *service) cacheableResult(r *http.Request, p string) bool {
	return r.Method == http.MethodGet && kgCacheableResults[p]
}

// serveCachedResult runs load behind the shared 15-minute JSON result cache.
// Query values and the effective cookie are fingerprinted before forming the
// key, so raw parameters or credentials never appear in cache keys.
func (s *service) serveCachedResult(w http.ResponseWriter, r *http.Request, p string, load func(http.ResponseWriter, *http.Request)) {
	cookie := s.creds.Cookie()
	key := cache.ResultKey(
		"kg:"+s.edition.StoredValue+":"+strings.TrimPrefix(p, "/api/"),
		cache.QueryFingerprint(r.URL.Query()),
		cache.CredentialFingerprint(cookie),
	)
	cache.ServeJSONResult(r.Context(), s.kv, key, cache.ResultTTL, w, func(ctx context.Context, out http.ResponseWriter) {
		load(out, r.WithContext(ctx))
	})
}
