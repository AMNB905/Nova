package system

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// migrationCounts is the per-account footprint used by the preview and the
// migration stats.
type migrationCounts struct {
	Playlists    int64
	Favorites    int64
	HistorySongs int64
	ListenMin    int64
	Friends      int64
}

func (s *srv) accountCounts(ctx context.Context, uid string) migrationCounts {
	var c migrationCounts
	row := s.d.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM playlists WHERE uid=?", uid)
	_ = row.Scan(&c.Playlists)
	row = s.d.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM favorites WHERE uid=?", uid)
	_ = row.Scan(&c.Favorites)
	row = s.d.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM history WHERE uid=?", uid)
	_ = row.Scan(&c.HistorySongs)
	row = s.d.DB.QueryRowContext(ctx, "SELECT FLOOR(GREATEST(0, COALESCE(listen_sec,0))/60) FROM history_totals WHERE uid=?", uid)
	if err := row.Scan(&c.ListenMin); err != nil {
		row = s.d.DB.QueryRowContext(ctx, "SELECT FLOOR(GREATEST(0, COALESCE(SUM(listen_sec),0))/60) FROM history WHERE uid=?", uid)
		_ = row.Scan(&c.ListenMin)
	}
	row = s.d.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM friendships WHERE uid=?", uid)
	_ = row.Scan(&c.Friends)
	return c
}

func migrationRow(u userRow, c migrationCounts) map[string]any {
	return map[string]any{
		"id":            u.UID,
		"username":      u.Username,
		"nickname":      u.Nickname,
		"banned":        u.Banned,
		"exists":        true,
		"playlists":     c.Playlists,
		"favorites":     c.Favorites,
		"historySongs":  c.HistorySongs,
		"listenMinutes": c.ListenMin,
		"friends":       c.Friends,
		"neteaseBound":  u.NeteaseUID != "",
		"qqBound":       u.QQUin != "",
	}
}

func scopePrefix(srcUID string) string {
	short := srcUID
	if len(short) > 6 {
		short = short[:6]
	}
	return "m" + short + "-"
}

func (s *srv) actionMigratePreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := mergeParams(r, jsonBody(r))
	srcKey := toStr(body["sourceUid"])
	if srcKey == "" {
		srcKey = toStr(body["sourceUsername"])
	}
	src, ok := s.findUser(ctx, srcKey)
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "源账号不存在")
		return
	}
	dst, ok := s.findUser(ctx, toStr(body["targetUid"]))
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "目标账号不存在")
		return
	}
	if src.UID == dst.UID {
		writeCode(w, http.StatusBadRequest, 400, "源账号与目标账号相同")
		return
	}
	srcCounts := s.accountCounts(ctx, src.UID)
	dstCounts := s.accountCounts(ctx, dst.UID)
	prefix := scopePrefix(src.UID)
	var already int64
	_ = s.d.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM playlists WHERE uid=? AND id LIKE ?", dst.UID, prefix+"%").Scan(&already)

	listenAfter := dstCounts.ListenMin
	if srcCounts.ListenMin > listenAfter {
		listenAfter = srcCounts.ListenMin
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "preview": map[string]any{
		"source":                   migrationRow(src, srcCounts),
		"target":                   migrationRow(dst, dstCounts),
		"playlistNamespace":        prefix + "*",
		"alreadyMigratedPlaylists": already,
		"willCopy": map[string]any{
			"playlists": srcCounts.Playlists, "favorites": srcCounts.Favorites,
			"history": srcCounts.HistorySongs, "friends": srcCounts.Friends,
		},
		"willNotCopy":              []string{"passwordHash", "neteaseUid/qqUin", "neteaseCookie", "qqCookie"},
		"targetListenMinutesAfter": listenAfter,
	}})
}

// ---------------------------------------------------------------- apply

type migrateStats struct {
	Playlists int64
	Favorites int64
	History   int64
	Friends   int64
}

