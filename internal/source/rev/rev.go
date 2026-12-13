// Package rev 把 C:\逆向 下的 QQ 逆向服务挂进我们自己的后端，
// 让 App 继续走「一台服务器 + 一套鉴权」，不必直连内网端口。
//
// 网易云那台（netease-api）已经整体合并进 internal/netease，由 /wy/api/* 直接提供；
// /rev/wy 只保留为旧地址的兼容转发，未配置上游时回 503 并提示改用 /wy/api。
//
// 为什么是转发而不是重写：那两台服务已经把 weapi 加密、musicu 协议、票据失效
// 这些坑填平了，字段也按逆向报告归一过；这边再解析一遍只会多一层失真。
// 所以这里只做四件事——鉴权、白名单、超时、原样回传。
package rev

import (
	"net/http"
	"os"
	"strings"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/httpx"
	"ammusic/internal/security"
)

const (
	// NeteasePrefix 对应 netease-api（默认 :18090）。
	NeteasePrefix = "/rev/wy"
	// QQPrefix 对应 qqmusic-api（默认 :8080）。
	QQPrefix = "/rev/qq"

	upstreamTimeout = 25 * time.Second
)

// neteaseAllowed 是 netease-api README 里那 14 条接口的第一段路径。
var neteaseAllowed = map[string]bool{
	"healthz":   true,
	"recommend": true, // /recommend/songs|feed|homepage|history
	"similar":   true, // /similar/songs|playlists|users
	"song":      true, // /song/detail|music-detail|privilege|url|wiki
	"search":    true, // /search/songs
	"raw":       true, // 任意透传
}

// qqAllowed 是 qqmusic-api README 里的接口；/song/{mid}/... 也落在 song 这一段下。
var qqAllowed = map[string]bool{
	"healthz":    true,
	"qualities":  true,
	"recommend":  true,
	"similar":    true,
	"ai-similar": true,
	"search":     true,
	"song":       true,
	"singer":     true,
	"raw":        true,
}

// Register 挂载 /rev/wy/* 与 /rev/qq/*。
func Register(mux *http.ServeMux, d *deps.Deps) {
	rt := &router{d: d}
	mux.HandleFunc(NeteasePrefix+"/", rt.netease)
	mux.HandleFunc(QQPrefix+"/", rt.qq)
}

type router struct {
	d *deps.Deps
}

func (rt *router) netease(w http.ResponseWriter, r *http.Request) {
	rt.forward(w, r, NeteasePrefix, "rev-wy", rt.d.Cfg.Rev.Netease, "REV_NETEASE_BASE", neteaseAllowed)
}

func (rt *router) qq(w http.ResponseWriter, r *http.Request) {
	rt.forward(w, r, QQPrefix, "rev-qq", rt.d.Cfg.Rev.QQMusic, "REV_QQMUSIC_BASE", qqAllowed)
}

// forward 是两条路由共用的转发体：鉴权 → 白名单 → 拉上游 → 原样写回。
func (rt *router) forward(
	w http.ResponseWriter,
	r *http.Request,
	prefix, bucket, configuredBase, envKey string,
	allowed map[string]bool,
) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		httpx.Fail(w, http.StatusMethodNotAllowed, "只支持 GET")
		return
	}
	if !rt.guard(w, r, bucket) {
		return
	}
	base := firstNonEmpty(strings.TrimSpace(configuredBase), strings.TrimSpace(os.Getenv(envKey)))
	rt.rawForward(w, r, prefix, base, envKey, allowed)
}

// rawForward 是鉴权之后的那一段，单独拆出来便于用例直接驱动。
func (rt *router) rawForward(
	w http.ResponseWriter,
	r *http.Request,
	prefix, base, envKey string,
	allowed map[string]bool,
) {
	if base == "" {
		httpx.Fail(w, http.StatusServiceUnavailable,
			"网易云能力已内置到 /wy/api/*（无需独立逆向服务）；QQ 逆向服务地址见 config.json 的 rev 段或环境变量 "+envKey)
		return
	}
	sub := strings.TrimPrefix(r.URL.Path, prefix)
	if sub == "" || sub == "/" {
		httpx.Fail(w, http.StatusBadRequest, "缺少要转发的接口路径")
		return
	}
	first := strings.TrimPrefix(sub, "/")
	if at := strings.IndexByte(first, '/'); at >= 0 {
		first = first[:at]
	}
	if !allowed[first] {
		httpx.Fail(w, http.StatusNotFound, "逆向服务没有这个接口："+first)
		return
	}

	body, status, err := New(base, upstreamTimeout).Get(r.Context(), sub, r.URL.Query())
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "逆向服务连不上（"+base+"）："+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if status <= 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (rt *router) guard(w http.ResponseWriter, r *http.Request, bucket string) bool {
	res := rt.d.Guard.Verify(r, security.Options{Require: "device", Bucket: bucket})
	if !res.OK {
		security.Reject(w, res)
		return false
	}
	return true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
