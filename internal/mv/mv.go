// Package mv 直出歌词 MV 的网页。
//
// 页面和脚本都编进二进制，随 8300 一起发，不进 APK：App 用 WebView 打开
// https://music.xiaorou.top/mv/ 就能拿到，改版只发后端，不用再发安装包。
package mv

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed assets
var assets embed.FS

// Handler 返回挂在 /mv/ 下的静态站点；index.html 不缓存，带 hash 的脚本长缓存。
func Handler() http.Handler {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/" || r.URL.Path == "/index.html":
			w.Header().Set("Cache-Control", "no-cache")
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
}