func (m migrateStats) mapv() map[string]any {
	return map[string]any{
		"playlists": m.Playlists, "favorites": m.Favorites,
		"history": m.History, "friends": m.Friends,
	}
}

// copyAccountTx copies playlists/favorites/history/friends of src into dst.
func (s *srv) copyAccountTx(ctx context.Context, tx *sql.Tx, src, dst, prefix, mode string) (migrateStats, error) {
	stats := migrateStats{}
	if mode == "replace" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM playlist_songs WHERE uid=?", dst); err != nil {
			return stats, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM playlists WHERE uid=?", dst); err != nil {
			return stats, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM favorites WHERE uid=?", dst); err != nil {
			return stats, err
		}
	}
	// Playlists: re-key every playlist with the scoped namespace so repeated
	// runs stay idempotent.
	type plRow struct {
		ID, Name, CreatedAt, Cover, UpdatedAt string
		Public                                int
		Pinned, Custom, Migrated, Meta        sql.NullString
		Position                              int
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id,name,created_at,cover,is_public,updated_at,pinned_keys,custom_order,migrated_from,position,meta "+
			"FROM playlists WHERE uid=? ORDER BY position ASC, id ASC", src)
	if err != nil {
		return stats, err
	}
	var lists []plRow
	for rows.Next() {
		var p plRow
		if err := rows.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.Cover, &p.Public, &p.UpdatedAt,
			&p.Pinned, &p.Custom, &p.Migrated, &p.Position, &p.Meta); err != nil {
			rows.Close()
			return stats, err
		}
		lists = append(lists, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return stats, err
	}
	var basePos int
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position),-1)+1 FROM playlists WHERE uid=?", dst).Scan(&basePos)
	now := nowString()
	for _, p := range lists {
		newID := prefix + p.ID
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM playlists WHERE uid=? AND id=?", dst, newID).Scan(&exists); err != nil {
			return stats, err
		}
		if exists > 0 {
			continue
		}
		migrated := sql.NullString{String: `{"uidPrefix":"` + prefix + `","at":"` + now + `"}`, Valid: true}
		meta := p.Meta
		if !meta.Valid {
			raw, _ := json.Marshal(map[string]any{"id": newID, "name": p.Name})
			meta = sql.NullString{String: string(raw), Valid: true}
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO playlists(uid,id,name,created_at,cover,is_public,updated_at,pinned_keys,custom_order,migrated_from,position,meta) "+
				"VALUES(?,?,?,?,?,0,?,?,?,?,?,?)",
			dst, newID, p.Name, p.CreatedAt, p.Cover, p.UpdatedAt, p.Pinned, p.Custom, migrated, basePos, meta); err != nil {
			return stats, err
		}
		basePos++
		stats.Playlists++
		// Copy the songs of this playlist.
		srows, err := tx.QueryContext(ctx,
			"SELECT source,song_id,position,song FROM playlist_songs WHERE uid=? AND playlist_id=? ORDER BY position ASC",
			src, p.ID)
		if err != nil {
			return stats, err
		}
		type songRow struct {
			Source, SongID string
			Position       int
			Song           string
		}
		var songs []songRow
		for srows.Next() {
			var sr songRow
			if err := srows.Scan(&sr.Source, &sr.SongID, &sr.Position, &sr.Song); err != nil {
				srows.Close()
				return stats, err
			}
			songs = append(songs, sr)
		}
		srows.Close()
		if err := srows.Err(); err != nil {
			return stats, err
		}
		for _, sr := range songs {
			if _, err := tx.ExecContext(ctx,
				"INSERT IGNORE INTO playlist_songs(uid,playlist_id,source,song_id,position,song) VALUES(?,?,?,?,?,?)",
				dst, newID, sr.Source, sr.SongID, sr.Position, sr.Song); err != nil {
				return stats, err
			}
		}
	}

	// Favorites.
	frows, err := tx.QueryContext(ctx, "SELECT source,song_id,position,song FROM favorites WHERE uid=? ORDER BY position ASC", src)
	if err != nil {
		return stats, err
	}
	type favRow struct {
		Source, SongID string
		Position       int
		Song           string
	}
	var favs []favRow
	for frows.Next() {
		var f favRow
		if err := frows.Scan(&f.Source, &f.SongID, &f.Position, &f.Song); err != nil {
			frows.Close()
			return stats, err
		}
		favs = append(favs, f)
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return stats, err
	}
	var favBase int
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position),-1)+1 FROM favorites WHERE uid=?", dst).Scan(&favBase)
	for _, f := range favs {
		res, err := tx.ExecContext(ctx,
			"INSERT IGNORE INTO favorites(uid,source,song_id,position,song) VALUES(?,?,?,?,?)",
			dst, f.Source, f.SongID, favBase, f.Song)
		if err != nil {
			return stats, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stats.Favorites++
			favBase++
		}
	}

	// History: keep the higher counters, never lower them.
	hres, err := tx.ExecContext(ctx,
		"INSERT INTO history(uid,source,song_id,name,artist,album,cover,duration,play_count,listen_sec,last_at,meta) "+
			"SELECT ?,source,song_id,name,artist,album,cover,duration,play_count,listen_sec,last_at,meta FROM history WHERE uid=? "+
			"ON DUPLICATE KEY UPDATE play_count=GREATEST(play_count,VALUES(play_count)),"+
			"listen_sec=GREATEST(listen_sec,VALUES(listen_sec)),last_at=GREATEST(last_at,VALUES(last_at))",
		dst, src)
	if err != nil {
		return stats, err
	}
	if n, _ := hres.RowsAffected(); n > 0 {
		// RowsAffected counts inserts and updates; MySQL reports 2 per update.
		stats.History = n
	}
	var dstSec, dstPlays, srcSec, srcPlays int64
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(listen_sec,0), COALESCE(play_count,0) FROM history_totals WHERE uid=?", dst).Scan(&dstSec, &dstPlays)
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(listen_sec,0), COALESCE(play_count,0) FROM history_totals WHERE uid=?", src).Scan(&srcSec, &srcPlays); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return stats, err
	}
	if srcSec > dstSec {
		dstSec = srcSec
	}
	if srcPlays > dstPlays {
		dstPlays = srcPlays
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO history_totals(uid,listen_sec,play_count) VALUES(?,?,?) "+
			"ON DUPLICATE KEY UPDATE listen_sec=GREATEST(listen_sec,VALUES(listen_sec)),"+
			"play_count=GREATEST(play_count,VALUES(play_count))", dst, dstSec, dstPlays); err != nil {
		return stats, err
	}

	// Friendships are bidirectional; once the source is deleted only the
	// target keeps the edge.
	fres, err := tx.ExecContext(ctx,
		"INSERT IGNORE INTO friendships(uid,friend_uid,created_at) SELECT ?,friend_uid,created_at FROM friendships WHERE uid=?",
		dst, src)
	if err != nil {
		return stats, err
	}
	if n, _ := fres.RowsAffected(); n > 0 {
		stats.Friends = n
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT IGNORE INTO friendships(uid,friend_uid,created_at) SELECT friend_uid,?,created_at FROM friendships WHERE uid=?",
		dst, src); err != nil {
		return stats, err
	}
	return stats, nil
}

