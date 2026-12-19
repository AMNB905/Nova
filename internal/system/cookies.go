package system

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/source/bd"
	"ammusic/internal/source/kg"
)

type cookieSource struct {
	key   string
	name  string
	desc  string
	store string
	kind  string
}

func cookieSources() []cookieSource {
	return []cookieSource{
		{"qq", "QQ音乐", "全局服务 Cookie（音乐登录 key 与 uin/wxuin；支持扫码登录或手动粘贴）", cookie.QQ, "cookie"},
		{"wy", "网易云", "全局服务 Cookie（播放、搜索、音质、歌词及账号接口；支持扫码登录或手动粘贴）", cookie.WY, "cookie"},
		{"wy_qr", "网易云(扫码)", "全局扫码 Cookie（歌单接口优先使用；支持扫码登录或手动粘贴）", cookie.WYQR, "cookie"},
		{"qs", "汽水音乐", "全局 sessionid Cookie；清除覆盖后使用部署 Cookie 文件", cookie.QS, "cookie"},
		{"bd", "波点音乐", "结构化 uid/token/devId 凭据；清除覆盖后使用部署凭据文件", cookie.BD, "credentials"},
		{"kg", "酷狗概念版", "全局酷狗概念版登录 Cookie；支持扫码登录或手动粘贴", cookie.KG, "cookie"},
		{"kg_std", "酷狗音乐", "全局酷狗音乐登录 Cookie；支持扫码登录或手动粘贴", cookie.KGStd, "cookie"},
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

func (s *srv) cookieTxtPath(name string) string {
	return filepath.Join(dataDir(s.d), "cookies", name+".txt")
}

// Keep the historical helper but use the same safe policy everywhere.
func cookieMask(value string) string { return cookie.MaskCookie(value) }

type cookieItem struct {
	Key        string            `json:"key"`
	Name       string            `json:"name"`
	Desc       string            `json:"desc"`
	Kind       string            `json:"kind"`
	Masked     string            `json:"masked"`
	UpdatedAt  string            `json:"updatedAt"`
	Managed    bool              `json:"managed"`
	FileExists bool              `json:"fileExists"`
	FileBytes  int64             `json:"fileBytes"`
	Configured bool              `json:"configured"`
	Source     string            `json:"source"`
	Version    string            `json:"version"`
	Persisted  bool              `json:"persisted"`
	Validation cookie.Validation `json:"validation"`
	Warnings   []string          `json:"warnings"`
}

func (s *srv) bodianPath() string {
	if s.d != nil && s.d.Cfg != nil && strings.TrimSpace(s.d.Cfg.Bodian.CredentialsFile) != "" {
		return s.d.Cfg.Bodian.CredentialsFile
	}
	return "data/bodian/credentials.json"
}

func isKugouStore(store string) bool { return store == cookie.KG || store == cookie.KGStd }

func kugouEditionOf(src cookieSource) string {
	if src.store == cookie.KGStd {
		return "standard"
	}
	return "concept"
}

func (s *srv) kgSnapshot(edition string) cookie.Snapshot {
	snap := kg.AdminCredentialSnapshot(edition)
	out := cookie.Snapshot{Value: snap.Cookie, Source: "酷狗部署凭据文件", Managed: snap.Exists, Persisted: snap.Exists}
	if snap.Exists && !snap.UpdatedAt.IsZero() {
		out.UpdatedAt = snap.UpdatedAt.Unix()
		out.Version = snap.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return out
}

func (s *srv) sourceSnapshot(r *http.Request, src cookieSource) (cookie.Snapshot, error) {
	if src.store == cookie.BD {
		return bd.CredentialSnapshot(r.Context(), s.bodianPath())
	}
	if isKugouStore(src.store) {
		return s.kgSnapshot(kugouEditionOf(src)), nil
	}
	if s.d == nil || s.d.Cookies == nil {
		return cookie.Snapshot{}, cookie.ErrPersistence
	}
	return s.d.Cookies.Resolve(r.Context(), src.store)
}

func maskedSource(src cookieSource, value string) string {
	if src.kind != "credentials" {
		return cookie.MaskCookie(value)
	}
	if value == "" {
		return "（空）"
	}
	var secret cookie.BodianSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return "（格式无效）"
	}
	masked := "uid=" + cookie.Mask(secret.UID) + "; token=" + cookie.Mask(secret.Token)
	if secret.DevID != "" {
		masked += "; devId=" + cookie.Mask(secret.DevID)
	}
	return masked
}

func (s *srv) cookieList(r *http.Request) []cookieItem {
	items := make([]cookieItem, 0, len(cookieSources()))
	for _, src := range cookieSources() {
		out, err := s.sourceSnapshot(r, src)
		item := cookieItem{Key: src.key, Name: src.name, Desc: src.desc, Kind: src.kind,
			Masked: maskedSource(src, out.Value), Configured: out.Value != "", Source: out.Source,
			Version: out.Version, Managed: out.Managed, Persisted: out.Persisted,
			Validation: cookie.Validate(src.store, out.Value), Warnings: append([]string{}, out.Warnings...)}
		if out.UpdatedAt > 0 {
			item.UpdatedAt = time.Unix(out.UpdatedAt, 0).UTC().Format(time.RFC3339)
		}
		if err != nil {
			item.Warnings = append(item.Warnings, "凭据读取失败，请检查存储及部署配置")
		}
		// File metadata contains no file contents. New managed JSON is the
		// authority; legacy txt is only an initial compatibility fallback.
		path := filepath.Join(dataDir(s.d), "cookies", src.store+".json")
		if src.store == cookie.BD {
			path = filepath.Join(s.bodianPath()+".managed", cookie.BD+".json")
		} else if isKugouStore(src.store) {
			path = kg.AdminCredentialPath(kugouEditionOf(src))
		}
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			item.FileExists, item.FileBytes = true, st.Size()
		} else if st, err := os.Stat(s.cookieTxtPath(src.store)); err == nil && !st.IsDir() {
			item.FileExists, item.FileBytes = true, st.Size()
		}
		items = append(items, item)
	}
	return items
}

func cookieMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeCode(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "仅支持 "+method)
	return false
}

