package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"ammusic/internal/httpx"
	"ammusic/internal/source/qq"
)

// isDatabaseIndependentAction avoids delaying local configuration and runtime
// observability endpoints on MySQL schema initialization.
func isDatabaseIndependentAction(action string) bool {
	switch action {
	case "login", "cookie_list", "cookie_get", "cookie_save", "cookie_reset", "cookie_verify", "qq_cookie_status", "qq_cookie_refresh", "kg_qr_create", "kg_qr_check", "bd_qr_create", "bd_qr_check", "qq_qr_create", "qq_qr_check", "wy_qr_create", "wy_qr_check", "qs_qr_create", "qs_qr_check", "performance", "xk_status", "xk_step":
		return true
	default:
		return false
	}
}

// apiHandler mirrors System/api.php: every response is JSON, HTTP status only
// changes for authentication (401) and unknown actions (400).
func (s *srv) apiHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	if action == "" {
		action = strings.TrimSpace(r.FormValue("action"))
	}
	if !isDatabaseIndependentAction(action) && s.d != nil && s.d.DB != nil {
		// Tables may appear after boot (DB restored, Accounts schema created
		// later); retry at most every 10s.
		_ = s.ensure(r.Context())
	}
	ctx := r.Context()

	switch action {
	case "list_public":
		s.actionListPublic(w, ctx)
	case "update":
		s.actionUpdate(w, r)
	case "release":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		rel, err := s.loadRelease(ctx)
		if err != nil {
			writeCode(w, http.StatusInternalServerError, 500, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "release": rel})
	case "save_release":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionSaveRelease(w, r)
	case "login":
		s.actionLogin(w, r)
	case "list":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminList(w, ctx)
	case "save":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminSave(w, r)
	case "toggle":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminToggle(w, r)
	case "delete":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminDelete(w, r)
	case "reorder":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminReorder(w, r)
	case "cookie_list":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionCookieList(w, r)
	case "cookie_get":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionCookieGet(w, r)
	case "cookie_save":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionCookieSave(w, r)
	case "cookie_reset":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionCookieReset(w, r)
	case "cookie_verify":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionCookieVerify(w, r)
	case "qq_cookie_status":
		if !s.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "data": qq.CookieRefreshStatusSnapshot(ctx, s.d)})
	case "qq_cookie_refresh":
		if !s.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 POST")
			return
		}
		body := jsonBody(r)
		force := toBool(body["force"])
		if strings.TrimSpace(r.URL.Query().Get("force")) == "1" {
			force = true
		}
		res := qq.MaybeRefreshQQCookie(ctx, s.d, force)
		message := "未续期"
		switch {
		case res.Refreshed:
			message = "已续期"
		case res.Reason == "not_needed":
			message = "未续期：有效期充足"
		case res.Reason == "backoff":
			message = fmt.Sprintf("未续期：失败退避中，%d 秒后可重试", res.RetryAfter)
		case res.Reason == "no_refresh_token":
			message = "未续期：Cookie 缺少 refresh_token，请重新扫码登录"
		case res.Reason == "error":
			message = "续期失败：" + res.Error
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": message, "data": res})
	case "kg_qr_create":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionKGQRCreate(w, r)
	case "kg_qr_check":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionKGQRCheck(w, r)
	case "bd_qr_create":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionBDQRCreate(w, r)
	case "bd_qr_check":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionBDQRCheck(w, r)
	case "qq_qr_create":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionQQQRCreate(w, r)
	case "qq_qr_check":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionQQQRCheck(w, r)
	case "wy_qr_create":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionWYQRCreate(w, r)
	case "wy_qr_check":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionWYQRCheck(w, r)
	case "qs_qr_create":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionQSQRCreate(w, r)
	case "qs_qr_check":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionQSQRCheck(w, r)
	case "admin_overview":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminOverview(w, r)
	case "performance":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionPerformance(w, r)
	case "admin_users":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminUsers(w, r)
	case "admin_user_save":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminUserSave(w, r)
	case "admin_user_password":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminUserPassword(w, r)
	case "admin_user_delete":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminUserDelete(w, r)
	case "admin_user_delete_batch":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminUserDeleteBatch(w, r)
	case "admin_user_migrate_preview":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionMigratePreview(w, r)
	case "admin_user_migrate":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionMigrate(w, r)
	case "admin_user_migrate_json_preview":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionMigrateJSONPreview(w, r)
	case "admin_user_migrate_json":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionMigrateJSON(w, r)
	case "admin_user_export":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		s.actionAdminExport(w, r)
	case "admin_migrate_log":
		if !s.requireAdmin(w, r) {
			return
		}
		if s.dbUnavailable(w) {
			return
		}
		items, err := s.loadMigrateLog(ctx, 100)
		if err != nil {
			writeCode(w, http.StatusInternalServerError, 500, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "items": items})
	case "xk_status":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionXKStatus(w, ctx)
	case "xk_step":
		if !s.requireAdmin(w, r) {
			return
		}
		s.actionXKStep(w, r)
	default:
		writeCode(w, http.StatusBadRequest, 400, "未知 action: "+action)
	}
}

