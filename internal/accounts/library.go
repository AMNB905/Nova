package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// Song is a raw song object as produced by the clients. Unknown fields are
// preserved verbatim so a library round-trip is lossless.
type Song map[string]any

// Playlist keeps every client field (raw) plus the ordered song list. The
// fields mirrored in SQL columns are always read back from raw.
type Playlist struct {
	raw   map[string]any
	songs []Song
}

func newPlaylist(raw map[string]any, songs []Song) *Playlist {
	if raw == nil {
		raw = map[string]any{}
	}
	return &Playlist{raw: raw, songs: songs}
}

func (p *Playlist) id() string   { return str(p.raw, "id") }
func (p *Playlist) name() string { return str(p.raw, "name") }

// Tombstone is one deletedPlaylists / deletedPlaylistSongs / deletedFavorites
// entry (a raw JSON object with at least deletedAt).
type Tombstone struct {
	raw map[string]any
}

func (t *Tombstone) deletedAt() string { return str(t.raw, "deletedAt") }

// Library mirrors the PHP cloud library document.
type Library struct {
	revision             int64
	updatedAt            string
	playlists            []*Playlist
	favorites            []Song
	deletedPlaylists     []*Tombstone
	deletedPlaylistSongs []*Tombstone
	deletedFavorites     []*Tombstone
}

func defaultLibrary() *Library {
	return &Library{
		revision:             0,
		updatedAt:            nowISO(),
		playlists:            []*Playlist{},
		favorites:            []Song{},
		deletedPlaylists:     []*Tombstone{},
		deletedPlaylistSongs: []*Tombstone{},
		deletedFavorites:     []*Tombstone{},
	}
}

func songKey(s Song) string {
	source := "qq"
	if v, ok := s["source"]; ok {
		source = phpString(v)
	}
	return source + ":" + phpString(s["id"])
}

var songKeyRe = regexp.MustCompile(`^[A-Za-z0-9_]+:[^:\s]+$`)

// normalizeSongKeys ports PHP normalizeSongKeys(): keep valid source:id keys,
// dedupe, preserve order, cap at 5000.
func normalizeSongKeys(keys []string) []string {
	out := make([]string, 0, len(keys))
	seen := map[string]bool{}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" || !strings.Contains(key, ":") {
			continue
		}
		if !songKeyRe.MatchString(key) {
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
		if len(out) >= 5000 {
			break
		}
	}
	return out
}

