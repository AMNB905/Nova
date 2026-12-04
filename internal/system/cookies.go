package system

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ammusic/internal/cookie"
)

// cookieSource describes one managed music-source cookie, mirroring
// System/CookieStore.php::cookieSources().
type cookieSource struct {
	key   string
	name  string
	desc  string
	store string // cookie.Store key
}

func cookieSources() []cookieSource {
	return []cookieSource{
		{"qq", "QQ音乐", "QQ 音乐（uin / qm_keyst / qqmusic_key 等）", cookie.QQ},
		{"wy", "网易云", "网易云（MUSIC_U；播放直链/音质探测/歌词/健康检查用）", cookie.WY},
		{"wy_qr", "网易云(扫码)", "网易云扫码登录态（歌单/歌词/登录态接口优先使用）", cookie.WYQR},
	}
}

func findCookieSource(key string) (cookieSource, bool) {
	for _, src := range cookieSources() {
		if src.key == key {
			return src, true
		}
	}
	return cookieSource{}, false
}

// cookieTxtPath is where the Go cookie.Store mirrors plain-text copies.
func (s *srv) cookieTxtPath(storeName string) string {
	return filepath.Join(dataDir(s.d), "cookies", storeName+".txt")
}

// cookieMask mirrors PHP cookieMask: per key=value pair, long values keep the
// first 8 and last 4 characters.
func cookieMask(value string) string {
	if value == "" {
		return "（空）"
	}
	pairs := make([]string, 0, 8)
	for _, part := range strings.Split(value, ";") {
		part = strings.TrimSpace(part)
		eq := strings.IndexByte(part, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(part[:eq])
		v := strings.TrimSpace(part[eq+1:])
		if len([]rune(v)) > 12 {
			r := []rune(v)
			v = string(r[:8]) + "******" + string(r[len(r)-4:])
		}
		pairs = append(pairs, k+"="+v)
	}
	if len(pairs) == 0 {
		return "（无法解析）"
	}
	return strings.Join(pairs, "; ")
}

type cookieItem struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Desc       string `json:"desc"`
	Masked     string `json:"masked"`
	UpdatedAt  string `json:"updatedAt"`
	Managed    bool   `json:"managed"`
	FileExists bool   `json:"fileExists"`
	FileBytes  int64  `json:"fileBytes"`
}

func (s *srv) cookieList(r *http.Request) []cookieItem {
	ctx := r.Context()
	store := s.d.Cookies
	items := make([]cookieItem, 0, 3)
	for _, src := range cookieSources() {
		effective := ""
		if store != nil {
			effective = store.Get(ctx, src.store)
		}
		item := cookieItem{
			Key:    src.key,
			Name:   src.name,
			Desc:   src.desc,
			Masked: cookieMask(effective),
		}
		if store != nil {
			if _, updatedAt, ok := store.GetRaw(ctx, src.store); ok {
				item.Managed = true
				if updatedAt > 0 {
					item.UpdatedAt = time.Unix(updatedAt, 0).In(shanghai).Format("2006-01-02 15:04:05")
				}
			}
		}
		if st, err := os.Stat(s.cookieTxtPath(src.store)); err == nil {
			item.FileExists = true
			item.FileBytes = st.Size()
		}
		items = append(items, item)
	}
	return items
}

func (s *srv) actionCookieList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "items": s.cookieList(r)})
}

func (s *srv) actionCookieGet(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	src, ok := findCookieSource(key)
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "未知的 cookie 类型")
		return
	}
	value := ""
	if s.d.Cookies != nil {
		value = s.d.Cookies.Get(r.Context(), src.store)
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "key": key, "cookie": value})
}