// ---------------------------------------------------------------- login

func (s *srv) actionLogin(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	if toStr(body["password"]) == s.adminPassword() && s.adminPassword() != "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"code": 0, "token": s.sessionToken(), "message": "登录成功",
		})
		return
	}
	writeCode(w, http.StatusUnauthorized, 401, "密码错误")
}

// ---------------------------------------------------------------- public

func (s *srv) actionListPublic(w http.ResponseWriter, ctx context.Context) {
	version, items, err := s.loadNotices(ctx)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	now := nowUnix()
	out := make([]publicNotice, 0, len(items))
	for _, it := range items {
		if !it.Enabled {
			continue
		}
		if it.StartAt != "" {
			if t, ok := parseTimeFlexible(it.StartAt); ok && t.Unix() > now {
				continue
			}
		}
		if it.EndAt != "" {
			if t, ok := parseTimeFlexible(it.EndAt); ok && t.Unix() < now {
				continue
			}
		}
		out = append(out, publicNotice{
			ID: it.ID, Title: it.Title, Content: it.Content, Link: it.Link,
			Type: it.Type, UpdatedAt: it.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "version": version, "items": out})
}

func (s *srv) actionUpdate(w http.ResponseWriter, r *http.Request) {
	rel, err := s.loadRelease(r.Context())
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	current := int64(0)
	raw := r.URL.Query().Get("versionCode")
	if raw == "" {
		raw = r.FormValue("versionCode")
	}
	if raw = strings.TrimSpace(raw); raw != "" {
		current, _ = parseInt64(raw)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code":            0,
		"updateAvailable": current < rel.VersionCode,
		"force":           rel.Force || current < rel.MinSupportedVersionCode,
		"release":         rel,
	})
}

// ---------------------------------------------------------------- release

var sha256Re = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (s *srv) actionSaveRelease(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	rel := release{
		VersionCode:             toInt(body["versionCode"]),
		VersionName:             strings.TrimSpace(toStr(body["versionName"])),
		Notes:                   strings.TrimSpace(toStr(body["notes"])),
		APKURL:                  strings.TrimSpace(toStr(body["apkUrl"])),
		SHA256:                  strings.ToLower(strings.TrimSpace(toStr(body["sha256"]))),
		Force:                   toBool(body["force"]),
		MinSupportedVersionCode: toInt(body["minSupportedVersionCode"]),
	}
	if rel.VersionCode < 1 {
		rel.VersionCode = 1
	}
	if rel.MinSupportedVersionCode < 1 {
		rel.MinSupportedVersionCode = 1
	}
	if rel.VersionName == "" || !validURL(rel.APKURL) {
		writeCode(w, http.StatusBadRequest, 400, "版本名称和有效 APK 地址不能为空")
		return
	}
	if rel.SHA256 != "" && !sha256Re.MatchString(rel.SHA256) {
		writeCode(w, http.StatusBadRequest, 400, "SHA-256 必须为 64 位小写十六进制字符")
		return
	}
	if s.d.DB != nil {
		if err := s.saveRelease(r.Context(), rel); err != nil {
			writeCode(w, http.StatusInternalServerError, 500, "保存失败：数据目录不可写")
			return
		}
	} else {
		// File-only deployment: the release lives in the guarded store file.
		if err := s.writeJSONFile("release.json", rel); err != nil {
			writeCode(w, http.StatusInternalServerError, 500, "保存失败：数据目录不可写")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "release": rel})
}