func stringsFromAny(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// libraryFromJSON parses a request/DB-shaped library document.
func libraryFromJSON(v any) *Library {
	m := asMap(v)
	lib := defaultLibrary()
	if m == nil {
		return lib
	}
	lib.revision = int64(intVal(m["revision"]))
	if s := str(m, "updatedAt"); s != "" {
		lib.updatedAt = s
	}
	for _, item := range asSlice(m["playlists"]) {
		pm := asMap(item)
		if pm == nil {
			continue
		}
		raw := make(map[string]any, len(pm))
		for k, val := range pm {
			if k == "songs" {
				continue
			}
			raw[k] = val
		}
		var songs []Song
		for _, s := range asSlice(pm["songs"]) {
			if sm, ok := s.(map[string]any); ok {
				songs = append(songs, Song(sm))
			}
		}
		lib.playlists = append(lib.playlists, newPlaylist(raw, songs))
	}
	for _, item := range asSlice(m["favorites"]) {
		if sm, ok := item.(map[string]any); ok {
			lib.favorites = append(lib.favorites, Song(sm))
		}
	}
	lib.deletedPlaylists = tombstonesFromJSON(m["deletedPlaylists"])
	lib.deletedPlaylistSongs = tombstonesFromJSON(m["deletedPlaylistSongs"])
	lib.deletedFavorites = tombstonesFromJSON(m["deletedFavorites"])
	return lib
}

func tombstonesFromJSON(v any) []*Tombstone {
	var out []*Tombstone
	for _, item := range asSlice(v) {
		if tm, ok := item.(map[string]any); ok {
			out = append(out, &Tombstone{raw: tm})
		}
	}
	return out
}

func (l *Library) toMap() map[string]any {
	playlists := make([]any, 0, len(l.playlists))
	for _, p := range l.playlists {
		m := make(map[string]any, len(p.raw)+1)
		for k, v := range p.raw {
			m[k] = v
		}
		songs := make([]any, 0, len(p.songs))
		for _, s := range p.songs {
			songs = append(songs, map[string]any(s))
		}
		m["songs"] = songs
		playlists = append(playlists, m)
	}
	favorites := make([]any, 0, len(l.favorites))
	for _, s := range l.favorites {
		favorites = append(favorites, map[string]any(s))
	}
	return map[string]any{
		"revision":             l.revision,
		"updatedAt":            l.updatedAt,
		"playlists":            playlists,
		"favorites":            favorites,
		"deletedPlaylists":     tombstonesToAny(l.deletedPlaylists),
		"deletedPlaylistSongs": tombstonesToAny(l.deletedPlaylistSongs),
		"deletedFavorites":     tombstonesToAny(l.deletedFavorites),
	}
}

func tombstonesToAny(list []*Tombstone) []any {
	out := make([]any, 0, len(list))
	for _, t := range list {
		out = append(out, map[string]any(t.raw))
	}
	return out
}

// normalizeLibrary ports PHP normalizeLibrary().
func normalizeLibrary(lib *Library) *Library {
	if lib == nil {
		lib = defaultLibrary()
	}
	out := &Library{revision: lib.revision, updatedAt: lib.updatedAt}
	if out.updatedAt == "" {
		out.updatedAt = nowISO()
	}
	seen := map[string]int{}
	for _, p := range lib.playlists {
		id := p.id()
		name := p.name()
		if id == "" || name == "" {
			continue
		}
		seenSongs := map[string]int{}
		songs := make([]Song, 0, len(p.songs))
		for _, s := range p.songs {
			key := songKey(s)
			if key == "qq:" {
				continue
			}
			if i, ok := seenSongs[key]; ok {
				songs[i] = s
				continue
			}
			seenSongs[key] = len(songs)
			songs = append(songs, s)
		}
		p.raw["cover"] = str(p.raw, "cover")
		p.raw["public"] = boolVal(p.raw["public"])
		up := str(p.raw, "updatedAt")
		if up == "" {
			up = nowISO()
		}
		p.raw["updatedAt"] = up
		p.raw["pinnedKeys"] = normalizeSongKeys(stringsFromAny(p.raw["pinnedKeys"]))
		p.raw["customOrder"] = normalizeSongKeys(stringsFromAny(p.raw["customOrder"]))
		p.songs = songs
		if i, ok := seen[id]; ok {
			out.playlists[i] = p
			continue
		}
		seen[id] = len(out.playlists)
		out.playlists = append(out.playlists, p)
	}
	seenFav := map[string]int{}
	for _, s := range lib.favorites {
		key := songKey(s)
		if key == "qq:" {
			continue
		}
		if i, ok := seenFav[key]; ok {
			out.favorites[i] = s
			continue
		}
		seenFav[key] = len(out.favorites)
		out.favorites = append(out.favorites, s)
	}
	out.deletedPlaylists = normalizeTombstones(lib.deletedPlaylists, func(t *Tombstone) string {
		return strings.TrimSpace(str(t.raw, "id"))
	})
	out.deletedPlaylistSongs = normalizeTombstones(lib.deletedPlaylistSongs, func(t *Tombstone) string {
		return strings.TrimSpace(str(t.raw, "playlistId")) + "|" + strings.TrimSpace(str(t.raw, "key"))
	})
	out.deletedFavorites = normalizeTombstones(lib.deletedFavorites, func(t *Tombstone) string {
		return strings.TrimSpace(str(t.raw, "key"))
	})
	if out.playlists == nil {
		out.playlists = []*Playlist{}
	}
	if out.favorites == nil {
		out.favorites = []Song{}
	}
	return out
}

// normalizeTombstones dedupes by business key (keeping the newest deletion),
// defaults deletedAt to now and drops tombstones older than 90 days.
func normalizeTombstones(items []*Tombstone, keyOf func(*Tombstone) string) []*Tombstone {
	result := make([]*Tombstone, 0, len(items))
	index := map[string]int{}
	for _, t := range items {
		if t == nil || t.raw == nil {
			continue
		}
		key := keyOf(t)
		if key == "" {
			continue
		}
		if _, ok := t.raw["deletedAt"]; !ok {
			t.raw["deletedAt"] = nowISO()
		}
		if i, ok := index[key]; ok {
			if t.deletedAt() > result[i].deletedAt() {
				result[i] = t
			}
			continue
		}
		index[key] = len(result)
		result = append(result, t)
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -90).Format(isoOffsetLayout)
	kept := make([]*Tombstone, 0, len(result))
	for _, t := range result {
		if t.deletedAt() >= cutoff {
			kept = append(kept, t)
		}
	}
	return kept
}

type tombSet struct {
	list []*Tombstone
	idx  map[string]int
}

func newTombSet(list []*Tombstone, keyOf func(*Tombstone) string) *tombSet {
	s := &tombSet{list: list, idx: make(map[string]int, len(list))}
	for i, t := range list {
		s.idx[keyOf(t)] = i
	}
	return s
}

func (s *tombSet) get(key string) *Tombstone {
	if s == nil {
		return nil
	}
	if i, ok := s.idx[key]; ok {
		return s.list[i]
	}
	return nil
}

func (s *tombSet) put(key string, t *Tombstone) {
	if i, ok := s.idx[key]; ok {
		s.list[i] = t
		return
	}
	s.idx[key] = len(s.list)
	s.list = append(s.list, t)
}

func newerPlaylist(a, b *Playlist) *Playlist {
	if str(a.raw, "updatedAt") >= str(b.raw, "updatedAt") {
		return a
	}
	return b
}

// mergeLibraries ports PHP mergeLibraries() exactly: tombstones win over
// content, same-name playlists collapse to the newest, and the revision is
// bumped by one.
func mergeLibraries(cloud, local *Library) *Library {
	cloud = normalizeLibrary(cloud)
	local = normalizeLibrary(local)

	deletedPlaylistsList := normalizeTombstones(append(append([]*Tombstone{}, cloud.deletedPlaylists...), local.deletedPlaylists...),
		func(t *Tombstone) string { return str(t.raw, "id") })
	deletedPlaylists := newTombSet(deletedPlaylistsList, func(t *Tombstone) string { return str(t.raw, "id") })

	nameTime := map[string]string{}
	for _, t := range deletedPlaylistsList {
		n := strings.TrimSpace(str(t.raw, "name"))
		if n == "" {
			continue
		}
		at := t.deletedAt()
		if cur, ok := nameTime[n]; !ok || at > cur {
			nameTime[n] = at
		}
	}

	deletedSongList := normalizeTombstones(append(append([]*Tombstone{}, cloud.deletedPlaylistSongs...), local.deletedPlaylistSongs...),
		func(t *Tombstone) string {
			return str(t.raw, "playlistId") + "|" + str(t.raw, "key")
		})
	deletedSongs := newTombSet(deletedSongList, func(t *Tombstone) string {
		return str(t.raw, "playlistId") + "|" + str(t.raw, "key")
	})

	deletedFavList := normalizeTombstones(append(append([]*Tombstone{}, cloud.deletedFavorites...), local.deletedFavorites...),
		func(t *Tombstone) string { return str(t.raw, "key") })
	deletedFavs := newTombSet(deletedFavList, func(t *Tombstone) string { return str(t.raw, "key") })

	var playlists []*Playlist
	index := map[string]int{}
	appendMerged := func(p *Playlist) {
		id := p.id()
		if deletedPlaylists.get(id) != nil {
			return
		}
		plName := strings.TrimSpace(p.name())
		if plName != "" {
			if at, ok := nameTime[plName]; ok {
				created := str(p.raw, "createdAt")
				if created == "" || normalizeTime(created) < normalizeTime(at) {
					return
				}
			}
		}
		pos, exists := index[id]
		if !exists {
			index[id] = len(playlists)
			playlists = append(playlists, p)
			return
		}
		existing := playlists[pos]
		base := newerPlaylist(existing, p)
		seenSongs := map[string]int{}
		songs := make([]Song, 0, len(existing.songs)+len(p.songs))
		for _, s := range append(append([]Song{}, existing.songs...), p.songs...) {
			key := songKey(s)
			if deletedSongs.get(id+"|"+key) != nil {
				continue
			}
			if i, ok := seenSongs[key]; ok {
				songs[i] = s
				continue
			}
			seenSongs[key] = len(songs)
			songs = append(songs, s)
		}
		base.songs = songs
		if v, ok := base.raw["pinnedKeys"]; ok {
			base.raw["pinnedKeys"] = normalizeSongKeys(stringsFromAny(v))
		} else {
			base.raw["pinnedKeys"] = []string{}
		}
		if v, ok := base.raw["customOrder"]; ok {
			base.raw["customOrder"] = normalizeSongKeys(stringsFromAny(v))
		} else {
			base.raw["customOrder"] = []string{}
		}
		playlists[pos] = base
	}
	for _, p := range cloud.playlists {
		appendMerged(p)
	}
	for _, p := range local.playlists {
		appendMerged(p)
	}

	// Re-filter first-seen playlists against song tombstones.
	for _, p := range playlists {
		id := p.id()
		songs := make([]Song, 0, len(p.songs))
		for _, s := range p.songs {
			if deletedSongs.get(id+"|"+songKey(s)) != nil {
				continue
			}
			songs = append(songs, s)
		}
		p.songs = songs
	}

	// Same-name exclusivity: only the newest playlist per name survives.
	byName := map[string]int{}
	removed := make([]bool, len(playlists))
	for i, p := range playlists {
		if removed[i] {
			continue
		}
		n := strings.TrimSpace(p.name())
		if n == "" {
			continue
		}
		keepIdx, ok := byName[n]
		if !ok {
			byName[n] = i
			continue
		}
		if removed[keepIdx] {
			byName[n] = i
			continue
		}
		keep := playlists[keepIdx]
		curUpdated := normalizeTime(str(p.raw, "updatedAt"))
		keepUpdated := normalizeTime(str(keep.raw, "updatedAt"))
		curCreated := normalizeTime(str(p.raw, "createdAt"))
		keepCreated := normalizeTime(str(keep.raw, "createdAt"))
		curNewer := curUpdated > keepUpdated || (curUpdated == keepUpdated && curCreated > keepCreated)
		loser := i
		if curNewer {
			loser = keepIdx
			byName[n] = i
		}
		loserID := playlists[loser].id()
		removed[loser] = true
		deletedPlaylists.put(loserID, &Tombstone{raw: map[string]any{
			"id":        loserID,
			"name":      n,
			"deletedAt": nowISO(),
		}})
	}
	finalPlaylists := make([]*Playlist, 0, len(playlists))
	for i, p := range playlists {
		if removed[i] {
			continue
		}
		finalPlaylists = append(finalPlaylists, p)
	}

	favorites := make([]Song, 0, len(cloud.favorites)+len(local.favorites))
	seenFav := map[string]int{}
	for _, s := range append(append([]Song{}, cloud.favorites...), local.favorites...) {
		key := songKey(s)
		if deletedFavs.get(key) != nil {
			continue
		}
		if i, ok := seenFav[key]; ok {
			favorites[i] = s
			continue
		}
		seenFav[key] = len(favorites)
		favorites = append(favorites, s)
	}

	rev := cloud.revision
	if local.revision > rev {
		rev = local.revision
	}
	return &Library{
		revision:             rev + 1,
		updatedAt:            nowISO(),
		playlists:            finalPlaylists,
		favorites:            favorites,
		deletedPlaylists:     deletedPlaylists.list,
		deletedPlaylistSongs: deletedSongs.list,
		deletedFavorites:     deletedFavs.list,
	}
}

// ---------------------------------------------------------------------------
// Persistence
// ---------------------------------------------------------------------------

type dbq interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func lockLibrary(ctx context.Context, q dbq, uid string) error {
	if _, err := q.ExecContext(ctx,
		"INSERT IGNORE INTO library_meta (uid, revision, updated_at) VALUES (?, 0, ?)", uid, nowISO()); err != nil {
		return err
	}
	var rev int64
	return q.QueryRowContext(ctx, "SELECT revision FROM library_meta WHERE uid = ? FOR UPDATE", uid).Scan(&rev)
}

func (h *handler) loadLibrary(ctx context.Context, q dbq, uid string) (*Library, error) {
	var revision int64
	var updatedAt string
	err := q.QueryRowContext(ctx, "SELECT revision, updated_at FROM library_meta WHERE uid = ?", uid).Scan(&revision, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		revision, updatedAt = 0, ""
	} else if err != nil {
		return nil, err
	}
	lib := defaultLibrary()
	lib.revision = revision
	if updatedAt != "" {
		lib.updatedAt = updatedAt
	}

	songsByPlaylist := map[string][]Song{}
	rows, err := q.QueryContext(ctx,
		"SELECT playlist_id, song FROM playlist_songs WHERE uid = ? ORDER BY playlist_id, position, song_id", uid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var plID string
		var raw []byte
		if err := rows.Scan(&plID, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var sm map[string]any
		if err := json.Unmarshal(raw, &sm); err != nil || sm == nil {
			rows.Close()
			return nil, errors.New("invalid stored playlist song object")
		}
		songsByPlaylist[plID] = append(songsByPlaylist[plID], Song(sm))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	prows, err := q.QueryContext(ctx, "SELECT id, meta, is_public FROM playlists WHERE uid = ? ORDER BY position, id", uid)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var id string
		var raw []byte
		var public int
		if err := prows.Scan(&id, &raw, &public); err != nil {
			prows.Close()
			return nil, err
		}
		var meta map[string]any
		if err := json.Unmarshal(raw, &meta); err != nil || meta == nil {
			prows.Close()
			return nil, errors.New("invalid stored playlist metadata object")
		}
		meta["id"] = id
		meta["public"] = public != 0
		lib.playlists = append(lib.playlists, newPlaylist(meta, songsByPlaylist[id]))
	}
	if err := prows.Err(); err != nil {
		prows.Close()
		return nil, err
	}
	prows.Close()

	frows, err := q.QueryContext(ctx, "SELECT song FROM favorites WHERE uid = ? ORDER BY position, song_id", uid)
	if err != nil {
		return nil, err
	}
	for frows.Next() {
		var raw []byte
		if err := frows.Scan(&raw); err != nil {
			frows.Close()
			return nil, err
		}
		var sm map[string]any
		if err := json.Unmarshal(raw, &sm); err != nil || sm == nil {
			frows.Close()
			return nil, errors.New("invalid stored favorite object")
		}
		lib.favorites = append(lib.favorites, Song(sm))
	}
	if err := frows.Err(); err != nil {
		frows.Close()
		return nil, err
	}
	frows.Close()

	trows, err := q.QueryContext(ctx, "SELECT kind, meta FROM library_tombstones WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var kind string
		var raw []byte
		if err := trows.Scan(&kind, &raw); err != nil {
			trows.Close()
			return nil, err
		}
		var meta map[string]any
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		t := &Tombstone{raw: meta}
		switch kind {
		case "playlist":
			lib.deletedPlaylists = append(lib.deletedPlaylists, t)
		case "playlist_song":
			lib.deletedPlaylistSongs = append(lib.deletedPlaylistSongs, t)
		case "favorite":
			lib.deletedFavorites = append(lib.deletedFavorites, t)
		}
	}
	if err := trows.Err(); err != nil {
		trows.Close()
		return nil, err
	}
	trows.Close()
	return lib, nil
}

func (h *handler) saveLibrary(ctx context.Context, q dbq, uid string, lib *Library) error {
	if _, err := q.ExecContext(ctx, "DELETE FROM playlist_songs WHERE uid = ?", uid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM playlists WHERE uid = ?", uid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM favorites WHERE uid = ?", uid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM library_tombstones WHERE uid = ?", uid); err != nil {
		return err
	}
	for pos, p := range lib.playlists {
		meta := make(map[string]any, len(p.raw))
		for k, v := range p.raw {
			if k == "songs" {
				continue
			}
			meta[k] = v
		}
		meta["id"] = p.id()
		metaBytes := jsonBytes(meta)
		var pinned, custom, migrated any
		if v, ok := p.raw["pinnedKeys"]; ok {
			pinned = jsonStringOf(v)
		}
		if v, ok := p.raw["customOrder"]; ok {
			custom = jsonStringOf(v)
		}
		if v, ok := p.raw["migratedFrom"]; ok && v != nil {
			migrated = jsonStringOf(v)
		}
		if _, err := q.ExecContext(ctx,
			`INSERT INTO playlists (uid, id, name, created_at, cover, is_public, updated_at, pinned_keys, custom_order, migrated_from, position, meta)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			uid, p.id(), truncRunes(p.name(), 255), truncRunes(str(p.raw, "createdAt"), 64),
			truncRunes(str(p.raw, "cover"), 1024), boolToInt(boolVal(p.raw["public"])),
			truncRunes(str(p.raw, "updatedAt"), 64), pinned, custom, migrated, pos, string(metaBytes)); err != nil {
			return err
		}
		for spos, s := range p.songs {
			source := "qq"
			if v, ok := s["source"]; ok {
				source = phpString(v)
			}
			if source == "" {
				source = "qq"
			}
			if _, err := q.ExecContext(ctx,
				"INSERT INTO playlist_songs (uid, playlist_id, source, song_id, position, song) VALUES (?, ?, ?, ?, ?, ?)",
				uid, p.id(), truncRunes(source, 32), truncRunes(phpString(s["id"]), 191), spos, string(jsonBytes(s))); err != nil {
				return err
			}
		}
	}
	for pos, s := range lib.favorites {
		source := "qq"
		if v, ok := s["source"]; ok {
			source = phpString(v)
		}
		if source == "" {
			source = "qq"
		}
		if _, err := q.ExecContext(ctx,
			"INSERT INTO favorites (uid, source, song_id, position, song) VALUES (?, ?, ?, ?, ?)",
			uid, truncRunes(source, 32), truncRunes(phpString(s["id"]), 191), pos, string(jsonBytes(s))); err != nil {
			return err
		}
	}
	type tombGroup struct {
		kind  string
		items []*Tombstone
		keyOf func(*Tombstone) string
	}
	groups := []tombGroup{
		{"playlist", lib.deletedPlaylists, func(t *Tombstone) string { return str(t.raw, "id") }},
		{"playlist_song", lib.deletedPlaylistSongs, func(t *Tombstone) string {
			return str(t.raw, "playlistId") + "|" + str(t.raw, "key")
		}},
		{"favorite", lib.deletedFavorites, func(t *Tombstone) string { return str(t.raw, "key") }},
	}
	for _, g := range groups {
		for _, t := range g.items {
			key := truncRunes(g.keyOf(t), 400)
			if key == "" {
				continue
			}
			if _, err := q.ExecContext(ctx,
				`INSERT INTO library_tombstones (kind, uid, tkey, deleted_at, meta) VALUES (?, ?, ?, ?, ?)
				 ON DUPLICATE KEY UPDATE deleted_at = VALUES(deleted_at), meta = VALUES(meta)`,
				g.kind, uid, key, truncRunes(t.deletedAt(), 64), string(jsonBytes(t.raw))); err != nil {
				return err
			}
		}
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO library_meta (uid, revision, updated_at) VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE revision = VALUES(revision), updated_at = VALUES(updated_at)`,
		uid, lib.revision, lib.updatedAt)
	return err
}

func jsonStringOf(v any) string { return string(jsonBytes(v)) }

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
