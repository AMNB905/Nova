package accounts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ImportLegacy copies the PHP JSON-file stores (Accounts/data/*.php) into the
// MySQL tables created by EnsureSchema. It is a no-op unless the users table is
// empty, and it serialises concurrent instances through a MySQL named lock.
func ImportLegacy(ctx context.Context, db *sql.DB, dir string) (retErr error) {
	if db == nil || strings.TrimSpace(dir) == "" {
		return nil
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("legacy import directory is unavailable: %s", dir)
	}
	var users int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&users); err != nil {
		return err
	}
	if users > 0 {
		return nil
	}

	// MySQL named locks belong to a physical connection, not the SQL pool.
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK('ammusic_legacy_import', 30)").Scan(&got); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("legacy import lock: %w", err)
	}
	if !got.Valid || got.Int64 != 1 {
		return errors.New("legacy import: could not acquire lock")
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var released sql.NullInt64
		err := conn.QueryRowContext(releaseCtx, "SELECT RELEASE_LOCK('ammusic_legacy_import')").Scan(&released)
		if err != nil || !released.Valid || released.Int64 != 1 {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = errors.New("legacy import: lock release was not acknowledged")
			}
			retErr = errors.Join(retErr, err)
		}
	}()

	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&users); err != nil {
		return err
	}
	if users > 0 {
		return nil
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	h := &handler{db: db}

	stats := map[string]int{}
	if err := importUsers(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("users: %w", err)
	}
	if stats["users"] == 0 {
		return tx.Commit()
	}
	if err := importSessions(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	if err := importLibraries(ctx, tx, h, dir, stats); err != nil {
		return fmt.Errorf("libraries: %w", err)
	}
	if err := importHistory(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("history: %w", err)
	}
	if err := importLikes(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("likes: %w", err)
	}
	if err := importVisits(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("visits: %w", err)
	}
	if err := importFriends(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("friends: %w", err)
	}
	if err := importChats(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("chats: %w", err)
	}
	if err := importInvites(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("invites: %w", err)
	}
	if err := importCookies(ctx, tx, dir, stats); err != nil {
		return fmt.Errorf("cookies: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	slog.Info("legacy accounts imported", "dir", dir, "users", stats["users"],
		"libraries", stats["libraries"], "history", stats["history"], "messages", stats["messages"])
	return nil
}

// legacyStorePath 在 dir 下按「.json 优先、.php 兜底」找同名存储文件；
// 都不存在时返回 .json 路径，读出来自然是 os.ErrNotExist（按缺失处理）。
func legacyStorePath(dir, name string) string {
	for _, ext := range []string{".json", ".php"} {
		p := filepath.Join(dir, name+ext)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return filepath.Join(dir, name+".json")
}

// legacyStoreFile 判断目录项是否是可导入的存储文件（.php / .json）。
func legacyStoreFile(name string) bool {
	return strings.HasSuffix(name, ".php") || strings.HasSuffix(name, ".json")
}

// legacyBaseName 去掉存储文件的扩展名，得到 uid / 会话 id 之类的键。
func legacyBaseName(name string) string {
	name = strings.TrimSuffix(name, ".php")
	return strings.TrimSuffix(name, ".json")
}

// readLegacyJSON reads a guard-prefixed store ("<?php exit; ?>\n{...}").
//
// 既认 PHP 时代的 *.php（带守卫前缀），也认 Node 重写后的 *.json：
// 两种扩展名在目录里同名，统一由 legacyStorePath 决定读哪个。
func readLegacyJSON(path string) (map[string]any, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read legacy store %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	const maxLegacyStoreBytes = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(f, maxLegacyStoreBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxLegacyStoreBytes {
		return nil, fmt.Errorf("legacy store %s exceeds 32 MiB", filepath.Base(path))
	}
	text := strings.TrimSpace(strings.TrimPrefix(string(raw), "\ufeff"))
	if strings.HasPrefix(text, "<?php") {
		end := strings.Index(text, "?>")
		if end < 0 {
			return nil, fmt.Errorf("legacy store %s has an invalid guard", filepath.Base(path))
		}
		text = strings.TrimSpace(text[end+2:])
	}
	if text == "[]" && legacyBaseName(path) != "users" {
		return map[string]any{}, nil
	}
	var out map[string]any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err = decoder.Decode(&out); err != nil || out == nil {
		return nil, fmt.Errorf("legacy store %s is not a JSON object", filepath.Base(path))
	}
	var trailing any
	if err = decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("legacy store %s contains trailing data", filepath.Base(path))
	}
	return out, nil
}
func importUsers(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "users"))
	if err != nil {
		return err
	}
	if root == nil {
		return errors.New("legacy users.php is missing")
	}
	items := asMap(root["items"])
	if a, ok := root["items"].([]any); ok && len(a) == 0 {
		items = map[string]any{}
	}
	if items == nil {
		return errors.New("legacy users.items must be an object")
	}
	for uid, v := range items {
		u := asMap(v)
		if u == nil || uid == "" || runeLen(uid) > 64 {
			return errors.New("legacy user UID or record is invalid")
		}
		username := str(u, "username")
		if username == "" || runeLen(username) > 32 {
			return errors.New("legacy username is empty or too long")
		}
		hash := str(u, "passwordHash")
		if hash == "" {
			return errors.New("legacy user has no password hash")
		}
		created := parseLegacyTime(str(u, "createdAt"))
		if created == nil {
			created = time.Now()
		}
		var lastActive any
		if la := parseLegacyTime(str(u, "lastActiveAt")); la != nil {
			lastActive = la
		}
		var bannedAt any
		if ba := parseLegacyTime(str(u, "bannedAt")); ba != nil {
			bannedAt = ba
		}
		listenID := truncRunes(str(u, "listenId"), 10)
		if listenID == "" {
			sum := sha256.Sum256([]byte(uid))
			listenID = strings.ToUpper(hex.EncodeToString(sum[:]))[:10]
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO users (uid, username, nickname, avatar, bio, profile_theme, status_emoji,
			 status_text, status_cover, status_song, status_lyric, banner, wallpaper, listen_id,
			 last_active_at, password_hash, created_at, history_public, netease_uid, netease_nickname,
			 netease_avatar, qq_uin, qq_nickname, qq_avatar, favorite_pinned_keys, favorite_custom_order,
			 banned, banned_at)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			truncRunes(uid, 64), username,
			truncRunes(str(u, "nickname"), 64), truncRunes(str(u, "avatar"), 1024),
			truncRunes(str(u, "bio"), 255), defaultStr(str(u, "profileTheme"), "aurora"),
			defaultStr(str(u, "statusEmoji"), "🎧"), truncRunes(str(u, "statusText"), 255),
			truncRunes(str(u, "statusCover"), 1024), truncRunes(str(u, "statusSong"), 1024),
			truncRunes(str(u, "statusLyric"), 1024), truncRunes(str(u, "banner"), 1024),
			truncRunes(str(u, "wallpaper"), 1024), listenID,
			lastActive, hash, created, boolToInt(boolVal(u["historyPublic"])),
			truncRunes(str(u, "neteaseUid"), 32), truncRunes(str(u, "neteaseNickname"), 64),
			truncRunes(str(u, "neteaseAvatar"), 1024), truncRunes(str(u, "qqUin"), 32),
			truncRunes(str(u, "qqNickname"), 64), truncRunes(str(u, "qqAvatar"), 1024),
			jsonOrNil(u["favoritePinnedKeys"]), jsonOrNil(u["favoriteCustomOrder"]),
			boolToInt(boolVal(u["banned"])), bannedAt)
		if err != nil {
			return err
		}
		stats["users"]++
	}
	return nil
}

func importSessions(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "sessions"))
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	for token, v := range asMap(root["items"]) {
		rec := asMap(v)
		if rec == nil || len(token) != 64 {
			continue
		}
		exp := int64(intVal(rec["expiresAt"]))
		if exp <= time.Now().Unix() {
			continue
		}
		_, err = tx.ExecContext(ctx,
			`INSERT IGNORE INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?,?,?,?)`,
			strings.ToLower(token), truncRunes(str(rec, "userId"), 64),
			time.Unix(exp, 0), time.Now())
		if err != nil {
			return err
		}
		stats["sessions"]++
	}
	return nil
}

func importLibraries(ctx context.Context, tx *sql.Tx, h *handler, dir string, stats map[string]int) error {
	base := filepath.Join(dir, "libraries")
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !legacyStoreFile(e.Name()) {
			continue
		}
		uid := legacyBaseName(e.Name())
		doc, err := readLegacyJSON(filepath.Join(base, e.Name()))
		if err != nil {
			return err
		}
		if doc == nil {
			continue
		}
		lib := libraryFromJSON(doc)
		if err := h.saveLibrary(ctx, tx, uid, lib); err != nil {
			return err
		}
		stats["libraries"]++
	}
	return nil
}

func importHistory(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	base := filepath.Join(dir, "history")
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !legacyStoreFile(e.Name()) {
			continue
		}
		uid := legacyBaseName(e.Name())
		doc, err := readLegacyJSON(filepath.Join(base, e.Name()))
		if err != nil {
			return err
		}
		if doc == nil {
			continue
		}
		var totalPlay, totalSec int64
		for key, v := range asMap(doc["items"]) {
			m := asMap(v)
			if m == nil {
				continue
			}
			source := defaultStr(str(m, "source"), "qq")
			songID := str(m, "id")
			if songID == "" {
				if i := strings.IndexByte(key, ':'); i > 0 {
					source, songID = key[:i], key[i+1:]
				}
			}
			if songID == "" {
				continue
			}
			play := int64(intVal(m["count"]))
			sec := int64(intVal(m["listenSec"]))
			lastAt := intVal(m["lastAt"])
			if _, err = tx.ExecContext(ctx,
				`INSERT INTO history (uid, source, song_id, name, artist, album, cover, duration, play_count, listen_sec, last_at, meta)
				 VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
				 ON DUPLICATE KEY UPDATE play_count = VALUES(play_count), listen_sec = VALUES(listen_sec),
					last_at = VALUES(last_at), meta = VALUES(meta)`,
				uid, truncRunes(source, 32), truncRunes(songID, 191),
				truncRunes(str(m, "name"), 255), truncRunes(str(m, "artist"), 255),
				truncRunes(str(m, "album"), 255), truncRunes(str(m, "cover"), 1024),
				intVal(m["duration"]), play, sec, lastAt, string(jsonBytes(m))); err != nil {
				return err
			}
			totalPlay += play
			totalSec += sec
			stats["history"]++
		}
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO history_totals (uid, listen_sec, play_count) VALUES (?,?,?)
			 ON DUPLICATE KEY UPDATE listen_sec = VALUES(listen_sec), play_count = VALUES(play_count)`,
			uid, totalSec, totalPlay); err != nil {
			return err
		}
	}
	return nil
}

func importLikes(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "likes"))
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	now := time.Now()
	for target, list := range asMap(root["items"]) {
		for _, liker := range asSlice(list) {
			uid := phpString(liker)
			if uid == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT IGNORE INTO likes (target_uid, liker_uid, created_at) VALUES (?,?,?)`,
				target, uid, now); err != nil {
				return err
			}
			stats["likes"]++
		}
	}
	return nil
}

func importVisits(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "visits"))
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	for uid, list := range asMap(root["items"]) {
		for _, v := range asSlice(list) {
			m := asMap(v)
			if m == nil {
				continue
			}
			visitor := str(m, "visitorId")
			if visitor == "" {
				continue
			}
			when := parseLegacyTime(str(m, "time"))
			if when == nil {
				when = time.Now()
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT INTO visits (uid, visitor_id, visitor_name, visitor_avatar, time, updated_at)
				 VALUES (?,?,?,?,?,?) ON DUPLICATE KEY UPDATE visitor_name = VALUES(visitor_name),
				 visitor_avatar = VALUES(visitor_avatar), time = VALUES(time), updated_at = VALUES(updated_at)`,
				uid, visitor, truncRunes(str(m, "visitorName"), 64),
				truncRunes(str(m, "visitorAvatar"), 1024), truncRunes(str(m, "time"), 40), when); err != nil {
				return err
			}
			stats["visits"]++
		}
	}
	return nil
}

func importFriends(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "friends"))
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	now := time.Now()
	for uid, list := range asMap(root["friends"]) {
		for _, f := range asSlice(list) {
			fuid := phpString(f)
			if fuid == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT IGNORE INTO friendships (uid, friend_uid, created_at) VALUES (?,?,?)`,
				uid, fuid, now); err != nil {
				return err
			}
			stats["friendships"]++
		}
	}
	for toUID, list := range asMap(root["requests"]) {
		for _, v := range asSlice(list) {
			m := asMap(v)
			if m == nil {
				continue
			}
			from := str(m, "fromUid")
			if from == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT IGNORE INTO friend_requests (to_uid, from_uid, from_username, from_nickname, from_avatar, ts)
				 VALUES (?,?,?,?,?,?)`,
				toUID, from, truncRunes(str(m, "fromUsername"), 32),
				truncRunes(str(m, "fromNickname"), 64), truncRunes(str(m, "fromAvatar"), 1024),
				intVal(m["ts"])); err != nil {
				return err
			}
			stats["friend_requests"]++
		}
	}
	return nil
}

func importChats(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "chats"))
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	for owner, convs := range root {
		for cid, v := range asMap(convs) {
			m := asMap(v)
			if m == nil {
				continue
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT IGNORE INTO conversations (owner_uid, conv_id, peer_uid, peer_username, peer_nickname,
				 peer_avatar, last_text, last_ts, unread) VALUES (?,?,?,?,?,?,?,?,?)`,
				owner, cid, truncRunes(str(m, "peerUid"), 64), truncRunes(str(m, "peerUsername"), 32),
				truncRunes(str(m, "peerNickname"), 64), truncRunes(str(m, "peerAvatar"), 1024),
				truncRunes(str(m, "lastText"), 700), intVal(m["lastTs"]), intVal(m["unread"])); err != nil {
				return err
			}
			stats["conversations"]++
		}
	}

	base := filepath.Join(dir, "messages")
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !legacyStoreFile(e.Name()) {
			continue
		}
		cid := legacyBaseName(e.Name())
		doc, err := readLegacyJSON(filepath.Join(base, e.Name()))
		if err != nil {
			return err
		}
		if doc == nil {
			continue
		}
		for _, item := range asSlice(doc["messages"]) {
			m := asMap(item)
			if m == nil {
				continue
			}
			kind := defaultStr(str(m, "kind"), "text")
			if _, err = tx.ExecContext(ctx,
				`INSERT INTO messages (conv_id, from_uid, to_uid, from_name, from_avatar, text, ts, song, kind, media_url, duration)
				 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
				cid, truncRunes(str(m, "fromUid"), 64), truncRunes(str(m, "toUid"), 64),
				truncRunes(str(m, "fromName"), 64), truncRunes(str(m, "fromAvatar"), 1024),
				truncRunes(str(m, "text"), 700), intVal(m["ts"]), jsonOrNil(m["song"]), truncRunes(kind, 16),
				truncRunes(str(m, "mediaUrl"), 1024), intVal(m["duration"])); err != nil {
				return err
			}
			stats["messages"]++
		}
	}
	return nil
}

func importInvites(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	root, err := readLegacyJSON(legacyStorePath(dir, "invites"))
	if err != nil {
		return err
	}
	if root == nil {
		return nil
	}
	for toUID, list := range root {
		for _, v := range asSlice(list) {
			m := asMap(v)
			if m == nil {
				continue
			}
			id := str(m, "id")
			if id == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT IGNORE INTO room_invites (id, to_uid, from_uid, from_username, from_nickname,
				 from_avatar, room_id, room_name, ts, status) VALUES (?,?,?,?,?,?,?,?,?,?)`,
				id, toUID, truncRunes(str(m, "fromUid"), 64), truncRunes(str(m, "fromUsername"), 32),
				truncRunes(str(m, "fromNickname"), 64), truncRunes(str(m, "fromAvatar"), 1024),
				truncRunes(str(m, "roomId"), 128), truncRunes(str(m, "roomName"), 64),
				intVal(m["ts"]), defaultStr(str(m, "status"), "pending")); err != nil {
				return err
			}
			stats["invites"]++
		}
	}
	return nil
}

func importCookies(ctx context.Context, tx *sql.Tx, dir string, stats map[string]int) error {
	pairs := []struct{ sub, provider string }{
		{"netease_cookies", "netease"},
		{"qq_cookies", "qq"},
	}
	for _, p := range pairs {
		base := filepath.Join(dir, p.sub)
		entries, err := os.ReadDir(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir() || !legacyStoreFile(e.Name()) {
				continue
			}
			uid := legacyBaseName(e.Name())
			doc, err := readLegacyJSON(filepath.Join(base, e.Name()))
			if err != nil {
				return err
			}
			if doc == nil {
				continue
			}
			value := str(doc, "cookie")
			if value == "" {
				continue
			}
			when := parseLegacyTime(str(doc, "updatedAt"))
			if when == nil {
				when = time.Now()
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT INTO source_cookies (uid, provider, value, updated_at) VALUES (?,?,?,?)
				 ON DUPLICATE KEY UPDATE value = VALUES(value), updated_at = VALUES(updated_at)`,
				uid, p.provider, value, when); err != nil {
				return err
			}
			stats["cookies"]++
		}
	}
	return nil
}

func parseLegacyTime(v string) any {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05+00:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t
		}
	}
	return nil
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func jsonOrNil(v any) any {
	if v == nil {
		return nil
	}
	return string(jsonBytes(v))
}
