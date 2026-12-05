package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func scopedPlaylistID(srcUID, rawID string) string {
	if strings.TrimSpace(rawID) == "" {
		return ""
	}
	return migrationPlaylistID("uid:"+srcUID, rawID)
}
func mergeSongs(base, extra []Song) []Song {
	seen := map[string]bool{}
	for _, s := range base {
		if s != nil {
			seen[songKey(s)] = true
		}
	}
	for _, s := range extra {
		if s == nil {
			continue
		}
		key := songKey(s)
		if str(s, "id") == "" || seen[key] {
			continue
		}
		base = append(base, s)
		seen[key] = true
	}
	return base
}
func songsFromAny(v any) []Song {
	out := make([]Song, 0)
	for _, raw := range asSlice(v) {
		if m := asMap(raw); m != nil {
			out = append(out, Song(m))
		}
	}
	return out
}
func (h *handler) collectAccountData(ctx context.Context, uid string) (map[string]any, error) {
	return ExportAccountData(ctx, h.db, uid)
}

// All reads use q, preserving a single SQL snapshot without re-entering the pool.
func (h *handler) collectAccountDataQ(ctx context.Context, q dbq, uid string) (map[string]any, error) {
	u, err := readMigrationUser(ctx, q, uid)
	if err != nil {
		return nil, err
	}
	lib, err := h.loadLibrary(ctx, q, uid)
	if err != nil {
		return nil, err
	}
	library := lib.toMap()
	delete(library, "revision")
	delete(library, "updatedAt")
	delete(library, "deletedPlaylists")
	delete(library, "deletedPlaylistSongs")
	delete(library, "deletedFavorites")
	sec, plays, err := totalsQ(ctx, q, uid)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT "+historyEntryColumns+" FROM history WHERE uid = ? ORDER BY source ASC, song_id ASC", uid)
	if err != nil {
		return nil, err
	}
	entries, err := scanHistoryRows(rows)
	if err != nil {
		return nil, err
	}
	history := make([]any, 0, len(entries))
	for _, e := range entries {
		history = append(history, e.toMap())
	}
	ids := func(query string) ([]any, error) {
		rows, e := q.QueryContext(ctx, query, uid)
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		out := []any{}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				return nil, e
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}
	friends, err := ids("SELECT friend_uid FROM friendships WHERE uid = ? ORDER BY created_at ASC, friend_uid ASC")
	if err != nil {
		return nil, err
	}
	likes, err := ids("SELECT liker_uid FROM likes WHERE target_uid = ? ORDER BY created_at ASC, liker_uid ASC")
	if err != nil {
		return nil, err
	}
	vrows, err := q.QueryContext(ctx, "SELECT visitor_id, visitor_name, visitor_avatar, time FROM visits WHERE uid = ? ORDER BY updated_at DESC LIMIT 50", uid)
	if err != nil {
		return nil, err
	}
	visits := []any{}
	for vrows.Next() {
		var id, name, avatar, stamp string
		if err = vrows.Scan(&id, &name, &avatar, &stamp); err != nil {
			vrows.Close()
			return nil, err
		}
		visits = append(visits, map[string]any{"visitorId": id, "visitorName": name, "visitorAvatar": avatar, "time": stamp})
	}
	err = vrows.Err()
	vrows.Close()
	if err != nil {
		return nil, err
	}
	providers, err := ids("SELECT provider FROM source_cookies WHERE uid = ? ORDER BY provider")
	if err != nil {
		return nil, err
	}
	saved := map[string]bool{}
	for _, p := range providers {
		saved[phpString(p)] = true
	}
	return map[string]any{
		"schema": 1, "origin": map[string]any{"uid": u.uid}, "exportedAt": nowISO(),
		"profile": map[string]any{"username": u.username, "nickname": u.nickname, "avatar": u.avatar, "bio": u.bio, "profileTheme": u.profileTheme, "statusEmoji": u.statusEmoji, "statusText": u.statusText, "statusCover": u.statusCover, "statusSong": u.statusSong, "statusLyric": u.statusLyric, "banner": u.banner, "wallpaper": u.wallpaper, "listenId": u.listenID, "createdAt": u.createdAtISO, "historyPublic": u.historyPublic, "favoritePinnedKeys": append([]string{}, u.pinnedKeys...), "favoriteCustomOrder": append([]string{}, u.customOrder...)},
		"library": library, "history": map[string]any{"items": history, "totals": map[string]any{"listenSec": sec, "playCount": plays}},
		"social":   map[string]any{"friendUids": friends, "likesReceived": likes, "visits": visits},
		"bindings": map[string]any{"neteaseUid": u.neteaseUID, "qqUin": u.qqUIN, "neteaseCookieSaved": saved[providerNetease], "qqCookieSaved": saved[providerQQ]},
	}, nil
}

