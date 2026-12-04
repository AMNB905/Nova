package system

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"net/http"
)

// userRow is the defensive view of one Accounts user row (table owned by the
// Accounts package; column names are probed, never assumed).
type userRow struct {
	UID          string
	Username     string
	Nickname     string
	Avatar       string
	Bio          string
	ListenID     string
	CreatedAt    string
	LastActiveAt string
	Banned       bool
	NeteaseUID   string
	QQUin        string
}

func (s *srv) users(ctx context.Context) ([]userRow, error) {
	if !s.tableExists(ctx, "users") {
		return []userRow{}, nil
	}
	rows, err := s.queryRows(ctx, "SELECT * FROM users")
	if err != nil {
		return nil, err
	}
	out := make([]userRow, 0, len(rows))
	for _, m := range rows {
		u := userRow{
			UID:          pick(m, "uid", "id", "user_id"),
			Username:     pick(m, "username", "name"),
			Nickname:     pick(m, "nickname"),
			Avatar:       pick(m, "avatar"),
			Bio:          pick(m, "bio"),
			ListenID:     pick(m, "listen_id", "listenid"),
			CreatedAt:    pick(m, "created_at", "createdat"),
			LastActiveAt: pick(m, "last_active_at", "lastactiveat"),
			Banned:       parseBoolish(pick(m, "banned")),
			NeteaseUID:   pick(m, "netease_uid", "neteaseuid"),
			QQUin:        pick(m, "qq_uin", "qq_uin"),
		}
		if u.UID != "" {
			out = append(out, u)
		}
	}
	return out, nil
}

func parseBoolish(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func (s *srv) findUser(ctx context.Context, idOrName string) (userRow, bool) {
	key := strings.TrimSpace(idOrName)
	if key == "" {
		return userRow{}, false
	}
	all, err := s.users(ctx)
	if err != nil {
		return userRow{}, false
	}
	for _, u := range all {
		if u.UID == key {
			return u, true
		}
	}
	for _, u := range all {
		if strings.EqualFold(u.Username, key) {
			return u, true
		}
	}
	return userRow{}, false
}

// groupCounts runs "SELECT <col>, COUNT(*) ... GROUP BY <col>".
func (s *srv) groupCounts(ctx context.Context, query string) map[string]int64 {
	out := map[string]int64{}
	rows, err := s.d.DB.QueryContext(ctx, query)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var key sql.NullString
		var n int64
		if rows.Scan(&key, &n) == nil && key.String != "" {
			out[key.String] = n
		}
	}
	return out
}

type userStat struct {
	Sessions     int64
	Playlists    int64
	HistorySongs int64
	ListenMin    int64
	PlayCount    int64
}

func (s *srv) userStats(ctx context.Context) map[string]*userStat {
	stats := map[string]*userStat{}
	get := func(uid string) *userStat {
		st, ok := stats[uid]
		if !ok {
			st = &userStat{}
			stats[uid] = st
		}
		return st
	}
	for uid, n := range s.groupCounts(ctx, "SELECT user_id, COUNT(*) FROM sessions WHERE expires_at > UTC_TIMESTAMP(3) GROUP BY user_id") {
		get(uid).Sessions = n
	}
	for uid, n := range s.groupCounts(ctx, "SELECT uid, COUNT(*) FROM playlists GROUP BY uid") {
		get(uid).Playlists = n
	}
	for uid, n := range s.groupCounts(ctx, "SELECT uid, COUNT(*) FROM history GROUP BY uid") {
		get(uid).HistorySongs = n
	}
	for uid, n := range s.groupCounts(ctx, "SELECT uid, COALESCE(SUM(play_count),0) FROM history GROUP BY uid") {
		get(uid).PlayCount = n
	}
	for uid, n := range s.groupCounts(ctx, "SELECT uid, FLOOR(GREATEST(0, COALESCE(listen_sec,0))/60) FROM history_totals") {
		get(uid).ListenMin = n
	}
	return stats
}

func (s *srv) sourceBindings(ctx context.Context) (netease, qq map[string]bool) {
	netease, qq = map[string]bool{}, map[string]bool{}
	rows, err := s.queryRows(ctx, "SELECT uid, provider FROM source_cookies")
	if err != nil {
		return netease, qq
	}
	for _, m := range rows {
		switch strings.ToLower(m["provider"]) {
		case "netease":
			netease[m["uid"]] = true
		case "qq":
			qq[m["uid"]] = true
		}
	}
	return netease, qq
}

func truncRunes(v string, max int) string {
	r := []rune(v)
	if len(r) <= max {
		return v
	}
	return string(r[:max])
}

