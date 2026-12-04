package accounts

import (
	"context"
	"crypto/md5"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Shared helpers: migration / export / import / purge
// ---------------------------------------------------------------------------

var scopedIDStrip = regexp.MustCompile(`[^A-Za-z0-9_\-]`)

// scopedPlaylistID ports mpqScopedPlaylistId(): "m<srcUid[:6]>-<cleanId[:24]>".
func scopedPlaylistID(srcUID, rawID string) string {
	clean := scopedIDStrip.ReplaceAllString(rawID, "")
	if clean == "" {
		return ""
	}
	if len(srcUID) > 6 {
		srcUID = srcUID[:6]
	}
	if len(clean) > 24 {
		clean = clean[:24]
	}
	return "m" + srcUID + "-" + clean
}

// mergeSongs ports mpqMergeSongs(): dedupe by the "key" field or source:id.
func mergeSongs(base, extra []Song) []Song {
	seen := map[string]bool{}
	keyOf := func(row Song) string {
		if k, ok := row["key"]; ok {
			if s := phpString(k); s != "" {
				return s
			}
		}
		return songKey(row)
	}
	for _, row := range base {
		if row != nil {
			seen[keyOf(row)] = true
		}
	}
	for _, row := range extra {
		if row == nil {
			continue
		}
		k := keyOf(row)
		if k == ":" || k == "" || seen[k] {
			continue
		}
		base = append(base, row)
		seen[k] = true
	}
	return base
}

func songsFromAny(v any) []Song {
	items := asSlice(v)
	out := make([]Song, 0, len(items))
	for _, item := range items {
		if m := asMap(item); m != nil {
			out = append(out, Song(m))
		}
	}
	return out
}

// collectAccountData ports mpqCollectAccountData(): every migratable piece of an
// account, excluding the password hash and source cookie contents.
func (h *handler) collectAccountData(ctx context.Context, uid string) (map[string]any, error) {
	u, err := h.userByID(ctx, uid)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, fmt.Errorf("account %s not found", uid)
	}
	lib, err := h.loadLibrary(ctx, h.db, uid)
	if err != nil {
		return nil, err
	}
	playlists := make([]any, 0, len(lib.playlists))
	for _, p := range lib.playlists {
		m := make(map[string]any, len(p.raw)+1)
		for k, v := range p.raw {
			m[k] = v
		}
		m["id"] = p.id()
		songs := make([]any, 0, len(p.songs))
		for _, s := range p.songs {
			songs = append(songs, map[string]any(s))
		}
		m["songs"] = songs
		playlists = append(playlists, m)
	}
	favorites := make([]any, 0, len(lib.favorites))
	for _, s := range lib.favorites {
		favorites = append(favorites, map[string]any(s))
	}

	_, playCount, listenSec, err := h.historyTotals(ctx, uid)
	if err != nil {
		return nil, err
	}
	hrows, err := h.db.QueryContext(ctx,
		"SELECT "+historyEntryColumns+" FROM history WHERE uid = ? ORDER BY source ASC, song_id ASC", uid)
	if err != nil {
		return nil, err
	}
	entries, err := scanHistoryRows(hrows)
	if err != nil {
		return nil, err
	}
	historyItems := make([]any, 0, len(entries))
	for _, e := range entries {
		historyItems = append(historyItems, e.toMap())
	}

	frows, err := h.db.QueryContext(ctx,
		"SELECT friend_uid FROM friendships WHERE uid = ? ORDER BY created_at ASC, friend_uid ASC", uid)
	if err != nil {
		return nil, err
	}
	friendUids := make([]any, 0)
	for frows.Next() {
		var fuid string
		if err := frows.Scan(&fuid); err != nil {
			frows.Close()
			return nil, err
		}
		friendUids = append(friendUids, fuid)
	}
	if err := frows.Err(); err != nil {
		frows.Close()
		return nil, err
	}
	frows.Close()

	lrows, err := h.db.QueryContext(ctx,
		"SELECT liker_uid FROM likes WHERE target_uid = ? ORDER BY created_at ASC, liker_uid ASC", uid)
	if err != nil {
		return nil, err
	}
	likesReceived := make([]any, 0)
	for lrows.Next() {
		var liker string
		if err := lrows.Scan(&liker); err != nil {
			lrows.Close()
			return nil, err
		}
		likesReceived = append(likesReceived, liker)
	}
	if err := lrows.Err(); err != nil {
		lrows.Close()
		return nil, err
	}
	lrows.Close()

	visitors, err := h.visitorsFor(ctx, uid, 50)
	if err != nil {
		return nil, err
	}
	visits := make([]any, 0, len(visitors))
	for _, v := range visitors {
		visits = append(visits, map[string]any{
			"visitorId":     v.visitorID,
			"visitorName":   v.visitorName,
			"visitorAvatar": v.visitorAvatar,
			"time":          v.time,
		})
	}

	return map[string]any{
		"exportedAt": nowISO(),
		"schema":     1,
		"profile": map[string]any{
			"username":     u.username,
			"nickname":     u.nickname,
			"avatar":       u.avatar,
			"bio":          u.bio,
			"profileTheme": u.profileTheme,
			"statusEmoji":  u.statusEmoji,
			"statusText":   u.statusText,
			"banner":       u.banner,
			"wallpaper":    u.wallpaper,
			"listenId":     u.listenID,
			"createdAt":    u.createdAtISO,
		},
		"library": map[string]any{
			"playlists": playlists,
			"favorites": favorites,
		},
		"history": map[string]any{
			"totals": map[string]any{
				"listenSec": listenSec,
				"playCount": playCount,
			},
			"items": historyItems,
		},
		"social": map[string]any{
			"friendUids":    friendUids,
			"likesReceived": likesReceived,
			"visits":        visits,
		},
		"bindings": map[string]any{
			"neteaseUid":         u.neteaseUID,
			"qqUin":              u.qqUIN,
			"neteaseCookieSaved": h.sourceCookieExists(ctx, uid, providerNetease),
			"qqCookieSaved":      h.sourceCookieExists(ctx, uid, providerQQ),
		},
	}, nil
}

