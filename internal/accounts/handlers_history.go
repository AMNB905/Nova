package accounts

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

const (
	// historyBatchMax is the maximum number of songs folded in one report. The
	// PHP backend uses 300; this port accepts the requested 400-song
	// "super batch" while keeping the same error message.
	historyBatchMax  = 400
	historyListenCap = 7200
)

type historyEntry struct {
	source    string
	id        string
	name      string
	artist    string
	album     string
	cover     string
	duration  int
	playCount int
	listenSec int64
	lastAt    int64
}

func (e historyEntry) toMap() map[string]any {
	return map[string]any{
		"source":    e.source,
		"id":        e.id,
		"name":      e.name,
		"artist":    e.artist,
		"album":     e.album,
		"cover":     e.cover,
		"duration":  e.duration,
		"count":     e.playCount,
		"listenSec": e.listenSec,
		"lastAt":    e.lastAt,
	}
}

func (h *handler) handleHistoryRecord(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	songs := asSlice(body["songs"])
	if len(songs) == 0 {
		h.fail(w, r, http.StatusBadRequest, "songs required")
		return
	}
	if len(songs) > historyBatchMax {
		h.fail(w, r, http.StatusBadRequest, "songs batch too large")
		return
	}
	recordType := "listen"
	if str(body, "type") == "complete" {
		recordType = "complete"
	}

	type foldedSong struct {
		song Song
		sec  int64
		inc  int
	}
	var order []string
	folded := map[string]*foldedSong{}
	for _, item := range songs {
		sm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		song := Song(sm)
		key := songKey(song)
		if key == "qq:" {
			continue
		}
		sec := int64(intValOf(sm, "listenSec"))
		if sec < 0 {
			sec = 0
		}
		if sec > historyListenCap {
			sec = historyListenCap
		}
		inc := 0
		if recordType == "complete" {
			inc = 1
		}
		if f, exists := folded[key]; exists {
			f.sec += sec
			f.inc += inc
			f.song = song
			continue
		}
		folded[key] = &foldedSong{song: song, sec: sec, inc: inc}
		order = append(order, key)
	}

	ctx := r.Context()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	if err := lockMigrationAccounts(ctx, tx, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	now := unixNow()
	var addSec, addPlays int64
	var haveTotals int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM history_totals WHERE uid = ?", u.uid).Scan(&haveTotals); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if haveTotals == 0 {
		// Totals row missing (pre-existing rows): seed from the per-song sums before
		// adding this batch so accumulated listening time is never lost.
		var baseSec, basePlays int64
		if err := tx.QueryRowContext(ctx,
			"SELECT COALESCE(SUM(listen_sec),0), COALESCE(SUM(play_count),0) FROM history WHERE uid = ?", u.uid).
			Scan(&baseSec, &basePlays); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO history_totals (uid, listen_sec, play_count) VALUES (?, ?, ?)",
			u.uid, baseSec, basePlays); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	for _, key := range order {
		f := folded[key]
		sep := strings.IndexByte(key, ':')
		source, sid := "qq", key
		if sep >= 0 {
			source, sid = key[:sep], key[sep+1:]
		}
		s := f.song
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO history (uid, source, song_id, name, artist, album, cover, duration, play_count, listen_sec, last_at, meta)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON DUPLICATE KEY UPDATE
				name = VALUES(name), artist = VALUES(artist), album = VALUES(album), cover = VALUES(cover),
				duration = VALUES(duration), play_count = play_count + VALUES(play_count),
				listen_sec = listen_sec + VALUES(listen_sec), last_at = VALUES(last_at), meta = VALUES(meta)`,
			u.uid, truncRunes(source, 32), truncRunes(sid, 191),
			truncRunes(str(s, "name"), 255), truncRunes(str(s, "artist"), 255),
			truncRunes(str(s, "album"), 255), truncRunes(str(s, "cover"), 1024),
			intValOf(s, "duration"), f.inc, f.sec, now, string(jsonBytes(map[string]any(s)))); err != nil {
			h.failInternal(w, r, err)
			return
		}
		addSec += f.sec
		addPlays += int64(f.inc)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO history_totals (uid, listen_sec, play_count) VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE listen_sec = listen_sec + VALUES(listen_sec), play_count = play_count + VALUES(play_count)`,
		u.uid, addSec, addPlays); err != nil {
		h.failInternal(w, r, err)
		return
	}
	var totalSongs int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM history WHERE uid = ?", u.uid).Scan(&totalSongs); err != nil {
		h.failInternal(w, r, err)
		return
	}
	var listenSec, playCount int64
	if err := tx.QueryRowContext(ctx, "SELECT listen_sec, play_count FROM history_totals WHERE uid = ?", u.uid).
		Scan(&listenSec, &playCount); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{
		"message":        "ok",
		"totalSongs":     totalSongs,
		"totalPlayCount": playCount,
		"listenMinutes":  listenMinutes(listenSec),
	})
}

func listenMinutes(listenSec int64) int64 {
	if listenSec < 0 {
		return 0
	}
	return listenSec / 60
}

func (h *handler) handleHistoryList(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	result, err := h.historyQuery(r.Context(), u.uid, r.URL.Query())
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, result)
}

func (h *handler) handleHistoryPublic(w http.ResponseWriter, r *http.Request) {
	username := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("username")))
	if username == "" {
		h.fail(w, r, http.StatusBadRequest, "Username required")
		return
	}
	ctx := r.Context()
	user, err := h.userByUsername(ctx, username)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if user == nil {
		h.fail(w, r, http.StatusNotFound, "User not found")
		return
	}
	if !user.historyPublic {
		h.fail(w, r, http.StatusForbidden, "对方未公开听歌成就")
		return
	}
	result, err := h.historyQuery(ctx, user.uid, r.URL.Query())
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, result)
}

