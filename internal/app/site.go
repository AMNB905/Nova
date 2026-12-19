package app

import (
	"bytes"
	_ "embed"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

// siteHTML 是嵌入二进制的 Nova 官网首页，作为出厂默认页面。
// 线上可通过运维接口 POST /v1/site 或直接替换 data/site/index.html 独立更新官网，无需重新构建后端。
//
//go:embed site/index.html
var siteHTML []byte

// zeroModTime 让 ServeContent 跳过 Last-Modified，避免每次构建时间变化影响缓存。
var zeroModTime time.Time

// siteContent 优先读取 data/site/index.html 的线上版本，不存在或为空时回退到内嵌版本。
// 每次请求重新读取，上传新官网后下一次访问立即生效，无需重启服务。
func (a *App) siteContent() []byte {
	if a != nil && a.cfg != nil && a.cfg.DataDir != "" {
		if data, err := os.ReadFile(filepath.Join(a.cfg.DataDir, "site", "index.html")); err == nil && len(bytes.TrimSpace(data)) > 0 {
			return data
		}
	}
	return siteHTML
}

// serveSiteIndex 直出官网首页，支持 Range/HEAD 并禁用 MIME 嗅探。
func (a *App) serveSiteIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "index.html", zeroModTime, bytes.NewReader(a.siteContent()))
}

// wantsSiteHTML 判断请求是否来自浏览器页面访问。
// 浏览器都会带上 Accept: text/html；接口健康检查、curl 默认 Accept: */* 仍走原有 JSON。
func wantsSiteHTML(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// writeServiceInfo 输出原有服务信息，供健康检查与程序化调用使用。
func writeServiceInfo(w http.ResponseWriter) {
	httpx.JSON(w, 200, map[string]any{
		"code": 200, "service": "AMmusic-backend", "sources": []string{"qq", "wy", "qs", "bd"},
	})
}

// serveRoot 处理根路径：浏览器拿官网首页，程序化调用仍拿服务信息 JSON。
func (a *App) serveRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		a.notFound(w, r)
		return
	}
	if wantsSiteHTML(r) {
		a.serveSiteIndex(w, r)
		return
	}
	writeServiceInfo(w)
}
