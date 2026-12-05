package accounts

// Shared by user and administrator entry points; no upstream or credential-file IO.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

var ErrInvalidMigration = errors.New("invalid migration")
var ErrMigrationAccountNotFound = errors.New("migration account not found")

type MigrationOptions struct {
	SourceUID, TargetUID string
	Payload              map[string]any
	Mode                 string
	DeleteSource         bool
	ConfirmUsername      string
	RejectBannedSource   bool
	AllowSocialImport    bool
	Audit                func(context.Context, *sql.Tx, MigrationResult) error
}
type MigrationResult struct {
	Stats                                     map[string]int
	Purged                                    map[string]int
	Warnings                                  []string
	SourceUID, SourceUsername, TargetUsername string
}

func migrationError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidMigration, fmt.Sprintf(format, args...))
}
func MigrationNamespace(origin string) string {
	sum := sha256.Sum256([]byte(origin))
	return "m" + hex.EncodeToString(sum[:8]) + "-"
}
func migrationPlaylistID(origin, id string) string {
	if strings.HasPrefix(origin, "self:") {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return MigrationNamespace(origin) + hex.EncodeToString(sum[:16])
}
func migrationOrigin(data map[string]any, explicitUID string) string {
	if explicitUID != "" {
		return "uid:" + explicitUID
	}
	if uid := str(asMap(data["origin"]), "uid"); uid != "" {
		return "uid:" + uid
	}
	return "backup:" + str(asMap(data["profile"]), "username") + "\x00" + str(data, "exportedAt")
}

// ValidateMigrationPayload returns a detached canonical schema-1 payload.
// Missing arrays are not equivalent to an explicitly empty backup.
func ValidateMigrationPayload(raw map[string]any) (map[string]any, error) {
	if raw == nil {
		return nil, migrationError("备份内容为空")
	}
	if _, ok := raw["schema"]; !ok {
		if inner := asMap(raw["data"]); inner != nil {
			raw = inner
		}
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, migrationError("备份不是有效JSON")
	}
	if len(encoded) > maxJSONBodyBytes {
		return nil, migrationError("备份超过8 MiB")
	}
	dec := json.NewDecoder(strings.NewReader(string(encoded)))
	dec.UseNumber()
	var data map[string]any
	if err = dec.Decode(&data); err != nil || data == nil {
		return nil, migrationError("备份格式无效")
	}
	if schema, ok := data["schema"].(json.Number); !ok || schema.String() != "1" {
		return nil, migrationError("备份格式版本不支持（schema必须为数字1）")
	}
	profile := asMap(data["profile"])
	if profile == nil || str(profile, "username") == "" {
		return nil, migrationError("缺少profile.username")
	}
	limits := map[string]int{"username": 32, "nickname": 64, "avatar": 1024, "bio": 255, "profileTheme": 32, "statusEmoji": 32, "statusText": 255, "statusCover": 1024, "statusSong": 255, "statusLyric": 1024, "banner": 1024, "wallpaper": 1024}
	for k, max := range limits {
		if v, exists := profile[k]; exists {
			s, good := v.(string)
			if !good || runeLen(s) > max {
				return nil, migrationError("profile.%s无效或过长", k)
			}
		}
	}
	if origin, exists := data["origin"]; exists {
		m := asMap(origin)
		if m == nil || str(m, "uid") == "" || runeLen(str(m, "uid")) > 64 {
			return nil, migrationError("origin.uid无效")
		}
	}
	if str(asMap(data["origin"]), "uid") == "" && str(data, "exportedAt") == "" {
		return nil, migrationError("旧备份缺少exportedAt")
	}
	library := asMap(data["library"])
	if library == nil {
		return nil, migrationError("缺少library")
	}
	lists, ok := library["playlists"].([]any)
	if !ok {
		return nil, migrationError("library.playlists必须为数组")
	}
	favs, ok := library["favorites"].([]any)
	if !ok {
		return nil, migrationError("library.favorites必须为数组")
	}
	seen := map[string]bool{}
	for i, raw := range lists {
		p := asMap(raw)
		if p == nil {
			return nil, migrationError("歌单%d不是对象", i)
		}
		id, good := migrationID(p["id"], 64)
		if !good || seen[id] {
			return nil, migrationError("歌单ID为空、过长或重复")
		}
		seen[id] = true
		p["id"] = id
		if _, exists := p["name"]; exists {
			if s, ok := p["name"].(string); !ok || runeLen(s) > 255 {
				return nil, migrationError("歌单名称无效")
			}
		}
		songs, good := p["songs"].([]any)
		if !good {
			return nil, migrationError("歌单songs必须为数组")
		}
		songs, err = normalizeMigrationSongs(songs)
		if err != nil {
			return nil, err
		}
		p["songs"] = songs
	}
	favs, err = normalizeMigrationSongs(favs)
	if err != nil {
		return nil, err
	}
	library["favorites"] = favs
	hist := asMap(data["history"])
	if hist == nil {
		return nil, migrationError("缺少history")
	}
	items, ok := hist["items"].([]any)
	if !ok {
		return nil, migrationError("history.items必须为数组")
	}
	histSeen := map[string]bool{}
	var sumSec, sumPlays int64
	for _, raw := range items {
		m := asMap(raw)
		if m == nil {
			return nil, migrationError("历史记录必须为对象")
		}
		id, good := migrationID(m["id"], 191)
		if !good {
			return nil, migrationError("历史歌曲ID无效")
		}
		source := str(m, "source")
		if source == "" {
			source = "qq"
		}
		if runeLen(source) > 32 {
			return nil, migrationError("歌曲来源过长")
		}
		m["id"], m["source"] = id, source
		key := source + ":" + id
		if histSeen[key] {
			return nil, migrationError("历史记录包含重复歌曲")
		}
		histSeen[key] = true
		for _, f := range []string{"duration", "count", "listenSec", "lastAt"} {
			max := int64(1<<53 - 1)
			if f == "duration" || f == "count" {
				max = math.MaxInt32
			}
			v, good := migrationNumber(m[f], max)
			if !good {
				return nil, migrationError("history.%s必须为范围内非负整数", f)
			}
			m[f] = v
		}
		sumSec += m["listenSec"].(int64)
		sumPlays += m["count"].(int64)
		if sumSec < 0 || sumPlays < 0 || sumSec > 1<<53-1 || sumPlays > 1<<53-1 {
			return nil, migrationError("历史汇总溢出")
		}
	}
	totals := asMap(hist["totals"])
	if totals == nil {
		return nil, migrationError("缺少history.totals")
	}
	for _, f := range []string{"listenSec", "playCount"} {
		v, good := migrationNumber(totals[f], 1<<53-1)
		if !good {
			return nil, migrationError("history.totals.%s无效", f)
		}
		totals[f] = v
	}
	if totals["listenSec"].(int64) < sumSec {
		totals["listenSec"] = sumSec
	}
	if totals["playCount"].(int64) < sumPlays {
		totals["playCount"] = sumPlays
	}
	if v, exists := data["social"]; exists {
		social := asMap(v)
		if social == nil {
			return nil, migrationError("social必须为对象")
		}
		for _, f := range []string{"friendUids", "likesReceived", "visits"} {
			if a, exists := social[f]; exists {
				if _, ok := a.([]any); !ok {
					return nil, migrationError("social.%s必须为数组", f)
				}
			}
		}
	}
	if err := validateMigrationExtras(data); err != nil {
		return nil, err
	}
	return data, nil
}
func migrationID(v any, max int) (string, bool) {
	s := ""
	switch n := v.(type) {
	case string:
		s = n
	case json.Number:
		if _, e := strconv.ParseUint(n.String(), 10, 64); e != nil {
			return "", false
		}
		s = n.String()
	default:
		return "", false
	}
	return s, strings.TrimSpace(s) != "" && runeLen(s) <= max
}
func migrationNumber(v any, max int64) (int64, bool) {
	if v == nil {
		return 0, true
	}
	var n int64
	switch x := v.(type) {
	case int:
		n = int64(x)
	case int64:
		n = x
	case json.Number:
		var e error
		n, e = x.Int64()
		if e != nil {
			return 0, false
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x != math.Trunc(x) || x < 0 || x > float64(max) {
			return 0, false
		}
		n = int64(x)
	case string:
		var e error
		n, e = strconv.ParseInt(x, 10, 64)
		if e != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, n >= 0 && n <= max
}
func normalizeMigrationSongs(items []any) ([]any, error) {
	out := make([]any, 0, len(items))
	seen := map[string]bool{}
	for _, v := range items {
		m := asMap(v)
		if m == nil {
			return nil, migrationError("歌曲必须为对象")
		}
		id, ok := migrationID(m["id"], 191)
		if !ok {
			return nil, migrationError("歌曲ID无效")
		}
		source := str(m, "source")
		if source == "" {
			source = "qq"
		}
		if runeLen(source) > 32 {
			return nil, migrationError("歌曲来源过长")
		}
		m["id"], m["source"] = id, source
		key := source + ":" + id
		if _, exists := m["key"]; exists {
			m["key"] = key
		}
		if !seen[key] {
			out = append(out, m)
			seen[key] = true
		}
	}
	return out, nil
}
func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// migrationLibrary is pure: previews and execution use the identical planner.
func migrationLibrary(current *Library, data map[string]any, origin, mode string) (*Library, map[string]int) {
	lib := libraryFromJSON(current.toMap())
	stats := map[string]int{"playlists": 0, "favorites": 0, "history": 0, "friends": 0}
	incoming := asMap(data["library"])
	now := nowISO()
	existing := map[string]*Playlist{}
	for _, p := range lib.playlists {
		existing[p.id()] = p
	}
	base := append([]*Playlist(nil), lib.playlists...)
	if mode == "replace" {
		base = []*Playlist{}
	}
	restorePL := map[string]bool{}
	restoreSongs := map[string]bool{}
	restoreFav := map[string]bool{}
	for _, raw := range asSlice(incoming["playlists"]) {
		p := cloneMap(asMap(raw))
		orig := str(p, "id")
		id := migrationPlaylistID(origin, orig)
		p["id"], p["public"] = id, false
		delete(p, "songs")
		songs := songsFromAny(asMap(raw)["songs"])
		old := existing[id]
		if old != nil {
			p["migratedFrom"] = old.raw["migratedFrom"]
		} else {
			p["migratedFrom"] = map[string]any{"origin": origin, "playlistId": orig, "at": now}
		}
		if old != nil && mode == "merge" {
			songs = mergeSongs(append([]Song(nil), old.songs...), songs)
		}
		next := newPlaylist(p, songs)
		if old == nil || !sameMigrationJSON(old.raw, next.raw) || !sameMigrationJSON(old.songs, next.songs) {
			stats["playlists"]++
		}
		if old != nil && mode == "merge" {
			for i, b := range base {
				if b.id() == id {
					base[i] = next
					break
				}
			}
		} else {
			base = append(base, next)
		}
		restorePL[id] = true
		for _, s := range songs {
			restoreSongs[id+"|"+songKey(s)] = true
		}
	}
	if mode == "replace" {
		for _, p := range current.playlists {
			if !restorePL[p.id()] {
				lib.deletedPlaylists = append(lib.deletedPlaylists, &Tombstone{raw: map[string]any{"id": p.id(), "name": p.name(), "deletedAt": now}})
			}
		}
	}
	lib.playlists = base
	oldFav := map[string]bool{}
	for _, s := range current.favorites {
		oldFav[songKey(s)] = true
	}
	favs := songsFromAny(incoming["favorites"])
	for _, s := range favs {
		k := songKey(s)
		restoreFav[k] = true
		if !oldFav[k] {
			stats["favorites"]++
		}
	}
	if mode == "replace" {
		lib.favorites = favs
		for _, s := range current.favorites {
			if !restoreFav[songKey(s)] {
				lib.deletedFavorites = append(lib.deletedFavorites, &Tombstone{raw: map[string]any{"key": songKey(s), "deletedAt": now}})
			}
		}
	} else {
		lib.favorites = mergeSongs(lib.favorites, favs)
	}
	filter := func(ts []*Tombstone, key func(*Tombstone) string, restore map[string]bool) []*Tombstone {
		out := make([]*Tombstone, 0, len(ts))
		seen := map[string]bool{}
		for _, t := range ts {
			k := key(t)
			if !restore[k] && !seen[k] {
				out = append(out, t)
				seen[k] = true
			}
		}
		return out
	}
	lib.deletedPlaylists = filter(lib.deletedPlaylists, func(t *Tombstone) string { return str(t.raw, "id") }, restorePL)
	lib.deletedPlaylistSongs = filter(lib.deletedPlaylistSongs, func(t *Tombstone) string { return str(t.raw, "playlistId") + "|" + str(t.raw, "key") }, restoreSongs)
	lib.deletedFavorites = filter(lib.deletedFavorites, func(t *Tombstone) string { return str(t.raw, "key") }, restoreFav)
	return lib, stats
}
func lockMigrationAccounts(ctx context.Context, tx *sql.Tx, uids ...string) error {
	sort.Strings(uids)
	last := ""
	for _, uid := range uids {
		if uid == "" || uid == last {
			continue
		}
		last = uid
		var id string
		if err := tx.QueryRowContext(ctx, "SELECT uid FROM users WHERE uid = ? FOR UPDATE", uid).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrMigrationAccountNotFound
			}
			return err
		}
	}
	return nil
}
func readMigrationUser(ctx context.Context, q dbq, uid string) (*userRow, error) {
	u, e := scanUser(q.QueryRowContext(ctx, "SELECT "+userSelectColumns+" FROM users WHERE uid = ?", uid))
	if errors.Is(e, sql.ErrNoRows) {
		return nil, ErrMigrationAccountNotFound
	}
	return u, e
}
func totalsQ(ctx context.Context, q dbq, uid string) (int64, int64, error) {
	var sec, plays int64
	err := q.QueryRowContext(ctx, "SELECT listen_sec, play_count FROM history_totals WHERE uid = ?", uid).Scan(&sec, &plays)
	if errors.Is(err, sql.ErrNoRows) {
		err = q.QueryRowContext(ctx, "SELECT COALESCE(SUM(listen_sec),0), COALESCE(SUM(play_count),0) FROM history WHERE uid = ?", uid).Scan(&sec, &plays)
	}
	return sec, plays, err
}
func RunMigration(ctx context.Context, db *sql.DB, opts MigrationOptions) (MigrationResult, error) {
	result := MigrationResult{Stats: map[string]int{"playlists": 0, "favorites": 0, "history": 0, "friends": 0}}
	if db == nil {
		return result, errors.New("database not configured")
	}
	if opts.TargetUID == "" || opts.SourceUID == opts.TargetUID {
		return result, migrationError("源账号与目标账号相同或目标为空")
	}
	if opts.Mode == "" {
		opts.Mode = "merge"
	}
	if opts.Mode != "merge" && opts.Mode != "replace" {
		return result, migrationError("mode必须为merge或replace")
	}
	var data map[string]any
	var err error
	if opts.Payload != nil {
		data, err = ValidateMigrationPayload(opts.Payload)
		if err != nil {
			return result, err
		}
	}
	if opts.DeleteSource && opts.SourceUID == "" {
		return result, migrationError("删除源账号需要明确且已验证的本服sourceUid，不能仅凭备份用户名")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err = lockMigrationAccounts(ctx, tx, opts.SourceUID, opts.TargetUID); err != nil {
		return result, err
	}
	ids := []string{opts.TargetUID}
	if opts.SourceUID != "" {
		ids = append(ids, opts.SourceUID)
	}
	sort.Strings(ids)
	for i, id := range ids {
		if i == 0 || id != ids[i-1] {
			if err = lockLibrary(ctx, tx, id); err != nil {
				return result, err
			}
		}
	}
	target, err := readMigrationUser(ctx, tx, opts.TargetUID)
	if err != nil {
		return result, err
	}
	result.TargetUsername = target.username
	if opts.SourceUID != "" {
		src, e := readMigrationUser(ctx, tx, opts.SourceUID)
		if e != nil {
			return result, e
		}
		if opts.RejectBannedSource && src.banned {
			return result, migrationError("源账号已被禁用，无法迁移")
		}
		result.SourceUID, result.SourceUsername = src.uid, src.username
		if opts.DeleteSource && !strings.EqualFold(strings.TrimSpace(opts.ConfirmUsername), src.username) {
			return result, migrationError("二次确认失败：请输入源账号用户名")
		}
		// Destructive local migration always transfers the live source, not a stale backup.
		if data == nil || opts.DeleteSource {
			data, err = (&handler{db: db}).collectAccountDataQ(ctx, tx, src.uid)
			if err != nil {
				return result, err
			}
			data, err = ValidateMigrationPayload(data)
			if err != nil {
				return result, err
			}
		}
	}
	if data == nil {
		return result, migrationError("缺少源数据")
	}
	if result.SourceUsername == "" {
		result.SourceUsername = str(asMap(data["profile"]), "username")
	}
	data, result.Warnings = permittedMigrationSocial(data, opts)
	result.Stats, err = (&handler{db: db}).applyToAccountTx(ctx, tx, opts.TargetUID, data, migrationOriginForTarget(data, opts.SourceUID, opts.TargetUID), opts.Mode)
	if err != nil {
		return result, err
	}
	if opts.DeleteSource {
		result.Purged, err = purgeAccountTx(ctx, tx, opts.SourceUID)
		if err != nil {
			return result, err
		}
	}
	if opts.Audit != nil {
		if err = opts.Audit(ctx, tx, result); err != nil {
			return result, err
		}
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}
func ExportAccountData(ctx context.Context, db *sql.DB, uid string) (map[string]any, error) {
	if db == nil {
		return nil, errors.New("database not configured")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	data, err := (&handler{db: db}).collectAccountDataQ(ctx, tx, uid)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return data, nil
}
func PreviewMigration(ctx context.Context, db *sql.DB, opts MigrationOptions) (map[string]any, error) {
	if opts.Mode == "" {
		opts.Mode = "merge"
	}
	if opts.Mode != "merge" && opts.Mode != "replace" {
		return nil, migrationError("mode无效")
	}
	if opts.TargetUID == "" || opts.SourceUID == opts.TargetUID {
		return nil, migrationError("源账号与目标账号相同或目标为空")
	}
	var data map[string]any
	var err error
	if opts.Payload != nil {
		data, err = ValidateMigrationPayload(opts.Payload)
		if err != nil {
			return nil, err
		}
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	h := &handler{db: db}
	target, err := readMigrationUser(ctx, tx, opts.TargetUID)
	if err != nil {
		return nil, err
	}
	targetData, err := h.collectAccountDataQ(ctx, tx, target.uid)
	if err != nil {
		return nil, err
	}
	var src *userRow
	if opts.SourceUID != "" {
		src, err = readMigrationUser(ctx, tx, opts.SourceUID)
		if err != nil {
			return nil, err
		}
		if data == nil || opts.DeleteSource {
			data, err = h.collectAccountDataQ(ctx, tx, src.uid)
			if err != nil {
				return nil, err
			}
		}
	}
	if data == nil {
		return nil, migrationError("缺少源数据")
	}
	data, err = ValidateMigrationPayload(data)
	if err != nil {
		return nil, err
	}
	lib, err := h.loadLibrary(ctx, tx, target.uid)
	if err != nil {
		return nil, err
	}
	data, socialWarnings := permittedMigrationSocial(data, opts)
	origin := migrationOriginForTarget(data, opts.SourceUID, opts.TargetUID)
	_, stats := migrationLibrary(lib, data, origin, opts.Mode)
	for _, raw := range asSlice(asMap(data["history"])["items"]) {
		it := asMap(raw)
		var count, sec, last int64
		err := tx.QueryRowContext(ctx, "SELECT play_count,listen_sec,last_at FROM history WHERE uid=? AND source=? AND song_id=?", target.uid, str(it, "source"), str(it, "id")).Scan(&count, &sec, &last)
		if errors.Is(err, sql.ErrNoRows) {
			stats["history"]++
			continue
		}
		if err != nil {
			return nil, err
		}
		if int64(intVal(it["count"])) > count || int64(intVal(it["listenSec"])) > sec || int64(intVal(it["lastAt"])) > last {
			stats["history"]++
		}
	}
	friendSeen := map[string]bool{}
	for _, raw := range asSlice(asMap(data["social"])["friendUids"]) {
		uid := phpString(raw)
		if uid == "" || uid == target.uid || uid == opts.SourceUID || friendSeen[uid] {
			continue
		}
		friendSeen[uid] = true
		var found, already int
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE uid = ?", uid).Scan(&found); err != nil {
			return nil, err
		}
		if found == 0 {
			continue
		}
		if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM friendships WHERE uid = ? AND friend_uid = ?", target.uid, uid).Scan(&already); err != nil {
			return nil, err
		}
		if already == 0 {
			stats["friends"]++
		}
	}
	row := func(d map[string]any, uid string) map[string]any {
		p := asMap(d["profile"])
		l := asMap(d["library"])
		hist := asMap(d["history"])
		return map[string]any{"id": uid, "exists": true, "username": str(p, "username"), "nickname": str(p, "nickname"), "playlists": len(asSlice(l["playlists"])), "favorites": len(asSlice(l["favorites"])), "historySongs": len(asSlice(hist["items"])), "listenMinutes": intVal(asMap(hist["totals"])["listenSec"]) / 60, "friends": len(asSlice(asMap(d["social"])["friendUids"]))}
	}
	sourceID := str(asMap(data["origin"]), "uid")
	if src != nil {
		sourceID = src.uid
	}
	warnings := append([]string{"迁移保留本地媒体文件，避免删除仍被目标引用的头像、背景和封面。"}, socialWarnings...)
	if opts.Mode == "replace" {
		warnings = append(warnings, "replace仅替换云歌单和收藏；历史及社交数据仍合并。")
	}
	sec := intVal(asMap(asMap(targetData["history"])["totals"])["listenSec"])
	if in := intVal(asMap(asMap(data["history"])["totals"])["listenSec"]); in > sec {
		sec = in
	}
	plan := map[string]any{"source": row(data, sourceID), "target": row(targetData, target.uid), "mode": opts.Mode, "willCopy": stats, "willNotCopy": []string{"passwordHash", "neteaseUid/qqUin", "neteaseCookie/qqCookie", "sessions", "chats/messages", "roomInvites"}, "warnings": warnings, "canDeleteSource": src != nil && src.uid != target.uid, "playlistNamespace": MigrationNamespace(origin) + "*", "targetListenMinutesAfter": sec / 60}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return plan, nil
}
func purgeAccountTx(ctx context.Context, tx *sql.Tx, uid string) (map[string]int, error) {
	stats := map[string]int{"user": 0, "sessions": 0, "library": 0, "history": 0, "cookies": 0, "avatars": 0, "friends": 0, "chats": 0, "messages": 0, "invites": 0, "likes": 0, "visits": 0}
	tables := []struct {
		table, where, stat string
		args               int
	}{{"sessions", "user_id=?", "sessions", 1}, {"playlist_songs", "uid=?", "", 1}, {"playlists", "uid=?", "", 1}, {"favorites", "uid=?", "", 1}, {"library_tombstones", "uid=?", "", 1}, {"library_meta", "uid=?", "library", 1}, {"history", "uid=?", "history", 1}, {"history_totals", "uid=?", "", 1}, {"source_cookies", "uid=?", "cookies", 1}, {"friendships", "uid=? OR friend_uid=?", "friends", 2}, {"friend_requests", "to_uid=? OR from_uid=?", "friends", 2}, {"conversations", "owner_uid=? OR peer_uid=?", "chats", 2}, {"messages", "from_uid=? OR to_uid=?", "messages", 2}, {"room_invites", "to_uid=? OR from_uid=?", "invites", 2}, {"likes", "target_uid=? OR liker_uid=?", "likes", 2}, {"visits", "uid=? OR visitor_id=?", "visits", 2}, {"users", "uid=?", "user", 1}}
	for _, t := range tables {
		args := []any{uid}
		if t.args == 2 {
			args = append(args, uid)
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM "+t.table+" WHERE "+t.where, args...)
		if err != nil {
			return nil, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if t.stat != "" {
			stats[t.stat] += int(n)
		}
	}
	return stats, nil
}

// Media garbage collection is separate: URLs may be shared after an account merge.
func DeleteAccount(ctx context.Context, db *sql.DB, uid string) (map[string]int, error) {
	if uid == "" {
		return nil, migrationError("uid为空")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = lockMigrationAccounts(ctx, tx, uid); err != nil {
		return nil, err
	}
	if err = lockLibrary(ctx, tx, uid); err != nil {
		return nil, err
	}
	stats, err := purgeAccountTx(ctx, tx, uid)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return stats, nil
}

func sameMigrationJSON(a, b any) bool {
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	return err == nil && bytes.Equal(x, y)
}

// Keep counters monotonically increasing; report logical entries, not MySQL's
// two-row weight for an ON DUPLICATE KEY update.
func mergeMigrationHistory(ctx context.Context, tx *sql.Tx, uid string, data map[string]any) (int, error) {
	baseSec, basePlays, err := totalsQ(ctx, tx, uid)
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, raw := range asSlice(asMap(data["history"])["items"]) {
		it := asMap(raw)
		source, id := str(it, "source"), str(it, "id")
		var count, sec, last int64
		err = tx.QueryRowContext(ctx, "SELECT play_count,listen_sec,last_at FROM history WHERE uid=? AND source=? AND song_id=?", uid, source, id).Scan(&count, &sec, &last)
		missing := errors.Is(err, sql.ErrNoRows)
		if err != nil && !missing {
			return 0, err
		}
		inCount, inSec, inLast := int64(intVal(it["count"])), int64(intVal(it["listenSec"])), int64(intVal(it["lastAt"]))
		if !missing && inCount <= count && inSec <= sec && inLast <= last {
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO history(uid,source,song_id,name,artist,album,cover,duration,play_count,listen_sec,last_at,meta)
    VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE play_count=GREATEST(play_count,VALUES(play_count)),listen_sec=GREATEST(listen_sec,VALUES(listen_sec)),last_at=GREATEST(last_at,VALUES(last_at))`,
			uid, source, id, truncRunes(str(it, "name"), 255), truncRunes(str(it, "artist"), 255), truncRunes(str(it, "album"), 255), truncRunes(str(it, "cover"), 1024), intVal(it["duration"]), inCount, inSec, inLast, string(jsonBytes(it))); err != nil {
			return 0, err
		}
		changed++
	}
	totals := asMap(asMap(data["history"])["totals"])
	if n := int64(intVal(totals["listenSec"])); n > baseSec {
		baseSec = n
	}
	if n := int64(intVal(totals["playCount"])); n > basePlays {
		basePlays = n
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO history_totals(uid,listen_sec,play_count) VALUES(?,?,?) ON DUPLICATE KEY UPDATE listen_sec=GREATEST(listen_sec,VALUES(listen_sec)),play_count=GREATEST(play_count,VALUES(play_count))", uid, baseSec, basePlays)
	return changed, err
}

func migrationOriginForTarget(data map[string]any, source, target string) string {
	if source == "" && str(asMap(data["origin"]), "uid") == target {
		return "self:" + target
	}
	return migrationOrigin(data, source)
}

// A self-service JSON document is not proof of another user's consent.
// Historical visits remain recoverable; only relationships/likes need authority.
func permittedMigrationSocial(data map[string]any, opts MigrationOptions) (map[string]any, []string) {
	if opts.AllowSocialImport || opts.SourceUID != "" {
		return data, nil
	}
	social := asMap(data["social"])
	if len(asSlice(social["friendUids"])) == 0 && len(asSlice(social["likesReceived"])) == 0 {
		return data, nil
	}
	out := cloneMap(data)
	safe := cloneMap(social)
	safe["friendUids"] = []any{}
	safe["likesReceived"] = []any{}
	out["social"] = safe
	return out, []string{"备份中的好友及收到点赞未导入：需要管理员授权或已验证的源账号；访问记录仍可恢复。"}
}

func validateMigrationExtras(data map[string]any) error {
	profile := asMap(data["profile"])
	if strings.TrimSpace(str(profile, "username")) == "" {
		return migrationError("profile.username为空")
	}
	for _, field := range []string{"favoritePinnedKeys", "favoriteCustomOrder"} {
		if value, exists := profile[field]; exists {
			items, ok := value.([]any)
			if !ok || len(items) > 5000 {
				return migrationError("profile.%s必须为最多5000个歌曲键的数组", field)
			}
			for _, raw := range items {
				s, ok := raw.(string)
				if !ok || !songKeyRe.MatchString(s) {
					return migrationError("profile.%s包含非法歌曲键", field)
				}
			}
		}
	}
	for _, raw := range asSlice(asMap(data["library"])["playlists"]) {
		p := asMap(raw)
		for _, field := range []string{"pinnedKeys", "customOrder"} {
			if value, exists := p[field]; exists {
				items, ok := value.([]any)
				if !ok || len(items) > 5000 {
					return migrationError("歌单%s必须为数组", field)
				}
				for _, raw := range items {
					s, ok := raw.(string)
					if !ok || !songKeyRe.MatchString(s) {
						return migrationError("歌单排序包含非法歌曲键")
					}
				}
			}
		}
	}
	social := asMap(data["social"])
	for _, field := range []string{"friendUids", "likesReceived"} {
		if value, exists := social[field]; exists {
			items := asSlice(value)
			out := []any{}
			seen := map[string]bool{}
			for _, raw := range items {
				id, ok := migrationID(raw, 64)
				if !ok {
					return migrationError("social.%s包含非法UID", field)
				}
				if !seen[id] {
					out = append(out, id)
					seen[id] = true
				}
			}
			social[field] = out
		}
	}
	for _, raw := range asSlice(social["visits"]) {
		v := asMap(raw)
		if v == nil {
			return migrationError("visits元素必须为对象")
		}
		id, ok := migrationID(v["visitorId"], 64)
		if !ok {
			return migrationError("visitorId无效")
		}
		v["visitorId"] = id
		for field, max := range map[string]int{"visitorName": 64, "visitorAvatar": 1024, "time": 40} {
			if value, exists := v[field]; exists {
				s, ok := value.(string)
				if !ok || runeLen(s) > max {
					return migrationError("visits.%s无效或过长", field)
				}
			}
		}
	}
	return nil
}

// A JSON string such as "false" must never trigger destructive source deletion.
func ParseMigrationDelete(value any) (bool, error) {
	if value == nil {
		return false, nil
	}
	v, ok := value.(bool)
	if !ok {
		return false, migrationError("deleteSource必须为布尔值")
	}
	return v, nil
}
