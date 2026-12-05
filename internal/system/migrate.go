package system

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"ammusic/internal/accounts"
)

// Migration-specific lookups select only required public columns and preserve
// database failures instead of turning an outage into a misleading 404.
func (s *srv) findMigrationUser(ctx context.Context, key string) (userRow, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return userRow{}, fmt.Errorf("%w: 账号标识为空", accounts.ErrInvalidMigration)
	}
	var u userRow
	err := s.d.DB.QueryRowContext(ctx, "SELECT uid,username,nickname,banned,netease_uid,qq_uin FROM users WHERE uid=? OR username=? ORDER BY (uid=?) DESC LIMIT 1", key, key, key).Scan(&u.UID, &u.Username, &u.Nickname, &u.Banned, &u.NeteaseUID, &u.QQUin)
	if errors.Is(err, sql.ErrNoRows) {
		return u, accounts.ErrMigrationAccountNotFound
	}
	return u, err
}
func scopePrefix(uid string) string { return accounts.MigrationNamespace("uid:" + uid) }
func migrationMode(body map[string]any) string {
	mode := toStr(body["mode"])
	if mode == "" {
		mode = "merge"
	}
	return mode
}
func (s *srv) migrationError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	message := "账户迁移失败，请检查服务日志或数据库连接"
	if errors.Is(err, accounts.ErrInvalidMigration) {
		status = http.StatusBadRequest
		message = err.Error()
	} else if errors.Is(err, accounts.ErrMigrationAccountNotFound) {
		status = http.StatusNotFound
		message = "源账号或目标账号不存在"
	}
	writeCode(w, status, status, message)
}
func migrationMethod(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	for _, method := range allowed {
		if r.Method == method {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeCode(w, http.StatusMethodNotAllowed, 405, "请求方法不支持")
	return false
}
func (s *srv) confirmUsername(w http.ResponseWriter, body map[string]any, src userRow) bool {
	if given := strings.TrimSpace(toStr(body["confirmUsername"])); given == "" || !strings.EqualFold(given, src.Username) {
		writeCode(w, 400, 400, "二次确认失败：请输入源账号用户名「"+src.Username+"」")
		return false
	}
	return true
}
func (s *srv) migrationUsers(ctx context.Context, body map[string]any) (userRow, userRow, error) {
	key := toStr(body["sourceUid"])
	if key == "" {
		key = toStr(body["sourceUsername"])
	}
	src, err := s.findMigrationUser(ctx, key)
	if err != nil {
		return src, userRow{}, err
	}
	dst, err := s.findMigrationUser(ctx, toStr(body["targetUid"]))
	if err != nil {
		return src, dst, err
	}
	if src.UID == dst.UID {
		return src, dst, fmt.Errorf("%w: 源账号与目标账号相同", accounts.ErrInvalidMigration)
	}
	return src, dst, nil
}

func (s *srv) actionMigratePreview(w http.ResponseWriter, r *http.Request) {
	if !migrationMethod(w, r, http.MethodGet, http.MethodPost) {
		return
	}
	body := mergeParams(r, jsonBody(r))
	src, dst, err := s.migrationUsers(r.Context(), body)
	if err != nil {
		s.migrationError(w, err)
		return
	}
	preview, err := accounts.PreviewMigration(r.Context(), s.d.DB, accounts.MigrationOptions{SourceUID: src.UID, TargetUID: dst.UID, Mode: migrationMode(body), DeleteSource: toBool(body["deleteSource"])})
	if err != nil {
		s.migrationError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"code": 0, "preview": preview})
}
func (s *srv) migrationAudit(action, target, mode string) func(context.Context, *sql.Tx, accounts.MigrationResult) error {
	return func(ctx context.Context, tx *sql.Tx, result accounts.MigrationResult) error {
		stats, err := json.Marshal(result.Stats)
		if err != nil {
			return err
		}
		sourceID := result.SourceUID
		if sourceID == "" {
			sourceID = "json-backup"
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO system_migrate_log(at,action,source_id,source_username,target_id,target_username,mode,stats_json,source_deleted) VALUES(?,?,?,?,?,?,?,?,?)", nowString(), action, sourceID, result.SourceUsername, target, result.TargetUsername, mode, string(stats), boolToInt(result.Purged != nil))
		return err
	}
}
func (s *srv) actionMigrate(w http.ResponseWriter, r *http.Request) {
	if !migrationMethod(w, r, http.MethodPost) {
		return
	}
	body := jsonBody(r)
	src, dst, err := s.migrationUsers(r.Context(), body)
	if err != nil {
		s.migrationError(w, err)
		return
	}
	if !s.confirmUsername(w, body, src) {
		return
	}
	mode := migrationMode(body)
	ctx := r.Context()
	result, err := accounts.RunMigration(ctx, s.d.DB, accounts.MigrationOptions{SourceUID: src.UID, TargetUID: dst.UID, Mode: mode, DeleteSource: toBool(body["deleteSource"]), ConfirmUsername: toStr(body["confirmUsername"]), Audit: s.migrationAudit("migrate", dst.UID, mode)})
	if err != nil {
		s.migrationError(w, err)
		return
	}
	writeMigrationResult(w, result)
}
func writeMigrationResult(w http.ResponseWriter, result accounts.MigrationResult) {
	message := fmt.Sprintf("迁移完成：处理歌单 %d，新增收藏 %d，历史变更 %d，新增好友 %d", result.Stats["playlists"], result.Stats["favorites"], result.Stats["history"], result.Stats["friends"])
	if result.Purged != nil {
		message += "；源账号已删除，共享媒体文件保留"
	}
	writeJSON(w, 200, map[string]any{"code": 0, "stats": result.Stats, "purged": result.Purged, "warnings": result.Warnings, "message": message})
}

// A same-name account on another server is not evidence of local ownership.
// Only an exported immutable origin UID matching both local UID and username
// enables deletion; execution transfers the current local source, not stale JSON.
func (s *srv) jsonMigrationOptions(ctx context.Context, body map[string]any) (accounts.MigrationOptions, error) {
	opts := accounts.MigrationOptions{AllowSocialImport: true, Mode: migrationMode(body), DeleteSource: toBool(body["deleteSource"]), ConfirmUsername: toStr(body["confirmUsername"])}
	dst, err := s.findMigrationUser(ctx, toStr(body["targetUid"]))
	if err != nil {
		return opts, err
	}
	opts.TargetUID = dst.UID
	raw, ok := body["payload"].(map[string]any)
	if !ok {
		return opts, fmt.Errorf("%w: 缺少payload备份对象", accounts.ErrInvalidMigration)
	}
	data, err := accounts.ValidateMigrationPayload(raw)
	if err != nil {
		return opts, err
	}
	opts.Payload = data
	origin, _ := data["origin"].(map[string]any)
	originUID := toStr(origin["uid"])
	profile, _ := data["profile"].(map[string]any)
	if originUID != "" && originUID != dst.UID {
		src, err := s.findMigrationUser(ctx, originUID)
		if err != nil && !errors.Is(err, accounts.ErrMigrationAccountNotFound) {
			return opts, err
		}
		if err == nil && src.UID == originUID && strings.EqualFold(src.Username, toStr(profile["username"])) {
			opts.SourceUID = src.UID
		}
	}
	if opts.DeleteSource && opts.SourceUID == "" {
		return opts, fmt.Errorf("%w: 备份无法验证本服源账号，不能删除源账号", accounts.ErrInvalidMigration)
	}
	return opts, nil
}
func (s *srv) actionMigrateJSONPreview(w http.ResponseWriter, r *http.Request) {
	if !migrationMethod(w, r, http.MethodPost) {
		return
	}
	opts, err := s.jsonMigrationOptions(r.Context(), jsonBody(r))
	if err != nil {
		s.migrationError(w, err)
		return
	}
	preview, err := accounts.PreviewMigration(r.Context(), s.d.DB, opts)
	if err != nil {
		s.migrationError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"code": 0, "preview": preview})
}
func (s *srv) actionMigrateJSON(w http.ResponseWriter, r *http.Request) {
	if !migrationMethod(w, r, http.MethodPost) {
		return
	}
	opts, err := s.jsonMigrationOptions(r.Context(), jsonBody(r))
	if err != nil {
		s.migrationError(w, err)
		return
	}
	opts.Audit = s.migrationAudit("import-json", opts.TargetUID, opts.Mode)
	ctx := r.Context()
	result, err := accounts.RunMigration(ctx, s.d.DB, opts)
	if err != nil {
		s.migrationError(w, err)
		return
	}
	writeMigrationResult(w, result)
}
func (s *srv) actionAdminExport(w http.ResponseWriter, r *http.Request) {
	if !migrationMethod(w, r, http.MethodGet) {
		return
	}
	key := r.URL.Query().Get("uid")
	if key == "" {
		key = r.URL.Query().Get("targetUid")
	}
	u, err := s.findMigrationUser(r.Context(), key)
	if err != nil {
		s.migrationError(w, err)
		return
	}
	data, err := accounts.ExportAccountData(r.Context(), s.d.DB, u.UID)
	if err != nil {
		s.migrationError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"code": 0, "data": data})
}
