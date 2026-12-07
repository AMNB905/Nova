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