func (s *srv) applyMigration(ctx context.Context, src, dst, prefix, mode string) (migrateStats, error) {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return migrateStats{}, err
	}
	defer func() { _ = tx.Rollback() }()
	stats, err := s.copyAccountTx(ctx, tx, src, dst, prefix, mode)
	if err != nil {
		return stats, err
	}
	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

func migrationMode(body map[string]any) string {
	if toStr(body["mode"]) == "replace" {
		return "replace"
	}
	return "merge"
}

func (s *srv) confirmUsername(w http.ResponseWriter, body map[string]any, src userRow) bool {
	confirm := strings.TrimSpace(toStr(body["confirmUsername"]))
	if confirm == "" || !strings.EqualFold(confirm, src.Username) {
		writeCode(w, http.StatusBadRequest, 400, "二次确认失败：请输入源账号用户名「"+src.Username+"」以确认操作")
		return false
	}
	return true
}

func (s *srv) actionMigrate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := jsonBody(r)
	srcKey := toStr(body["sourceUid"])
	if srcKey == "" {
		srcKey = toStr(body["sourceUsername"])
	}
	src, ok := s.findUser(ctx, srcKey)
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "源账号不存在")
		return
	}
	dst, ok := s.findUser(ctx, toStr(body["targetUid"]))
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "目标账号不存在")
		return
	}
	if src.UID == dst.UID {
		writeCode(w, http.StatusBadRequest, 400, "源账号与目标账号相同")
		return
	}
	if !s.confirmUsername(w, body, src) {
		return
	}
	mode := migrationMode(body)
	deleteSource := toBool(body["deleteSource"])

	stats, err := s.applyMigration(ctx, src.UID, dst.UID, scopePrefix(src.UID), mode)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	var purged any
	if deleteSource {
		ps, err := s.purgeUser(ctx, src.UID)
		if err != nil {
			writeCode(w, http.StatusInternalServerError, 500, err.Error())
			return
		}
		purged = ps
	}
	s.appendMigrateLog(ctx, migrateLogEntry{
		Action: "migrate", SourceID: src.UID, SourceName: src.Username,
		TargetID: dst.UID, TargetName: dst.Username, Mode: mode,
		Stats: stats.mapv(), SourceDeleted: purged != nil,
	})
	msg := "迁移完成：歌单 +" + int64ToString(stats.Playlists) +
		"，收藏 +" + int64ToString(stats.Favorites) +
		"，听过 +" + int64ToString(stats.History) +
		"，好友 +" + int64ToString(stats.Friends)
	if purged != nil {
		msg += "；源账号已永久删除"
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "stats": stats.mapv(), "purged": purged, "message": msg})
}