func (s *srv) actionCookieSave(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	key := strings.TrimSpace(toStr(body["key"]))
	raw := toStr(body["cookie"])
	src, ok := findCookieSource(key)
	if !ok {
		writeCode(w, http.StatusBadRequest, 400, "未知的 cookie 类型")
		return
	}
	if strings.TrimSpace(raw) == "" {
		writeCode(w, http.StatusBadRequest, 400, "cookie 内容为空")
		return
	}
	if cookie.Normalize(raw) == "" {
		writeCode(w, http.StatusBadRequest, 400, "未解析到有效的 k=v 片段")
		return
	}
	saved := false
	if s.d.Cookies != nil {
		_, saved = s.d.Cookies.Save(r.Context(), src.store, raw)
	}
	if !saved {
		writeCode(w, http.StatusBadRequest, 400, "覆盖库写入失败（System/data/ 不可写）")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "message": "已保存并生效", "items": s.cookieList(r),
	})
}

// actionCookieVerify reproduces the PHP health probe (public loopback to the
// source service, 25s timeout, http fallback).
func (s *srv) actionCookieVerify(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	key := strings.TrimSpace(toStr(body["key"]))
	if _, ok := findCookieSource(key); !ok {
		writeCode(w, http.StatusNotFound, 404, "未知的 cookie 类型")
		return
	}
	if key == "wy_qr" {
		value := ""
		if s.d.Cookies != nil {
			value = s.d.Cookies.Get(r.Context(), cookie.WYQR)
		}
		hasU := false
		if idx := strings.Index(value, "MUSIC_U="); idx >= 0 {
			hasU = strings.TrimSpace(value[idx+len("MUSIC_U="):]) != ""
		}
		detail := "未检测到 MUSIC_U，扫码登录态可能已失效，建议重新扫码"
		if hasU {
			detail = "包含 MUSIC_U 登录态（完整校验可通过网易云歌单接口验证）"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"code": 0, "data": map[string]any{"ok": hasU, "detail": detail},
		})
		return
	}

	path := "/qq/api/health"
	if key == "wy" {
		path = "/wy/api/health"
	}
	root := s.publicBase(r)
	host := r.Host
	if host == "" || !trustedVerifyHost(host) {
		host = "xiaorou.top"
	}
	cb := int64(time.Now().Unix())
	ok, detail := s.probeHealth(r, "https://"+host+root+path, cb)
	if detail == "" {
		ok, detail = s.probeHealth(r, "http://"+host+root+path, cb)
	}
	if detail == "" {
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
			"ok": false, "detail": "音源接口无响应（公网回环失败，可稍后重试或用前端直连健康检查）",
		}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "data": map[string]any{"ok": ok, "detail": detail},
	})
}

// probeHealth returns (ok, detail); detail is empty when the endpoint was
// unreachable or answered something unexpected.
func (s *srv) probeHealth(r *http.Request, target string, cb int64) (bool, string) {
	client := s.d.RawHTTP
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target+"?cb="+int64ToString(cb), nil)
	if err != nil {
		return false, ""
	}
	req.Header.Set("User-Agent", "MusicAdminVerify/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return false, ""
	}
	var doc struct {
		Data struct {
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
		} `json:"data"`
	}
	if unmarshalJSON(string(raw), &doc) != nil {
		return false, ""
	}
	if doc.Data.Detail == "" {
		doc.Data.Detail = "未知"
	}
	return doc.Data.OK, doc.Data.Detail
}

func trustedVerifyHost(host string) bool {
	h := strings.ToLower(host)
	if i := strings.IndexByte(h, ':'); i > 0 {
		h = h[:i]
	}
	return h == "xiaorou.top" || strings.HasSuffix(h, ".xiaorou.top")
}

// publicBase returns the deployment prefix (e.g. "/Music") as seen by clients.
func (s *srv) publicBase(r *http.Request) string {
	path := r.URL.Path
	if i := strings.Index(strings.ToLower(path), "/system/"); i >= 0 {
		return path[:i]
	}
	if s.d != nil && s.d.Cfg != nil && len(s.d.Cfg.URLPrefixes) > 0 {
		return strings.TrimRight(s.d.Cfg.URLPrefixes[0], "/")
	}
	return ""
}