func (h *handler) handleHistoryVisibility(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	on := boolVal(body["on"])
	if _, err := h.db.ExecContext(r.Context(),
		"UPDATE users SET history_public = ? WHERE uid = ?", boolToInt(on), u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"historyPublic": on})
}

func likeEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	s = strings.ReplaceAll(s, "_", `\_`)
	return s
}

func (h *handler) historyTotals(ctx context.Context, uid string) (int, int64, int64, error) {
	var totalSongs int
	if err := h.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM history WHERE uid = ?", uid).Scan(&totalSongs); err != nil {
		return 0, 0, 0, err
	}
	var listenSec, playCount int64
	err := h.db.QueryRowContext(ctx, "SELECT listen_sec, play_count FROM history_totals WHERE uid = ?", uid).
		Scan(&listenSec, &playCount)
	if err == nil {
		return totalSongs, playCount, listenSec, nil
	}
	if !isNoRowsErr(err) {
		return 0, 0, 0, err
	}
	if err := h.db.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(listen_sec),0), COALESCE(SUM(play_count),0) FROM history WHERE uid = ?", uid).
		Scan(&listenSec, &playCount); err != nil {
		return 0, 0, 0, err
	}
	return totalSongs, playCount, listenSec, nil
}

func isNoRowsErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no rows")
}

func scanHistoryRows(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close() error
}) ([]historyEntry, error) {
	var out []historyEntry
	for rows.Next() {
		var e historyEntry
		if err := rows.Scan(&e.source, &e.id, &e.name, &e.artist, &e.album, &e.cover,
			&e.duration, &e.playCount, &e.listenSec, &e.lastAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	return out, nil
}

const historyEntryColumns = "source, song_id, name, artist, album, cover, duration, play_count, listen_sec, last_at"

func (h *handler) historyQuery(ctx context.Context, uid string, params url.Values) (map[string]any, error) {
	_, pagedPage := params["page"]
	_, pagedSize := params["pageSize"]
	_, pagedQ := params["q"]
	paged := pagedPage || pagedSize || pagedQ

	q := strings.TrimSpace(params.Get("q"))
	page := parsePageInt(params.Get("page"), 1)
	if page < 1 {
		page = 1
	}
	pageSize := parsePageInt(params.Get("pageSize"), 50)
	if pageSize < 1 {
		pageSize = 1
	}
	if pageSize > 200 {
		pageSize = 200
	}

	where := "uid = ?"
	args := []any{uid}
	if q != "" {
		where += " AND (name LIKE ? OR artist LIKE ?)"
		pat := "%" + likeEscape(q) + "%"
		args = append(args, pat, pat)
	}
	orderBy := " ORDER BY last_at DESC, source ASC, song_id ASC"

	totalSongs, playCount, listenSec, err := h.historyTotals(ctx, uid)
	if err != nil {
		return nil, err
	}
	totals := map[string]any{
		"totalSongs":     totalSongs,
		"totalPlayCount": playCount,
		"listenMinutes":  listenMinutes(listenSec),
	}

	if !paged {
		rows, err := h.db.QueryContext(ctx, "SELECT "+historyEntryColumns+" FROM history WHERE "+where+orderBy, args...)
		if err != nil {
			return nil, err
		}
		entries, err := scanHistoryRows(rows)
		if err != nil {
			return nil, err
		}
		items := make([]any, 0, len(entries))
		byKey := make(map[string]map[string]any, len(entries))
		for _, e := range entries {
			m := e.toMap()
			items = append(items, m)
			byKey[e.source+":"+e.id] = m
		}
		top := make([]any, 0)
		if q == "" {
			trows, err := h.db.QueryContext(ctx,
				"SELECT "+historyEntryColumns+" FROM history WHERE uid = ? ORDER BY play_count DESC, source ASC, song_id ASC LIMIT 20", uid)
			if err != nil {
				return nil, err
			}
			topEntries, err := scanHistoryRows(trows)
			if err != nil {
				return nil, err
			}
			for _, e := range topEntries {
				if m, ok := byKey[e.source+":"+e.id]; ok {
					top = append(top, m)
				} else {
					top = append(top, e.toMap())
				}
			}
		}
		result := map[string]any{"items": items, "top": top}
		for k, v := range totals {
			result[k] = v
		}
		return result, nil
	}

	var total int
	if err := h.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM history WHERE "+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	pageArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := h.db.QueryContext(ctx,
		"SELECT "+historyEntryColumns+" FROM history WHERE "+where+orderBy+" LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, err
	}
	entries, err := scanHistoryRows(rows)
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(entries))
	for _, e := range entries {
		items = append(items, e.toMap())
	}
	top := make([]any, 0)
	if q == "" {
		trows, err := h.db.QueryContext(ctx,
			"SELECT "+historyEntryColumns+" FROM history WHERE uid = ? ORDER BY play_count DESC, source ASC, song_id ASC LIMIT 20", uid)
		if err != nil {
			return nil, err
		}
		topEntries, err := scanHistoryRows(trows)
		if err != nil {
			return nil, err
		}
		for _, e := range topEntries {
			top = append(top, e.toMap())
		}
	}
	result := map[string]any{
		"items":    items,
		"top":      top,
		"page":     page,
		"pageSize": pageSize,
		"total":    total,
		"hasMore":  page*pageSize < total,
	}
	for k, v := range totals {
		result[k] = v
	}
	return result, nil
}