func (h *handler) applyToAccount(ctx context.Context, uid string, data map[string]any, srcUID, mode string) (map[string]int, error) {
	result, err := RunMigration(ctx, h.db, MigrationOptions{TargetUID: uid, Payload: data, Mode: mode})
	return result.Stats, err
}
func (h *handler) applyToAccountTx(ctx context.Context, tx *sql.Tx, uid string, data map[string]any, origin, mode string) (map[string]int, error) {
	stats := map[string]int{"playlists": 0, "favorites": 0, "history": 0, "friends": 0}
	cur, err := readMigrationUser(ctx, tx, uid)
	if err != nil {
		return stats, err
	}
	profile := asMap(data["profile"])
	fields := []struct {
		key, column, value string
		max                int
	}{{"nickname", "nickname", cur.nickname, 64}, {"avatar", "avatar", cur.avatar, 1024}, {"bio", "bio", cur.bio, 255}, {"profileTheme", "profile_theme", cur.profileTheme, 32}, {"statusEmoji", "status_emoji", cur.statusEmoji, 32}, {"statusText", "status_text", cur.statusText, 255}, {"statusCover", "status_cover", cur.statusCover, 1024}, {"statusSong", "status_song", cur.statusSong, 255}, {"statusLyric", "status_lyric", cur.statusLyric, 1024}, {"banner", "banner", cur.banner, 1024}, {"wallpaper", "wallpaper", cur.wallpaper, 1024}}
	sets := []string{}
	args := []any{}
	for _, f := range fields {
		incoming := truncRunes(strings.TrimSpace(str(profile, f.key)), f.max)
		if incoming != "" && (f.value == "" || (f.key == "nickname" && f.value == cur.username)) {
			sets = append(sets, f.column+" = ?")
			args = append(args, incoming)
		}
	}
	for _, f := range []struct {
		key, col string
		current  []string
	}{{"favoritePinnedKeys", "favorite_pinned_keys", cur.pinnedKeys}, {"favoriteCustomOrder", "favorite_custom_order", cur.customOrder}} {
		if len(f.current) == 0 {
			if incoming := normalizeSongKeys(stringsFromAny(profile[f.key])); len(incoming) > 0 {
				sets = append(sets, f.col+" = ?")
				args = append(args, string(jsonBytes(incoming)))
			}
		}
	}
	if len(sets) > 0 {
		args = append(args, uid)
		if _, err = tx.ExecContext(ctx, "UPDATE users SET "+strings.Join(sets, ", ")+" WHERE uid = ?", args...); err != nil {
			return stats, err
		}
	}
	lib, err := h.loadLibrary(ctx, tx, uid)
	if err != nil {
		return stats, err
	}
	next, planned := migrationLibrary(lib, data, origin, mode)
	stats = planned
	if !sameMigrationJSON(lib.toMap(), next.toMap()) {
		next.revision = lib.revision + 1
		next.updatedAt = nowISO()
		if err = h.saveLibrary(ctx, tx, uid, next); err != nil {
			return stats, err
		}
	}
	stats["history"], err = mergeMigrationHistory(ctx, tx, uid, data)
	if err != nil {
		return stats, err
	}
	sourceUID := strings.TrimPrefix(origin, "uid:")
	seen := map[string]bool{}
	for _, raw := range asSlice(asMap(data["social"])["friendUids"]) {
		peer := phpString(raw)
		if peer == "" || peer == uid || peer == sourceUID || seen[peer] {
			continue
		}
		seen[peer] = true
		var exists, already int
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE uid = ?", peer).Scan(&exists); err != nil {
			return stats, err
		}
		if exists == 0 {
			continue
		}
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM friendships WHERE uid = ? AND friend_uid = ?", uid, peer).Scan(&already); err != nil {
			return stats, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT IGNORE INTO friendships (uid,friend_uid,created_at) VALUES (?,?,UTC_TIMESTAMP(3)),(?,?,UTC_TIMESTAMP(3))", uid, peer, peer, uid); err != nil {
			return stats, err
		}
		if already == 0 {
			stats["friends"]++
		}
	}
	seen = map[string]bool{}
	for _, raw := range asSlice(asMap(data["social"])["likesReceived"]) {
		peer := phpString(raw)
		if peer == "" || peer == uid || peer == sourceUID || seen[peer] {
			continue
		}
		seen[peer] = true
		var exists int
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE uid = ?", peer).Scan(&exists); err != nil {
			return stats, err
		}
		if exists == 0 {
			continue
		}
		if _, err = tx.ExecContext(ctx, "INSERT IGNORE INTO likes (target_uid,liker_uid,created_at) VALUES (?,?,UTC_TIMESTAMP(3))", uid, peer); err != nil {
			return stats, err
		}
	}
	visits := []any{}
	for _, raw := range asSlice(asMap(data["social"])["visits"]) {
		v := asMap(raw)
		if v != nil && str(v, "visitorId") != "" && str(v, "visitorId") != uid && str(v, "visitorId") != sourceUID {
			visits = append(visits, v)
		}
	}
	if len(visits) > 0 {
		if _, err = h.mergeVisits(ctx, tx, uid, visits); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

func (h *handler) mergeVisits(ctx context.Context, q dbq, uid string, incoming []any) ([]map[string]any, error) {
	rows, err := q.QueryContext(ctx, "SELECT visitor_id,visitor_name,visitor_avatar,time FROM visits WHERE uid = ? ORDER BY updated_at DESC,visitor_id ASC", uid)
	if err != nil {
		return nil, err
	}
	merged := []map[string]any{}
	seen := map[string]bool{}
	for rows.Next() {
		var id, name, avatar, stamp string
		if err = rows.Scan(&id, &name, &avatar, &stamp); err != nil {
			rows.Close()
			return nil, err
		}
		merged = append(merged, map[string]any{"visitorId": id, "visitorName": name, "visitorAvatar": avatar, "time": stamp})
		seen[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, raw := range incoming {
		v := asMap(raw)
		id := str(v, "visitorId")
		if id != "" && !seen[id] {
			merged = append(merged, v)
			seen[id] = true
		}
	}
	if len(merged) > 50 {
		merged = merged[:50]
	}
	if _, err = q.ExecContext(ctx, "DELETE FROM visits WHERE uid = ?", uid); err != nil {
		return nil, err
	}
	base := time.Now().UTC()
	for i, v := range merged {
		if _, err = q.ExecContext(ctx, "INSERT INTO visits (uid,visitor_id,visitor_name,visitor_avatar,time,updated_at) VALUES (?,?,?,?,?,?)", uid, truncRunes(str(v, "visitorId"), 64), truncRunes(str(v, "visitorName"), 64), truncRunes(str(v, "visitorAvatar"), 1024), truncRunes(str(v, "time"), 40), base.Add(-time.Duration(i)*time.Second)); err != nil {
			return nil, err
		}
	}
	return merged, nil
}
func (h *handler) purgeAccount(ctx context.Context, uid string) (map[string]int, error) {
	return DeleteAccount(ctx, h.db, uid)
}
func rowsAffected(res sql.Result) (int, error) { n, e := res.RowsAffected(); return int(n), e }
func (h *handler) migrationFailure(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrInvalidMigration) {
		h.fail(w, r, http.StatusBadRequest, err.Error())
	} else if errors.Is(err, ErrMigrationAccountNotFound) {
		h.fail(w, r, http.StatusNotFound, "账号不存在")
	} else {
		h.failInternal(w, r, err)
	}
}
func (h *handler) requireMigrationPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		h.fail(w, r, http.StatusMethodNotAllowed, "仅支持POST")
		return false
	}
	return true
}
func (h *handler) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if !h.requireMigrationPost(w, r) {
		return
	}
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	password := str(input, "password")
	if password == "" || !verifyPassword(me.passwordHash, password) {
		h.fail(w, r, http.StatusUnauthorized, "密码错误，无法注销")
		return
	}
	stats, err := h.purgeAccount(r.Context(), me.uid)
	if err != nil {
		h.migrationFailure(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"deleted": stats, "message": "账户已永久删除；共享媒体保留，待离线清理"})
}
func (h *handler) handleAccountMigrate(w http.ResponseWriter, r *http.Request) {
	if !h.requireMigrationPost(w, r) {
		return
	}
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var src *userRow
	var err error
	deleteSource, err := ParseMigrationDelete(input["deleteSource"])
	if err != nil {
		h.migrationFailure(w, r, err)
		return
	}
	if token := strings.TrimSpace(str(input, "sourceToken")); token != "" {
		var id string
		err = h.db.QueryRowContext(ctx, "SELECT user_id FROM sessions WHERE token_hash = ? AND expires_at > UTC_TIMESTAMP(3)", tokenHash(token)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			h.fail(w, r, http.StatusUnauthorized, "源账号登录已失效，请用账号密码重试")
			return
		}
		if err == nil {
			src, err = h.userByID(ctx, id)
		}
	} else {
		username := strings.ToLower(strings.TrimSpace(str(input, "sourceUsername")))
		password := str(input, "sourcePassword")
		if username == "" || password == "" {
			h.fail(w, r, http.StatusBadRequest, "请提供源账号的用户名与密码")
			return
		}
		src, err = h.userByUsername(ctx, username)
		if err == nil && (src == nil || !verifyPassword(src.passwordHash, password)) {
			h.fail(w, r, http.StatusUnauthorized, "源账号密码错误")
			return
		}
	}
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if src == nil {
		h.fail(w, r, http.StatusNotFound, "源账号不存在")
		return
	}
	if src.banned {
		h.fail(w, r, http.StatusForbidden, "源账号已被禁用，无法迁移")
		return
	}
	result, err := RunMigration(ctx, h.db, MigrationOptions{SourceUID: src.uid, TargetUID: me.uid, Mode: str(input, "mode"), DeleteSource: deleteSource, ConfirmUsername: src.username, RejectBannedSource: true, AllowSocialImport: true})
	if err != nil {
		h.migrationFailure(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"stats": result.Stats, "purged": result.Purged, "source": map[string]any{"username": src.username, "nickname": src.nickname}, "message": fmt.Sprintf("迁移完成：处理歌单 %d，新增收藏 %d，历史变更 %d，新增好友 %d；共享媒体保留", result.Stats["playlists"], result.Stats["favorites"], result.Stats["history"], result.Stats["friends"])})
}
func (h *handler) handleAccountExport(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	data, err := h.collectAccountData(r.Context(), me.uid)
	if err != nil {
		h.migrationFailure(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"data": data})
}
func (h *handler) handleAccountImport(w http.ResponseWriter, r *http.Request) {
	if !h.requireMigrationPost(w, r) {
		return
	}
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	data := asMap(input["data"])
	if data == nil {
		h.fail(w, r, http.StatusBadRequest, "备份内容无效")
		return
	}
	result, err := RunMigration(r.Context(), h.db, MigrationOptions{TargetUID: me.uid, Payload: data, Mode: str(input, "mode")})
	if err != nil {
		h.migrationFailure(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"stats": result.Stats, "warnings": result.Warnings, "message": "导入完成；恢复个人资料、云库、历史和访问记录；好友/点赞需管理员或源账号授权"})
}
