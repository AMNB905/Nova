package accounts

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	listeningStatsBatchMax = 1000
	listeningStatsDayMax   = 24 * 60 * 60 * 1000
)

// ListeningStatItem is one aggregated bucket: local day + hour + song.
type ListeningStatItem struct {
	DayKey       string `json:"dayKey"`
	Hour         int    `json:"hour"`
	SongKey      string `json:"songKey"`
	Title        string `json:"title"`
	Artist       string `json:"artist"`
	Album        string `json:"album"`
	CoverURL     string `json:"coverUrl"`
	DurationMs   int64  `json:"durationMs"`
	LastPlayedAt int64  `json:"lastPlayedAt"`
}

func jsonInt64(v any) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case json.Number:
		n, _ := t.Int64()
		return n
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	default:
		return 0
	}
}

func validListeningDayKey(value string) bool {
	if len(value) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", value)
	return err == nil && t.Format("2006-01-02") == value
}

func normalizeListeningStat(raw map[string]any) (ListeningStatItem, bool) {
	if raw == nil {
		return ListeningStatItem{}, false
	}
	dayKey := strings.TrimSpace(str(raw, "dayKey"))
	hour := intVal(raw["hour"])
	songKey := truncRunes(strings.TrimSpace(str(raw, "songKey")), 255)
	durationMs := jsonInt64(raw["durationMs"])
	if !validListeningDayKey(dayKey) || hour < 0 || hour > 23 || songKey == "" || durationMs <= 0 {
		return ListeningStatItem{}, false
	}
	if durationMs > listeningStatsDayMax {
		durationMs = listeningStatsDayMax
	}
	lastPlayedAt := jsonInt64(raw["lastPlayedAt"])
	if lastPlayedAt < 0 {
		lastPlayedAt = 0
	}
	return ListeningStatItem{
		DayKey:       dayKey,
		Hour:         hour,
		SongKey:      songKey,
		Title:        truncRunes(strings.TrimSpace(str(raw, "title")), 255),
		Artist:       truncRunes(strings.TrimSpace(str(raw, "artist")), 255),
		Album:        truncRunes(strings.TrimSpace(str(raw, "album")), 255),
		CoverURL:     truncRunes(strings.TrimSpace(str(raw, "coverUrl")), 1024),
		DurationMs:   durationMs,
		LastPlayedAt: lastPlayedAt,
	}, true
}

// handleListeningStatsList returns all cloud listening-stat buckets for the
// signed-in user so a fresh install can restore them after login.
func (h *handler) handleListeningStatsList(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	rows, err := h.db.QueryContext(r.Context(),
		`SELECT day_key, hour, song_key, title, artist, album, cover_url, duration_ms, last_played_at
		   FROM listen_stats WHERE uid = ?
		  ORDER BY day_key, hour, song_key`, u.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]ListeningStatItem, 0)
	for rows.Next() {
		var item ListeningStatItem
		if err := rows.Scan(
			&item.DayKey, &item.Hour, &item.SongKey,
			&item.Title, &item.Artist, &item.Album, &item.CoverURL,
			&item.DurationMs, &item.LastPlayedAt,
		); err != nil {
			h.failInternal(w, r, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"items": items})
}

// handleListeningStatsUpload merges a batch of absolute bucket snapshots.
// duration_ms keeps GREATEST(existing, incoming), making retries and repeat
// uploads idempotent while still preserving data from previous installs.
func (h *handler) handleListeningStatsUpload(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	if r.Method != http.MethodPost {
		h.fail(w, r, http.StatusMethodNotAllowed, "POST required")
		return
	}
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	rawItems := asSlice(body["items"])
	if len(rawItems) == 0 {
		h.fail(w, r, http.StatusBadRequest, "items required")
		return
	}
	if len(rawItems) > listeningStatsBatchMax {
		h.fail(w, r, http.StatusBadRequest, "items batch too large")
		return
	}
	items := make([]ListeningStatItem, 0, len(rawItems))
	for _, raw := range rawItems {
		m, _ := raw.(map[string]any)
		if item, valid := normalizeListeningStat(m); valid {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		h.fail(w, r, http.StatusBadRequest, "no valid items")
		return
	}

	ctx := r.Context()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	for _, item := range items {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO listen_stats
				(uid, day_key, hour, song_key, title, artist, album, cover_url, duration_ms, last_played_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON DUPLICATE KEY UPDATE
				duration_ms = GREATEST(duration_ms, VALUES(duration_ms)),
				title = IF(VALUES(last_played_at) >= last_played_at, VALUES(title), title),
				artist = IF(VALUES(last_played_at) >= last_played_at, VALUES(artist), artist),
				album = IF(VALUES(last_played_at) >= last_played_at, VALUES(album), album),
				cover_url = IF(VALUES(last_played_at) >= last_played_at, VALUES(cover_url), cover_url),
				last_played_at = GREATEST(last_played_at, VALUES(last_played_at))`,
			u.uid, item.DayKey, item.Hour, item.SongKey,
			item.Title, item.Artist, item.Album, item.CoverURL,
			item.DurationMs, item.LastPlayedAt,
		); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"count": len(items)})
}