// ---------------------------------------------------------------- overview

func (s *srv) actionAdminOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := s.users(ctx)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	now := nowTime()
	online, banned, new24 := 0, 0, 0
	for _, u := range users {
		if t, ok := parseTimeFlexible(u.LastActiveAt); ok && now.Sub(t) <= 90*time.Second {
			online++
		}
		if u.Banned {
			banned++
		}
		if t, ok := parseTimeFlexible(u.CreatedAt); ok && now.Sub(t) <= 24*time.Hour {
			new24++
		}
	}
	version, items, err := s.loadNotices(ctx)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	enabled := 0
	for _, it := range items {
		if it.Enabled {
			enabled++
		}
	}
	cookies := s.cookieList(r)
	managed := 0
	for _, c := range cookies {
		if c.Managed {
			managed++
		}
	}
	rel, err := s.loadRelease(ctx)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	xk := s.xkStatus(ctx)

	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0,
		"users": map[string]any{
			"total": len(users), "online": online, "banned": banned, "new24h": new24,
		},
		"notices": map[string]any{
			"total": len(items), "enabled": enabled, "version": version,
		},
		"release": rel,
		"cookies": map[string]any{
			"total": len(cookies), "managed": managed,
		},
		"xk": map[string]any{
			"generated":  xk.Generated,
			"ageSeconds": xk.AgeSeconds,
			"categories": xk.Categories,
			"authors":    xk.Authors,
		},
		"server": map[string]any{
			"php":  runtime.Version(),
			"time": now.In(shanghai).Format("2006-01-02 15:04:05"),
		},
	})
}

// ---------------------------------------------------------------- list

func (s *srv) actionAdminUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := s.users(ctx)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	stats := s.userStats(ctx)
	netease, qq := s.sourceBindings(ctx)
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q == "" {
		q = strings.ToLower(strings.TrimSpace(r.FormValue("q")))
	}
	now := nowTime()
	items := make([]map[string]any, 0, len(users))
	for _, u := range users {
		if q != "" && !strings.Contains(strings.ToLower(u.Username), q) && !strings.Contains(strings.ToLower(u.Nickname), q) {
			continue
		}
		st := stats[u.UID]
		if st == nil {
			st = &userStat{}
		}
		online := false
		if t, ok := parseTimeFlexible(u.LastActiveAt); ok && now.Sub(t) <= 90*time.Second {
			online = true
		}
		items = append(items, map[string]any{
			"id":            u.UID,
			"username":      u.Username,
			"nickname":      u.Nickname,
			"avatar":        u.Avatar,
			"bio":           truncRunes(u.Bio, 80),
			"listenId":      u.ListenID,
			"createdAt":     u.CreatedAt,
			"lastActiveAt":  u.LastActiveAt,
			"online":        online,
			"banned":        u.Banned,
			"sessions":      st.Sessions,
			"playlists":     st.Playlists,
			"historySongs":  st.HistorySongs,
			"listenMinutes": st.ListenMin,
			"playCount":     st.PlayCount,
			"neteaseBound":  u.NeteaseUID != "",
			"qqBound":       u.QQUin != "",
			"neteaseCookie": netease[u.UID],
			"qqCookie":      qq[u.UID],
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		return toStr(items[i]["lastActiveAt"]) > toStr(items[j]["lastActiveAt"])
	})
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "total": len(items), "items": items})
}

// ---------------------------------------------------------------- save/ban

func (s *srv) actionAdminUserSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := jsonBody(r)
	uid := strings.TrimSpace(toStr(body["uid"]))
	if _, ok := s.findUser(ctx, uid); !ok {
		writeCode(w, http.StatusNotFound, 404, "用户不存在")
		return
	}
	banned := toBool(body["banned"])
	bannedAt := sql.NullString{}
	if banned {
		// DATETIME(3) column: MySQL cannot parse RFC3339 offsets.
		bannedAt = sql.NullString{String: nowTime().UTC().Format("2006-01-02 15:04:05"), Valid: true}
	}
	cols := s.tableColumns(ctx, "users")
	if _, ok := cols["banned"]; !ok {
		writeCode(w, http.StatusInternalServerError, 500, "保存失败：Accounts 数据目录不可写")
		return
	}
	if _, ok := cols["banned_at"]; ok {
		if _, err := s.d.DB.ExecContext(ctx, "UPDATE users SET banned=?, banned_at=? WHERE uid=?", boolToInt(banned), bannedAt, uid); err != nil {
			writeCode(w, http.StatusInternalServerError, 500, "保存失败：Accounts 数据目录不可写")
			return
		}
	} else {
		if _, err := s.d.DB.ExecContext(ctx, "UPDATE users SET banned=? WHERE uid=?", boolToInt(banned), uid); err != nil {
			writeCode(w, http.StatusInternalServerError, 500, "保存失败：Accounts 数据目录不可写")
			return
		}
	}
	revoked := int64(0)
	if banned {
		revoked = s.revokeSessions(ctx, uid)
	}
	msg := "已解封：恢复登录与正常使用"
	if banned {
		msg = "已禁用：登录被拒"
		if revoked > 0 {
			msg += "，" + int64ToString(revoked) + " 个会话已强制下线"
		} else {
			msg += "（无在线会话）"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "revoked": revoked, "message": msg})
}

