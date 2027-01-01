package qq

import (
	"context"
	"net/http"
	"strings"

	"ammusic/internal/cache"
)

type cachedCookieKey struct{}

func (s *server) cachedQuery(w http.ResponseWriter, r *http.Request, endpoint string, load func(context.Context, http.ResponseWriter)) {
	cookieText := s.cookieText(r.Context())
	cacheEndpoint := endpoint
	if endpoint == "encyclopedia" {
		// 百科补上 H5 词条（制作名单 / 曲风 / 语种 / 获奖）后升一版缓存键，
		// 避免旧进程写入的简版结果在 TTL 内继续返回。
		cacheEndpoint = "encyclopedia/v2"
	}
	key := cache.ResultKey("qq:"+cacheEndpoint, cache.QueryFingerprint(r.URL.Query()), cache.CredentialFingerprint(cookieText))
	cache.ServeJSONResult(r.Context(), s.d.KV, key, cache.ResultTTL, w, func(ctx context.Context, out http.ResponseWriter) {
		ctx = context.WithValue(ctx, cachedCookieKey{}, cookieText)
		load(ctx, out)
	})
}

func (s *server) cacheableQuery(method, rel string) bool {
	if method != http.MethodGet {
		return false
	}
	switch rel {
	case "/api/search", "/api/hotkey", "/api/song", "/api/lyric", "/api/climax",
		"/api/recommend", "/api/similar", "/api/relate", "/api/wiki", "/api/encyclopedia", "/api/ai-similar",
		"/api/mv/categories", "/api/mv/list", "/api/mv/info",
		"/api/playlist/search", "/api/playlist/categories", "/api/playlist/category", "/api/playlist/detail",
		"/api/album/search", "/api/album/detail",
		"/api/singer/search", "/api/singer", "/api/singer/avatar",
		"/api/singer/albums", "/api/singer/songs", "/api/singer/detail":
		return true
	default:
		return false
	}
}

func qqEndpoint(rel string) string { return strings.TrimPrefix(rel, "/api/") }