// ---------------------------------------------------------------- JSON import

func (s *srv) actionMigrateJSON(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := jsonBody(r)
	dst, ok := s.findUser(ctx, toStr(body["targetUid"]))
	if !ok {
		writeCode(w, http.StatusNotFound, 404, "目标账号不存在")
		return
	}
	payload, _ := body["payload"].(map[string]any)
	if payload != nil {
		if _, hasSchema := payload["schema"]; !hasSchema {
			if inner, ok := payload["data"].(map[string]any); ok {
				payload = inner
			}
		}
	}
	if payload == nil {
		writeCode(w, http.StatusBadRequest, 400, "备份内容无效（应为 account-export 的 data 字段）")
		return
	}
	if toInt(payload["schema"]) != 1 {
		writeCode(w, http.StatusBadRequest, 400, "备份格式版本不支持（schema≠1）")
		return
	}
	mode := migrationMode(body)
	deleteSource := toBool(body["deleteSource"])
	var srcHereID string
	if deleteSource {
		profile, _ := payload["profile"].(map[string]any)
		if srcHere, ok := s.findUser(ctx, toStr(profile["username"])); ok && srcHere.UID != dst.UID {
			if !s.confirmUsername(w, body, srcHere) {
				return
			}
			srcHereID = srcHere.UID
		} else {
			deleteSource = false
		}
	}
	stats, _, err := s.importPayload(ctx, dst.UID, payload, mode)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, err.Error())
		return
	}
	var purged any
	if deleteSource && srcHereID != "" {
		ps, err := s.purgeUser(ctx, srcHereID)
		if err != nil {
			writeCode(w, http.StatusInternalServerError, 500, err.Error())
			return
		}
		purged = ps
	}
	profile, _ := payload["profile"].(map[string]any)
	srcUID := "import" + md5hex8(toStr(profile["username"])+toStr(payload["exportedAt"]))
	s.appendMigrateLog(ctx, migrateLogEntry{
		Action: "import-json", SourceID: srcUID, SourceName: toStr(profile["username"]),
		TargetID: dst.UID, TargetName: dst.Username, Mode: mode,
		Stats: stats.mapv(), SourceDeleted: purged != nil,
	})
	msg := "导入完成：歌单 +" + int64ToString(stats.Playlists) +
		"，收藏 +" + int64ToString(stats.Favorites) +
		"，听过 +" + int64ToString(stats.History)
	if purged != nil {
		msg += "；本服同源账号已永久删除"
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "stats": stats.mapv(), "purged": purged, "message": msg})
}