func (s *srv) revokeSessions(ctx context.Context, uid string) int64 {
	res, err := s.d.DB.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", uid)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return n
}

func (s *srv) actionAdminUserPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := jsonBody(r)
	uid := strings.TrimSpace(toStr(body["uid"]))
	password := toStr(body["password"])
	if len(password) < 8 || len(password) > 128 {
		writeCode(w, http.StatusBadRequest, 400, "密码需 8~128 位")
		return
	}
	if _, ok := s.findUser(ctx, uid); !ok {
		writeCode(w, http.StatusNotFound, 404, "用户不存在")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, "保存失败：Accounts 数据目录不可写")
		return
	}
	if _, err := s.d.DB.ExecContext(ctx, "UPDATE users SET password_hash=? WHERE uid=?", string(hash), uid); err != nil {
		writeCode(w, http.StatusInternalServerError, 500, "保存失败：Accounts 数据目录不可写")
		return
	}
	revoked := s.revokeSessions(ctx, uid)
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "message": "密码已重置，该用户 " + int64ToString(revoked) + " 个会话已全部下线",
	})
}

// ---------------------------------------------------------------- delete

// purgeTables lists every Accounts table holding rows keyed by a user id.
var purgeTables = []struct{ table, col string }{
	{"sessions", "user_id"},
	{"playlists", "uid"},
	{"playlist_songs", "uid"},
	{"favorites", "uid"},
	{"library_meta", "uid"},
	{"library_tombstones", "uid"},
	{"history", "uid"},
	{"history_totals", "uid"},
	{"source_cookies", "uid"},
	{"friendships", "uid"},
	{"friend_requests", "to_uid"},
	{"friend_requests", "from_uid"},
	{"conversations", "owner_uid"},
	{"messages", "from_uid"},
	{"messages", "to_uid"},
	{"room_invites", "to_uid"},
	{"room_invites", "from_uid"},
	{"likes", "target_uid"},
	{"likes", "liker_uid"},
	{"visits", "uid"},
}

func (s *srv) purgeUser(ctx context.Context, uid string) (map[string]any, error) {
	stats := map[string]any{
		"user": 0, "sessions": 0, "library": 0, "history": 0, "cookies": 0,
		"avatars": 0, "friends": 0, "chats": 0, "messages": 0,
		"invites": 0, "likes": 0, "visits": 0,
	}
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, t := range purgeTables {
		if !s.tableExists(ctx, t.table) {
			continue
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM "+t.table+" WHERE "+t.col+"=?", uid)
		if err != nil {
			// Columns are probed defensively: a schema change must not abort
			// the whole purge.
			continue
		}
		n, _ := res.RowsAffected()
		switch t.table {
		case "sessions":
			stats["sessions"] = n
		case "history":
			stats["history"] = n
		case "source_cookies":
			stats["cookies"] = n
		case "library_meta":
			if n > 0 {
				stats["library"] = 1
			}
		case "friendships", "friend_requests":
			stats["friends"] = toInt(stats["friends"]) + n
		case "conversations":
			stats["chats"] = n
		case "messages":
			stats["messages"] = toInt(stats["messages"]) + n
		case "room_invites":
			stats["invites"] = toInt(stats["invites"]) + n
		case "likes":
			stats["likes"] = toInt(stats["likes"]) + n
		case "visits":
			stats["visits"] = n
		}
	}
	if s.tableExists(ctx, "users") {
		res, err := tx.ExecContext(ctx, "DELETE FROM users WHERE uid=?", uid)
		if err != nil {
			return stats, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stats["user"] = 1
		}
	}
	if err := tx.Commit(); err != nil {
		return stats, err
	}
	stats["avatars"] = s.removeAvatarFiles(uid)
	return stats, nil
}

func (s *srv) removeAvatarFiles(uid string) int64 {
	dir := filepath.Join(dataDir(s.d), "accounts", "avatars")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), uid+"-") {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			n++
		}
	}
	return n
}