func (s *srv) actionCookieList(w http.ResponseWriter, r *http.Request) {
	if !cookieMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "items": s.cookieList(r)})
}

func (s *srv) actionCookieGet(w http.ResponseWriter, r *http.Request) {
	if !cookieMethod(w, r, http.MethodGet) {
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	src, ok := findCookieSource(key)
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "未知的凭据类型")
		return
	}
	out, err := s.sourceSnapshot(r, src)
	if err != nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "凭据读取失败，请检查存储配置")
		return
	}
	result := map[string]any{"code": 0, "key": key, "kind": src.kind, "meta": out}
	if src.kind == "credentials" {
		var value cookie.BodianSecret
		if out.Value != "" {
			_ = json.Unmarshal([]byte(out.Value), &value)
		}
		result["secret"] = value
	} else {
		result["cookie"], result["secret"] = out.Value, out.Value
	}
	writeJSON(w, http.StatusOK, result)
}

func rawSourceInput(src cookieSource, body map[string]any) (string, error) {
	if src.kind == "credentials" {
		value, ok := body["secret"].(map[string]any)
		if !ok {
			return "", cookie.ErrInvalid
		}
		raw, err := json.Marshal(value)
		return string(raw), err
	}
	if value, ok := body["cookie"].(string); ok {
		return value, nil
	}
	if value, ok := body["secret"].(string); ok {
		return value, nil
	}
	if value, ok := body["secret"].(map[string]any); ok {
		if raw, ok := value["cookie"].(string); ok {
			return raw, nil
		}
	}
	return "", cookie.ErrInvalid
}

