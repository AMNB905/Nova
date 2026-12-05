package accounts

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

func (h *handler) handlePublicPlaylistSongs(w http.ResponseWriter, r *http.Request) {
	username := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("username")))
	playlistID := strings.TrimSpace(r.URL.Query().Get("playlistId"))
	if username == "" || playlistID == "" {
		h.fail(w, r, http.StatusBadRequest, "Username and playlistId required")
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
	var name, cover string
	var isPublic int
	err = h.db.QueryRowContext(ctx,
		"SELECT name, cover, is_public FROM playlists WHERE uid = ? AND id = ?", user.uid, playlistID).
		Scan(&name, &cover, &isPublic)
	if errors.Is(err, sql.ErrNoRows) {
		h.fail(w, r, http.StatusNotFound, "Playlist not found")
		return
	}
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if isPublic == 0 {
		h.fail(w, r, http.StatusForbidden, "该歌单未公开")
		return
	}
	rows, err := h.db.QueryContext(ctx,
		"SELECT song FROM playlist_songs WHERE uid = ? AND playlist_id = ? ORDER BY position, song_id",
		user.uid, playlistID)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	songs := make([]any, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			h.failInternal(w, r, err)
			return
		}
		song := jsonMap(raw)
		if song == nil {
			continue
		}
		source := str(song, "source")
		if source == "" {
			source = "qq"
		}
		songs = append(songs, map[string]any{
			"id":       str(song, "id"),
			"name":     str(song, "name"),
			"artist":   str(song, "artist"),
			"album":    str(song, "album"),
			"duration": intValOf(song, "duration"),
			"size":     intValOf(song, "size"),
			"bitrate":  intValOf(song, "bitrate"),
			"cover":    str(song, "cover"),
			"link":     str(song, "link"),
			"source":   source,
		})
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"playlist": map[string]any{
		"id":    playlistID,
		"name":  name,
		"cover": cover,
		"songs": songs,
	}})
}

func (h *handler) handleLibrary(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	lib, err := h.loadLibrary(r.Context(), h.db, u.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"library": lib.toMap()})
}

func (h *handler) handleSync(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	var local *Library
	if m := asMap(input["library"]); m != nil {
		local = libraryFromJSON(m)
	} else {
		local = defaultLibrary()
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
	if err := lockLibrary(ctx, tx, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	cloud, err := h.loadLibrary(ctx, tx, u.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	merged := mergeLibraries(cloud, local)
	if err := h.saveLibrary(ctx, tx, u.uid, merged); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"library": merged.toMap()})
}