func purgeMessage(stats map[string]any) string {
	flag := func(v any) string {
		if toInt(v) > 0 || v == true {
			return "✓"
		}
		return "–"
	}
	return "账号已永久删除" +
		"（用户" + flag(stats["user"]) +
		" 会话" + int64ToString(toInt(stats["sessions"])) +
		" 云库" + flag(stats["library"]) +
		" 历史" + int64ToString(toInt(stats["history"])) +
		" Cookie" + int64ToString(toInt(stats["cookies"])) +
		" 图片" + int64ToString(toInt(stats["avatars"])) +
		" 好友" + flag(stats["friends"]) +
		" 私聊" + flag(stats["chats"]) + "/" + int64ToString(toInt(stats["messages"])) +
		" 邀请" + flag(stats["invites"]) +
		" 点赞" + flag(stats["likes"]) +
		" 访问" + flag(stats["visits"]) + "）"
}

func (s *srv) actionAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := jsonBody(r)
	uid := strings.TrimSpace(toStr(body["uid"]))
	if _, ok := s.findUser(ctx, uid); !ok {
		writeCode(w, http.StatusNotFound, 404, "用户不存在")
		return
	}
	stats, err := s.purgeUser(ctx, uid)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "deleted": stats, "message": purgeMessage(stats)})
}

func (s *srv) actionAdminUserDeleteBatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := jsonBody(r)
	raw, _ := body["uids"].([]any)
	if len(raw) == 0 {
		writeCode(w, http.StatusBadRequest, 400, "缺少 uids（uid 数组）")
		return
	}
	seen := map[string]bool{}
	uids := make([]string, 0, len(raw))
	for _, v := range raw {
		uid := strings.TrimSpace(toStr(v))
		if uid == "" || seen[uid] {
			continue
		}
		seen[uid] = true
		uids = append(uids, uid)
	}
	if len(uids) > 200 {
		writeCode(w, http.StatusBadRequest, 400, "单次最多删除 200 个账号")
		return
	}
	if toStr(body["confirmText"]) != "删除" {
		writeCode(w, http.StatusBadRequest, 400, "二次确认失败：请输入「删除」以确认批量永久删除")
		return
	}
	for _, uid := range uids {
		if _, ok := s.findUser(ctx, uid); !ok {
			label := uid
			if label == "" {
				label = "空 uid"
			} else if len(label) > 12 {
				label = label[:12]
			}
			writeCode(w, http.StatusNotFound, 404, "存在无效或已不存在的账号（"+label+"），已全部取消，未删除任何账号")
			return
		}
	}
	total := map[string]any{
		"user": 0, "sessions": 0, "library": 0, "history": 0, "cookies": 0,
		"avatars": 0, "friends": 0, "chats": 0, "messages": 0,
		"invites": 0, "likes": 0, "visits": 0,
	}
	deleted := make([]string, 0, len(uids))
	sessions := make([]map[string]any, 0, len(uids))
	for _, uid := range uids {
		stats, err := s.purgeUser(ctx, uid)
		if err != nil {
			continue
		}
		deleted = append(deleted, uid)
		sessions = append(sessions, map[string]any{"uid": uid, "sessions": stats["sessions"]})
		for k := range total {
			total[k] = toInt(total[k]) + toInt(stats[k])
			if k == "user" || k == "library" {
				if toInt(total[k]) > 1 {
					total[k] = int64(1)
				}
			}
		}
	}
	msg := "已永久删除 " + int64ToString(int64(len(deleted))) + " 个账号" +
		"（用户" + int64ToString(toInt(total["user"])) +
		" 会话" + int64ToString(toInt(total["sessions"])) +
		" 云库" + int64ToString(toInt(total["library"])) +
		" 历史条目" + int64ToString(toInt(total["history"])) +
		" Cookie" + int64ToString(toInt(total["cookies"])) +
		" 图片" + int64ToString(toInt(total["avatars"])) +
		" 好友" + int64ToString(toInt(total["friends"])) +
		" 私聊" + int64ToString(toInt(total["chats"])) + "/" + int64ToString(toInt(total["messages"])) +
		" 邀请" + int64ToString(toInt(total["invites"])) +
		" 点赞" + int64ToString(toInt(total["likes"])) +
		" 访问" + int64ToString(toInt(total["visits"])) + "）"
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "deletedCount": len(deleted), "deleted": deleted,
		"stats": total, "sessions": sessions, "message": msg,
	})
}

var errUserMissing = errors.New("user not found")