func validURL(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return true
	}
	return false
}

// ---------------------------------------------------------------- notices admin

func (s *srv) actionAdminList(w http.ResponseWriter, ctx context.Context) {
	version, items, err := s.loadNotices(ctx)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "version": version, "items": items})
}

func (s *srv) actionAdminSave(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	n := notice{
		ID:      toInt(body["id"]),
		Title:   strings.TrimSpace(toStr(body["title"])),
		Content: strings.TrimSpace(toStr(body["content"])),
		Link:    strings.TrimSpace(toStr(body["link"])),
		Type:    toInt(body["type"]),
		Sort:    toInt(body["sort"]),
		StartAt: strings.TrimSpace(toStr(body["startAt"])),
		EndAt:   strings.TrimSpace(toStr(body["endAt"])),
	}
	n.Enabled = true
	if v, ok := body["enabled"]; ok {
		n.Enabled = toBool(v)
	}
	if n.Title == "" {
		// PHP answers 400 here but keeps HTTP 200.
		writeCode(w, http.StatusOK, 400, "标题不能为空")
		return
	}
	if n.Type <= 0 {
		n.Type = 1
	}
	version, err := s.saveNotice(r.Context(), n)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "保存成功", "version": version})
}

func (s *srv) actionAdminToggle(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	id := toInt(body["id"])
	enabled := toBool(body["enabled"])
	_, ok, err := s.toggleNotice(r.Context(), id, enabled)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	if !ok {
		writeCode(w, http.StatusOK, 404, "公告不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "ok"})
}

func (s *srv) actionAdminDelete(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	id := toInt(body["id"])
	version, ok, err := s.deleteNotice(r.Context(), id)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	if !ok {
		writeCode(w, http.StatusOK, 404, "公告不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "已删除", "version": version})
}

func (s *srv) actionAdminReorder(w http.ResponseWriter, r *http.Request) {
	body := jsonBody(r)
	id := toInt(body["id"])
	dir := toStr(body["direction"])
	if dir == "" {
		dir = "up"
	}
	version, msg, err := s.reorderNotice(r.Context(), id, dir)
	if err != nil {
		if err.Error() == "not found" {
			writeCode(w, http.StatusOK, 404, "公告不存在")
			return
		}
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	if msg != "" {
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": msg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "ok", "version": version})
}

// ---------------------------------------------------------------- performance

func (s *srv) actionPerformance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeCode(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "仅支持 GET")
		return
	}
	if s.d == nil || s.d.Monitor == nil {
		writeCode(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "性能监控未初始化")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "metrics": s.d.Monitor.Snapshot()})
}

// ---------------------------------------------------------------- helpers

// jsonBody decodes the cached request body as a JSON object (empty on error,
// matching PHP's jsonBody()).
func jsonBody(r *http.Request) map[string]any {
	raw := httpx.Body(r)
	if raw == nil && r.Body != nil {
		// The main router normally caches the body; fall back for direct calls.
		defer r.Body.Close()
		raw, _ = io.ReadAll(io.LimitReader(r.Body, 8<<20))
	}
	out := map[string]any{}
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// mergeParams mirrors array_merge($_GET, jsonBody()).
func mergeParams(r *http.Request, body map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	for k, v := range body {
		out[k] = v
	}
	return out
}

func nowUnix() int64 { return nowTime().Unix() }

func marshalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func unmarshalJSON(raw string, v any) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("empty")
	}
	return json.Unmarshal([]byte(raw), v)
}