func (s *srv) actionCookieSave(w http.ResponseWriter, r *http.Request) {
	if !cookieMethod(w, r, http.MethodPost) {
		return
	}
	body := jsonBody(r)
	src, ok := findCookieSource(strings.TrimSpace(toStr(body["key"])))
	if !ok {
		writeCode(w, http.StatusBadRequest, 400, "未知的凭据类型")
		return
	}
	raw, err := rawSourceInput(src, body)
	if err != nil {
		writeCode(w, http.StatusBadRequest, 400, "凭据结构无效")
		return
	}
	var out cookie.Snapshot
	if src.store == cookie.BD {
		out, err = bd.SaveCredentials(r.Context(), s.bodianPath(), raw)
	} else if isKugouStore(src.store) {
		edition := kugouEditionOf(src)
		if _, _, kgErr := kg.AdminSave(raw, edition); kgErr != nil {
			if errors.Is(kgErr, cookie.ErrInvalid) || strings.Contains(kgErr.Error(), "cookie") {
				err = cookie.ErrInvalid
			} else {
				err = kgErr
			}
		} else {
			out = s.kgSnapshot(edition)
		}
	} else if s.d != nil && s.d.Cookies != nil {
		out, err = s.d.Cookies.SaveDetailed(r.Context(), src.store, raw)
	} else {
		err = cookie.ErrPersistence
	}
	if err != nil {
		if errors.Is(err, cookie.ErrInvalid) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "凭据格式或必要字段无效", "validation": cookie.Validate(src.store, raw)})
		} else {
			writeCode(w, http.StatusServiceUnavailable, 503, "凭据持久化失败，原覆盖值未替换；请检查存储权限和容量")
		}
		return
	}
	message := "已保存并生效；上游登录有效性尚未验证"
	if len(out.Warnings) > 0 {
		message = "已保存到本机文件，但 Redis 同步未完成：" + strings.Join(out.Warnings, "；") + "；Redis 恢复后会自动补齐"
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": message, "meta": out, "items": s.cookieList(r)})
}

// actionCookieReset clears only the managed override. A durable tombstone
// suppresses old KV/txt mirrors while configured deployment defaults may return.
func (s *srv) actionCookieReset(w http.ResponseWriter, r *http.Request) {
	if !cookieMethod(w, r, http.MethodPost) {
		return
	}
	body := jsonBody(r)
	src, ok := findCookieSource(strings.TrimSpace(toStr(body["key"])))
	if !ok {
		writeCode(w, http.StatusBadRequest, 400, "未知的凭据类型")
		return
	}
	var out cookie.Snapshot
	var err error
	if src.store == cookie.BD {
		out, err = bd.ResetCredentials(r.Context(), s.bodianPath())
	} else if isKugouStore(src.store) {
		edition := kugouEditionOf(src)
		if clearErr := kg.AdminClear(edition); clearErr != nil {
			err = clearErr
		} else {
			out = s.kgSnapshot(edition)
		}
	} else if s.d != nil && s.d.Cookies != nil {
		out, err = s.d.Cookies.Reset(r.Context(), src.store)
	} else {
		err = cookie.ErrPersistence
	}
	if err != nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "清除覆盖失败，请检查存储或回退配置")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "已清除管理覆盖并回退部署配置；回退值可能为空", "meta": out, "items": s.cookieList(r)})
}

// Verification is deliberately offline. It does not issue a self-hop, query a
// music platform, probe audio, or equate syntax with an authenticated session.
func (s *srv) actionCookieVerify(w http.ResponseWriter, r *http.Request) {
	if !cookieMethod(w, r, http.MethodPost) {
		return
	}
	body := jsonBody(r)
	src, ok := findCookieSource(strings.TrimSpace(toStr(body["key"])))
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "未知的凭据类型")
		return
	}
	out, err := s.sourceSnapshot(r, src)
	if _, provided := body["cookie"]; provided {
		out.Value, err = rawSourceInput(src, body)
		out.Source, out.Version = "input", ""
	}
	if _, provided := body["secret"]; provided {
		out.Value, err = rawSourceInput(src, body)
		out.Source, out.Version = "input", ""
	}
	if err != nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "凭据不可读取或输入结构无效")
		return
	}
	validation := cookie.Validate(src.store, out.Value)
	detail := "本地格式检查未通过；未访问上游，登录有效性未知"
	if validation.FormatValid {
		detail = "本地格式及必要字段通过；未访问上游，登录有效性未知"
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
		"mode": validation.Mode, "network": false, "validity": "unknown", "formatValid": validation.FormatValid,
		"missingFields": validation.MissingFields, "warnings": validation.Warnings, "detail": detail,
		"source": out.Source, "version": out.Version, "checkedAt": time.Now().UTC().Format(time.RFC3339),
	}})
}