// applyToAccount ports mpqApplyToAccount(): merge (or replace playlists/
// favorites) a collected payload into uid inside one transaction.
func (h *handler) applyToAccount(ctx context.Context, uid string, data map[string]any, srcUID, mode string) (map[string]int, error) {
	stats := map[string]int{"playlists": 0, "favorites": 0, "history": 0, "friends": 0}
	if strings.TrimSpace(uid) == "" || data == nil {
		return stats, fmt.Errorf("invalid migration context")
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	// 1) Profile: only fill blank target fields (never overwrite in-use values).
	cur, err := scanUser(tx.QueryRowContext(ctx, "SELECT "+userSelectColumns+" FROM users WHERE uid = ?", uid))
	if err != nil && !isNoRowsErr(err) {
		return stats, err
	}
	if cur != nil {
		profile := asMap(data["profile"])
		fields := []struct {
			key, column, value string
			max                int
		}{
			{"nickname", "nickname", cur.nickname, 64},
			{"avatar", "avatar", cur.avatar, 1024},
			{"bio", "bio", cur.bio, 255},
			{"profileTheme", "profile_theme", cur.profileTheme, 32},
			{"statusEmoji", "status_emoji", cur.statusEmoji, 32},
			{"statusText", "status_text", cur.statusText, 255},
			{"banner", "banner", cur.banner, 1024},
			{"wallpaper", "wallpaper", cur.wallpaper, 1024},
		}
		sets := make([]string, 0, len(fields))
		args := make([]any, 0, len(fields)+1)
		for _, f := range fields {
			incoming := truncRunes(strings.TrimSpace(str(profile, f.key)), f.max)
			if incoming == "" {
				continue
			}
			blank := f.value == "" || (f.key == "nickname" && f.value == cur.username)
			if !blank {
				continue
			}
			sets = append(sets, f.column+" = ?")
			args = append(args, incoming)
		}
		if len(sets) > 0 {
			args = append(args, uid)
			if _, err := tx.ExecContext(ctx, "UPDATE users SET "+strings.Join(sets, ", ")+" WHERE uid = ?", args...); err != nil {
				return stats, err
			}
		}
		// 1.5) listenId is the room identity; regenerate on conflict with others.
		if cur.listenID != "" {
			var clash int
			if err := tx.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM users WHERE uid <> ? AND listen_id = ?", uid, cur.listenID).Scan(&clash); err != nil {
				return stats, err
			}
			if clash > 0 {
				if _, err := tx.ExecContext(ctx, "UPDATE users SET listen_id = ? WHERE uid = ?",
					strings.ToUpper(randomHex(5)), uid); err != nil {
					return stats, err
				}
			}
		}
	}

	// 2) Cloud playlists + favorites.
	if err := lockLibrary(ctx, tx, uid); err != nil {
		return stats, err
	}
	lib, err := h.loadLibrary(ctx, tx, uid)
	if err != nil {
		return stats, err
	}
	incomingPlaylists := asSlice(asMap(data["library"])["playlists"])
	incomingFavorites := songsFromAny(asMap(data["library"])["favorites"])
	base := lib.playlists
	if mode == "replace" {
		base = []*Playlist{}
	}
	existing := map[string]bool{}
	for _, p := range base {
		existing[p.id()] = true
	}
	now := nowISO()
	for _, raw := range incomingPlaylists {
		pm := asMap(raw)
		if pm == nil {
			continue
		}
		newID := scopedPlaylistID(srcUID, str(pm, "id"))
		if newID == "" || existing[newID] {
			continue
		}
		songList := songsFromAny(pm["songs"])
		pm["id"] = newID
		pm["public"] = false
		pm["migratedFrom"] = map[string]any{
			"uidPrefix": srcUIDFirst(srcUID),
			"at":        now,
		}
		base = append(base, newPlaylist(pm, songList))
		existing[newID] = true
		stats["playlists"]++
	}
	lib.playlists = base
	if mode == "replace" {
		lib.favorites = incomingFavorites
		stats["favorites"] = len(incomingFavorites)
	} else {
		before := len(lib.favorites)
		lib.favorites = mergeSongs(lib.favorites, incomingFavorites)
		stats["favorites"] = len(lib.favorites) - before
	}
	lib.revision++
	lib.updatedAt = now
	if lib.deletedPlaylists == nil {
		lib.deletedPlaylists = []*Tombstone{}
	}
	if lib.deletedPlaylistSongs == nil {
		lib.deletedPlaylistSongs = []*Tombstone{}
	}
	if lib.deletedFavorites == nil {
		lib.deletedFavorites = []*Tombstone{}
	}
	if err := h.saveLibrary(ctx, tx, uid, lib); err != nil {
		return stats, err
	}

	// 3) History: merge by key (keep target counts), totals take max.
	historyItems := asSlice(asMap(data["history"])["items"])
	if len(historyItems) > 0 {
		for _, raw := range historyItems {
			it := asMap(raw)
			if it == nil {
				continue
			}
			key := songKey(Song(it))
			if key == ":" || key == "" {
				continue
			}
			sep := strings.IndexByte(key, ':')
			source, sid := key[:sep], key[sep+1:]
			var exists int
			if err := tx.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM history WHERE uid = ? AND source = ? AND song_id = ?",
				uid, source, sid).Scan(&exists); err != nil {
				return stats, err
			}
			if exists > 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO history (uid, source, song_id, name, artist, album, cover, duration, play_count, listen_sec, last_at, meta)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				uid, truncRunes(source, 32), truncRunes(sid, 191),
				truncRunes(str(it, "name"), 255), truncRunes(str(it, "artist"), 255),
				truncRunes(str(it, "album"), 255), truncRunes(str(it, "cover"), 1024),
				intValOf(it, "duration"), intValOf(it, "count"), int64(intValOf(it, "listenSec")),
				int64(intValOf(it, "lastAt")), string(jsonBytes(it))); err != nil {
				return stats, err
			}
			stats["history"]++
		}
		var curSec, curPlays int64
		err := tx.QueryRowContext(ctx, "SELECT listen_sec, play_count FROM history_totals WHERE uid = ?", uid).
			Scan(&curSec, &curPlays)
		if isNoRowsErr(err) {
			if err := tx.QueryRowContext(ctx,
				"SELECT COALESCE(SUM(listen_sec),0), COALESCE(SUM(play_count),0) FROM history WHERE uid = ?", uid).
				Scan(&curSec, &curPlays); err != nil {
				return stats, err
			}
		} else if err != nil {
			return stats, err
		}
		inTotals := asMap(asMap(data["history"])["totals"])
		inSec := int64(intValOf(inTotals, "listenSec"))
		inPlays := int64(intValOf(inTotals, "playCount"))
		if inSec > curSec {
			curSec = inSec
		}
		if inPlays > curPlays {
			curPlays = inPlays
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO history_totals (uid, listen_sec, play_count) VALUES (?, ?, ?)
			 ON DUPLICATE KEY UPDATE listen_sec = VALUES(listen_sec), play_count = VALUES(play_count)`,
			uid, curSec, curPlays); err != nil {
			return stats, err
		}
	}

	// 4) Friends: bidirectional, only when the other account still exists.
	for _, raw := range asSlice(asMap(data["social"])["friendUids"]) {
		fuid, ok := raw.(string)
		if !ok || fuid == "" || fuid == uid {
			continue
		}
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE uid = ?", fuid).Scan(&exists); err != nil {
			return stats, err
		}
		if exists == 0 {
			continue
		}
		var already int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM friendships WHERE uid = ? AND friend_uid = ?", uid, fuid).Scan(&already); err != nil {
			return stats, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT IGNORE INTO friendships (uid, friend_uid, created_at) VALUES (?, ?, UTC_TIMESTAMP(3)), (?, ?, UTC_TIMESTAMP(3))`,
			uid, fuid, fuid, uid); err != nil {
			return stats, err
		}
		if already == 0 {
			stats["friends"]++
		}
	}

	// 5) Received likes / visits (only the target side is merged).
	for _, raw := range asSlice(asMap(data["social"])["likesReceived"]) {
		liker, ok := raw.(string)
		if !ok || liker == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT IGNORE INTO likes (target_uid, liker_uid, created_at) VALUES (?, ?, UTC_TIMESTAMP(3))",
			uid, liker); err != nil {
			return stats, err
		}
	}
	if visitsIn := asSlice(asMap(data["social"])["visits"]); len(visitsIn) > 0 {
		merged, err := h.mergeVisits(ctx, tx, uid, visitsIn)
		if err != nil {
			return stats, err
		}
		_ = merged
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

func srcUIDFirst(srcUID string) string {
	if len(srcUID) > 6 {
		return srcUID[:6]
	}
	return srcUID
}

// mergeVisits ports mpqMergeKeyed(cur, incoming, 'visitorId') + slice(0, 50).
// Existing visitors keep their slot; new ones are appended.
func (h *handler) mergeVisits(ctx context.Context, q dbq, uid string, incoming []any) ([]map[string]any, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT visitor_id, visitor_name, visitor_avatar, time FROM visits WHERE uid = ? ORDER BY updated_at DESC, visitor_id ASC",
		uid)
	if err != nil {
		return nil, err
	}
	merged := make([]map[string]any, 0)
	seen := map[string]bool{}
	for rows.Next() {
		var id, name, avatar, ts string
		if err := rows.Scan(&id, &name, &avatar, &ts); err != nil {
			rows.Close()
			return nil, err
		}
		merged = append(merged, map[string]any{
			"visitorId": id, "visitorName": name, "visitorAvatar": avatar, "time": ts,
		})
		seen[id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, raw := range incoming {
		v := asMap(raw)
		if v == nil {
			continue
		}
		id := str(v, "visitorId")
		if id == "" || seen[id] {
			continue
		}
		merged = append(merged, v)
		seen[id] = true
	}
	if len(merged) > 50 {
		merged = merged[:50]
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM visits WHERE uid = ?", uid); err != nil {
		return nil, err
	}
	base := time.Now().UTC()
	for i, v := range merged {
		stamp := base.Add(-time.Duration(i) * time.Second).Format("2006-01-02 15:04:05.000")
		if _, err := q.ExecContext(ctx,
			`INSERT INTO visits (uid, visitor_id, visitor_name, visitor_avatar, time, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			uid, truncRunes(str(v, "visitorId"), 64), truncRunes(str(v, "visitorName"), 64),
			truncRunes(str(v, "visitorAvatar"), 1024), truncRunes(str(v, "time"), 40), stamp); err != nil {
			return nil, err
		}
	}
	return merged, nil
}

// purgeAccount ports mpqPurgeAccount(): remove every trace of uid.
func (h *handler) purgeAccount(ctx context.Context, uid string) (map[string]int, error) {
	stats := map[string]int{"user": 0, "sessions": 0, "library": 0, "history": 0, "cookies": 0,
		"avatars": 0, "friends": 0, "chats": 0, "messages": 0, "invites": 0, "likes": 0, "visits": 0}
	if strings.TrimSpace(uid) == "" {
		return stats, nil
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	// The user row is already gone; detect existence via the stats we just saw.
	res, err := tx.ExecContext(ctx, "DELETE FROM users WHERE uid = ?", uid)
	if err != nil {
		return stats, err
	}
	stats["user"], _ = rowsAffected(res)
	res, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", uid)
	if err != nil {
		return stats, err
	}
	stats["sessions"], _ = rowsAffected(res)
	if res, err = tx.ExecContext(ctx, "DELETE FROM library_meta WHERE uid = ?", uid); err != nil {
		return stats, err
	} else if n, _ := rowsAffected(res); n > 0 {
		stats["library"] = 1
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM playlists WHERE uid = ?", uid); err != nil {
		return stats, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM playlist_songs WHERE uid = ?", uid); err != nil {
		return stats, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM favorites WHERE uid = ?", uid); err != nil {
		return stats, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM library_tombstones WHERE uid = ?", uid); err != nil {
		return stats, err
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM history WHERE uid = ?", uid); err != nil {
		return stats, err
	} else {
		stats["history"], _ = rowsAffected(res)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM history_totals WHERE uid = ?", uid); err != nil {
		return stats, err
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM source_cookies WHERE uid = ?", uid); err != nil {
		return stats, err
	} else {
		stats["cookies"], _ = rowsAffected(res)
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM friendships WHERE uid = ? OR friend_uid = ?", uid, uid); err != nil {
		return stats, err
	} else {
		stats["friends"], _ = rowsAffected(res)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM friend_requests WHERE to_uid = ? OR from_uid = ?", uid, uid); err != nil {
		return stats, err
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM conversations WHERE owner_uid = ? OR peer_uid = ?", uid, uid); err != nil {
		return stats, err
	} else {
		stats["chats"], _ = rowsAffected(res)
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM messages WHERE from_uid = ? OR to_uid = ?", uid, uid); err != nil {
		return stats, err
	} else {
		stats["messages"], _ = rowsAffected(res)
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM room_invites WHERE to_uid = ? OR from_uid = ?", uid, uid); err != nil {
		return stats, err
	} else {
		stats["invites"], _ = rowsAffected(res)
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM likes WHERE target_uid = ? OR liker_uid = ?", uid, uid); err != nil {
		return stats, err
	} else {
		stats["likes"], _ = rowsAffected(res)
	}
	if res, err = tx.ExecContext(ctx, "DELETE FROM visits WHERE uid = ? OR visitor_id = ?", uid, uid); err != nil {
		return stats, err
	} else {
		stats["visits"], _ = rowsAffected(res)
	}
	if err := tx.Commit(); err != nil {
		return stats, err
	}
	// Avatar/banner/wallpaper files are named "<uid>-..."; never delete by bare basename.
	entries, err := os.ReadDir(h.avatarsDir())
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), uid) {
				continue
			}
			if err := os.Remove(filepath.Join(h.avatarsDir(), entry.Name())); err == nil {
				stats["avatars"]++
			}
		}
	}
	return stats, nil
}

func rowsAffected(res sql.Result) (int, error) {
	n, err := res.RowsAffected()
	return int(n), err
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

func (h *handler) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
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
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"deleted": stats, "message": "账户已永久删除"})
}

func (h *handler) handleAccountMigrate(w http.ResponseWriter, r *http.Request) {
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
	if srcToken := strings.TrimSpace(str(input, "sourceToken")); srcToken != "" {
		var userID string
		err := h.db.QueryRowContext(ctx,
			"SELECT user_id FROM sessions WHERE token_hash = ? AND expires_at >= UTC_TIMESTAMP(3)",
			tokenHash(srcToken)).Scan(&userID)
		if isNoRowsErr(err) {
			h.fail(w, r, http.StatusUnauthorized, "源账号登录已失效，请用账号密码重试")
			return
		}
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		if src, err = h.userByID(ctx, userID); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if src == nil {
			h.fail(w, r, http.StatusNotFound, "源账号不存在")
			return
		}
	} else {
		srcUsername := strings.ToLower(strings.TrimSpace(str(input, "sourceUsername")))
		srcPassword := str(input, "sourcePassword")
		if srcUsername == "" || srcPassword == "" {
			h.fail(w, r, http.StatusBadRequest, "请提供源账号的用户名与密码")
			return
		}
		var err error
		src, err = h.userByUsername(ctx, srcUsername)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		if src == nil || !verifyPassword(src.passwordHash, srcPassword) {
			h.fail(w, r, http.StatusUnauthorized, "源账号密码错误")
			return
		}
		if src.banned {
			h.fail(w, r, http.StatusForbidden, "源账号已被禁用，无法迁移")
			return
		}
	}
	if src.uid == me.uid {
		h.fail(w, r, http.StatusBadRequest, "源账号与目标账号相同，无需迁移")
		return
	}
	mode := "merge"
	if str(input, "mode") == "replace" {
		mode = "replace"
	}
	data, err := h.collectAccountData(ctx, src.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	stats, err := h.applyToAccount(ctx, me.uid, data, src.uid, mode)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	var purged any
	if boolVal(input["deleteSource"]) {
		p, err := h.purgeAccount(ctx, src.uid)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		purged = p
	}
	suffix := ""
	if purged != nil {
		suffix = "；源账号已删除"
	}
	h.ok(w, r, map[string]any{
		"stats":  stats,
		"purged": purged,
		"source": map[string]any{"username": src.username, "nickname": src.nickname},
		"message": fmt.Sprintf("迁移完成：歌单 +%d，收藏 +%d，听过 +%d，好友 +%d%s",
			stats["playlists"], stats["favorites"], stats["history"], stats["friends"], suffix),
	})
}

func (h *handler) handleAccountExport(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	data, err := h.collectAccountData(r.Context(), me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	hist := asMap(data["history"])
	if items := asSlice(hist["items"]); len(items) > 5000 {
		hist["items"] = items[:5000]
	}
	h.ok(w, r, map[string]any{"data": data})
}

func (h *handler) handleAccountImport(w http.ResponseWriter, r *http.Request) {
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
	if intVal(data["schema"]) != 1 {
		h.fail(w, r, http.StatusBadRequest, "备份格式版本不支持")
		return
	}
	mode := "merge"
	if str(input, "mode") == "replace" {
		mode = "replace"
	}
	profile := asMap(data["profile"])
	srcUID := "import" + fmt.Sprintf("%x", md5.Sum([]byte(str(profile, "username")+str(data, "exportedAt"))))[:8]
	stats, err := h.applyToAccount(r.Context(), me.uid, data, srcUID, mode)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{
		"stats": stats,
		"message": fmt.Sprintf("导入完成：歌单 +%d，收藏 +%d，听过 +%d",
			stats["playlists"], stats["favorites"], stats["history"]),
	})
}