func (s *srv) importPayload(ctx context.Context, dstUID string, payload map[string]any, mode string) (migrateStats, any, error) {
	stats := migrateStats{}
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return stats, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	profile, _ := payload["profile"].(map[string]any)
	library, _ := payload["library"].(map[string]any)
	srcUID := "import" + md5hex8(toStr(profile["username"])+toStr(payload["exportedAt"]))
	prefix := scopePrefix(srcUID)

	// Profile fields only when the column exists (never the credentials).
	if len(profile) > 0 {
		cols := s.tableColumns(ctx, "users")
		sets := []string{}
		args := []any{}
		for field, col := range map[string]string{
			"nickname": "nickname", "avatar": "avatar", "bio": "bio",
			"profileTheme": "profile_theme", "statusEmoji": "status_emoji",
			"statusText": "status_text", "banner": "banner", "wallpaper": "wallpaper",
		} {
			v, ok := profile[field]
			if !ok {
				continue
			}
			if _, exists := cols[col]; !exists {
				continue
			}
			sets = append(sets, col+"=?")
			args = append(args, truncRunes(toStr(v), 255))
		}
		if len(sets) > 0 {
			args = append(args, dstUID)
			if _, err := tx.ExecContext(ctx, "UPDATE users SET "+strings.Join(sets, ",")+" WHERE uid=?", args...); err != nil {
				return stats, nil, err
			}
		}
	}

	if mode == "replace" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM playlist_songs WHERE uid=?", dstUID); err != nil {
			return stats, nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM playlists WHERE uid=?", dstUID); err != nil {
			return stats, nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM favorites WHERE uid=?", dstUID); err != nil {
			return stats, nil, err
		}
	}
	var basePos int
	_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position),-1)+1 FROM playlists WHERE uid=?", dstUID).Scan(&basePos)
	if library != nil {
		lists, _ := library["playlists"].([]any)
		for _, raw := range lists {
			pm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			origID := toStr(pm["id"])
			newID := prefix + origID
			if newID == prefix || origID == "" {
				continue
			}
			var exists int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM playlists WHERE uid=? AND id=?", dstUID, newID).Scan(&exists); err != nil {
				return stats, nil, err
			}
			if exists > 0 {
				continue
			}
			meta, _ := json.Marshal(pm)
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO playlists(uid,id,name,created_at,cover,is_public,updated_at,migrated_from,position,meta) "+
					"VALUES(?,?,?,?,?,0,?,?,?,?)",
				dstUID, newID, truncRunes(toStr(pm["name"]), 255), truncRunes(toStr(pm["createdAt"]), 64),
				truncRunes(toStr(pm["cover"]), 1024), truncRunes(toStr(pm["updatedAt"]), 64),
				`{"uidPrefix":"`+prefix+`","at":"`+nowString()+`"}`, basePos, string(meta)); err != nil {
				return stats, nil, err
			}
			basePos++
			stats.Playlists++
			songs, _ := pm["songs"].([]any)
			for i, sraw := range songs {
				sm, ok := sraw.(map[string]any)
				if !ok {
					continue
				}
				source := toStr(sm["source"])
				if source == "" {
					source = "qq"
				}
				songJSON, _ := json.Marshal(sm)
				if _, err := tx.ExecContext(ctx,
					"INSERT IGNORE INTO playlist_songs(uid,playlist_id,source,song_id,position,song) VALUES(?,?,?,?,?,?)",
					dstUID, newID, truncRunes(source, 32), truncRunes(toStr(sm["id"]), 191), i, string(songJSON)); err != nil {
					return stats, nil, err
				}
			}
		}

		favs, _ := library["favorites"].([]any)
		var favBase int
		_ = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position),-1)+1 FROM favorites WHERE uid=?", dstUID).Scan(&favBase)
		for _, raw := range favs {
			sm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			source := toStr(sm["source"])
			if source == "" {
				source = "qq"
			}
			songJSON, _ := json.Marshal(sm)
			res, err := tx.ExecContext(ctx,
				"INSERT IGNORE INTO favorites(uid,source,song_id,position,song) VALUES(?,?,?,?,?)",
				dstUID, truncRunes(source, 32), truncRunes(toStr(sm["id"]), 191), favBase, string(songJSON))
			if err != nil {
				return stats, nil, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				stats.Favorites++
				favBase++
			}
		}
	}

	history, _ := payload["history"].(map[string]any)
	if history != nil {
		items, _ := history["items"].([]any)
		for _, raw := range items {
			it, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			source := toStr(it["source"])
			songID := toStr(it["id"])
			if source == "" || songID == "" {
				continue
			}
			meta, _ := json.Marshal(it)
			var exists int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM history WHERE uid=? AND source=? AND song_id=?",
				dstUID, source, songID).Scan(&exists); err != nil {
				return stats, nil, err
			}
			if exists > 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO history(uid,source,song_id,name,artist,album,cover,duration,play_count,listen_sec,last_at,meta) "+
					"VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
				dstUID, truncRunes(source, 32), truncRunes(songID, 191),
				truncRunes(toStr(it["name"]), 255), truncRunes(toStr(it["artist"]), 255),
				truncRunes(toStr(it["album"]), 255), truncRunes(toStr(it["cover"]), 1024),
				toInt(it["duration"]), toInt(it["count"]), toInt(it["listenSec"]),
				toInt(it["lastAt"]), string(meta)); err != nil {
				return stats, nil, err
			}
			stats.History++
		}
		totals, _ := history["totals"].(map[string]any)
		var curSec, curPlays int64
		_ = tx.QueryRowContext(ctx, "SELECT COALESCE(listen_sec,0), COALESCE(play_count,0) FROM history_totals WHERE uid=?", dstUID).Scan(&curSec, &curPlays)
		inSec, inPlays := toInt(totals["listenSec"]), toInt(totals["playCount"])
		if inSec > curSec {
			curSec = inSec
		}
		if inPlays > curPlays {
			curPlays = inPlays
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO history_totals(uid,listen_sec,play_count) VALUES(?,?,?) "+
				"ON DUPLICATE KEY UPDATE listen_sec=VALUES(listen_sec), play_count=VALUES(play_count)",
			dstUID, curSec, curPlays); err != nil {
			return stats, nil, err
		}
	}

	// Friends recorded in the backup are kept only when the peer exists here.
	social, _ := payload["social"].(map[string]any)
	if social != nil {
		friends, _ := social["friendUids"].([]any)
		for _, raw := range friends {
			fuid := toStr(raw)
			if fuid == "" || fuid == dstUID {
				continue
			}
			var found int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE uid=?", fuid).Scan(&found); err != nil || found == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT IGNORE INTO friendships(uid,friend_uid,created_at) VALUES(?,?,UTC_TIMESTAMP(3))", dstUID, fuid); err != nil {
				return stats, nil, err
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT IGNORE INTO friendships(uid,friend_uid,created_at) VALUES(?,?,UTC_TIMESTAMP(3))", fuid, dstUID); err != nil {
				return stats, nil, err
			}
			stats.Friends++
		}
	}

	if _, err := tx.ExecContext(ctx,
		"INSERT INTO library_meta(uid,revision,updated_at) VALUES(?,1,?) ON DUPLICATE KEY UPDATE revision=revision+1, updated_at=VALUES(updated_at)",
		dstUID, nowString()); err != nil {
		return stats, nil, err
	}
	if err := tx.Commit(); err != nil {
		return stats, nil, err
	}
	return stats, nil, nil
}
