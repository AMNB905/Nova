package bd

import (
	"context"
	"encoding/json"
	"net/http"

	"ammusic/internal/cache"
)

// serveResult caches stable, successful JSON results after route guards have run.
// Credential values are serialized only in memory and immediately fingerprinted.
func (s *service) serveResult(w http.ResponseWriter, r *http.Request, endpoint string, creds *Credentials, load func(context.Context, http.ResponseWriter)) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		load(r.Context(), w)
		return
	}

	credentialJSON, _ := json.Marshal(creds)
	key := cache.ResultKey(
		"bd:"+endpoint,
		cache.QueryFingerprint(r.URL.Query()),
		cache.CredentialFingerprint(string(credentialJSON)),
	)
	cache.ServeJSONResult(r.Context(), s.kv, key, cache.ResultTTL, w, load)
}

// bdCacheableModuleResults lists the read-only module endpoints that may reuse
// the 15-minute result cache. Streaming links, recommendation feeds, daily
// lists, comments and user-state endpoints stay uncached.
var bdCacheableModuleResults = map[string]bool{
	"/api/song/info":       true,
	"/api/climax":          true,
	"/api/encyclopedia":    true,
	"/api/search/songs":    true,
	"/api/artist/search":   true,
	"/api/album/search":    true,
	"/api/playlist/search": true,
	"/api/artist/detail":   true,
	"/api/artist/songs":    true,
	"/api/artist/albums":   true,
	"/api/album/detail":    true,
	"/api/album/songs":     true,
	"/api/playlist/public": true,
	"/api/playlist/songs":  true,
	"/api/rank/list":       true,
	"/api/rank/songs":      true,
}

func bdCacheableModuleResult(method, p string) bool {
	return method == http.MethodGet && bdCacheableModuleResults[p]
}
