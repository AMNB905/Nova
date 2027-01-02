package accounts

import (
	"context"
	"database/sql"
	"fmt"
)

// EnsureSchema creates every table used by the accounts module. It is safe to
// call on every boot (CREATE TABLE IF NOT EXISTS) and is a no-op when the
// process has no MySQL connection.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	for _, stmt := range schemaStatements {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("accounts schema: %w", err)
		}
	}
	// status_song 存的是客户端推上来的一整段曲目 JSON（远超 255 字节），
	// 老库按 VARCHAR(255) 建过表，这里统一放宽；重复执行是幂等的。
	if _, err := db.ExecContext(ctx,
		`ALTER TABLE users MODIFY COLUMN status_song VARCHAR(1024) NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("accounts schema: widen status_song: %w", err)
	}
	// 搜索昵称要能命中前缀索引：老库建表时没有这一列索引，这里按需补一次。
	// 失败不影响启动（只影响搜索性能），所以这里刻意吞掉错误。
	var nicknameIndexed int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.statistics
		 WHERE table_schema = DATABASE() AND table_name = 'users' AND index_name = 'idx_users_nickname'`,
	).Scan(&nicknameIndexed); err == nil && nicknameIndexed == 0 {
		_, _ = db.ExecContext(ctx, `ALTER TABLE users ADD KEY idx_users_nickname (nickname)`)
	}
	// 私聊撤回：老库 messages 没这列，幂等补上，失败不阻塞启动。
	var recalledColumn int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.columns
		 WHERE table_schema = DATABASE() AND table_name = 'messages' AND column_name = 'recalled'`,
	).Scan(&recalledColumn); err == nil && recalledColumn == 0 {
		_, _ = db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN recalled TINYINT NOT NULL DEFAULT 0`)
	}
	// 主页隐私开关（0.7.81）：老库没有这三列，幂等补上，默认全开。
	for _, col := range []string{"show_online", "show_now_playing", "show_visitors"} {
		var exists int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.columns
			 WHERE table_schema = DATABASE() AND table_name = 'users' AND column_name = ?`, col,
		).Scan(&exists); err == nil && exists == 0 {
			if _, err := db.ExecContext(ctx,
				`ALTER TABLE users ADD COLUMN `+col+` TINYINT(1) NOT NULL DEFAULT 1`); err != nil {
				return fmt.Errorf("accounts schema: add %s: %w", col, err)
			}
		}
	}
	// 回忆坐标（0.9.28）：听歌统计桶补播放次数与首次播放时刻，老库幂等加列。
	for _, col := range []struct{ name, ddl string }{
		{"play_count", "INT NOT NULL DEFAULT 0"},
		{"first_played_at", "BIGINT NOT NULL DEFAULT 0"},
	} {
		var exists int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.columns
			 WHERE table_schema = DATABASE() AND table_name = 'listen_stats' AND column_name = ?`, col.name,
		).Scan(&exists); err == nil && exists == 0 {
			if _, err := db.ExecContext(ctx,
				`ALTER TABLE listen_stats ADD COLUMN `+col.name+` `+col.ddl); err != nil {
				return fmt.Errorf("accounts schema: add listen_stats.%s: %w", col.name, err)
			}
		}
	}
	return nil
}

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS users (
		uid VARCHAR(64) NOT NULL,
		username VARCHAR(32) NOT NULL,
		nickname VARCHAR(64) NOT NULL DEFAULT '',
		avatar VARCHAR(1024) NOT NULL DEFAULT '',
		bio VARCHAR(255) NOT NULL DEFAULT '',
		profile_theme VARCHAR(32) NOT NULL DEFAULT 'aurora',
		status_emoji VARCHAR(32) NOT NULL DEFAULT '🎧',
		status_text VARCHAR(255) NOT NULL DEFAULT '',
		status_cover VARCHAR(1024) NOT NULL DEFAULT '',
		status_song VARCHAR(255) NOT NULL DEFAULT '',
		status_lyric VARCHAR(1024) NOT NULL DEFAULT '',
		banner VARCHAR(1024) NOT NULL DEFAULT '',
		wallpaper VARCHAR(1024) NOT NULL DEFAULT '',
		listen_id CHAR(10) NOT NULL DEFAULT '',
		last_active_at DATETIME(3) NULL,
		password_hash VARCHAR(255) NOT NULL,
		created_at DATETIME(3) NOT NULL,
		history_public TINYINT(1) NOT NULL DEFAULT 1,
		show_online TINYINT(1) NOT NULL DEFAULT 1,
		show_now_playing TINYINT(1) NOT NULL DEFAULT 1,
		show_visitors TINYINT(1) NOT NULL DEFAULT 1,
		netease_uid VARCHAR(32) NOT NULL DEFAULT '',
		netease_nickname VARCHAR(64) NOT NULL DEFAULT '',
		netease_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		qq_uin VARCHAR(32) NOT NULL DEFAULT '',
		qq_nickname VARCHAR(64) NOT NULL DEFAULT '',
		qq_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		favorite_pinned_keys JSON NULL,
		favorite_custom_order JSON NULL,
		banned TINYINT(1) NOT NULL DEFAULT 0,
		banned_at DATETIME(3) NULL,
		PRIMARY KEY (uid),
		UNIQUE KEY uk_users_username (username),
		UNIQUE KEY uk_users_listen_id (listen_id),
		KEY idx_users_created (created_at)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS sessions (
		token_hash CHAR(64) NOT NULL,
		user_id VARCHAR(64) NOT NULL,
		expires_at DATETIME(3) NOT NULL,
		created_at DATETIME(3) NOT NULL,
		PRIMARY KEY (token_hash),
		KEY idx_sessions_user (user_id),
		KEY idx_sessions_expiry (expires_at)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS library_meta (
		uid VARCHAR(64) NOT NULL,
		revision BIGINT NOT NULL DEFAULT 0,
		updated_at VARCHAR(64) NOT NULL DEFAULT '',
		PRIMARY KEY (uid)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS playlists (
		uid VARCHAR(64) NOT NULL,
		id VARCHAR(64) NOT NULL,
		name VARCHAR(255) NOT NULL DEFAULT '',
		created_at VARCHAR(64) NOT NULL DEFAULT '',
		cover VARCHAR(1024) NOT NULL DEFAULT '',
		is_public TINYINT(1) NOT NULL DEFAULT 0,
		updated_at VARCHAR(64) NOT NULL DEFAULT '',
		pinned_keys JSON NULL,
		custom_order JSON NULL,
		migrated_from JSON NULL,
		position INT NOT NULL DEFAULT 0,
		meta JSON NOT NULL,
		PRIMARY KEY (uid, id),
		KEY idx_playlists_uid_pos (uid, position)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS playlist_songs (
		uid VARCHAR(64) NOT NULL,
		playlist_id VARCHAR(64) NOT NULL,
		source VARCHAR(32) NOT NULL DEFAULT 'qq',
		song_id VARCHAR(191) NOT NULL DEFAULT '',
		position INT NOT NULL DEFAULT 0,
		song JSON NOT NULL,
		PRIMARY KEY (uid, playlist_id, source, song_id),
		KEY idx_ps_uid_pl_pos (uid, playlist_id, position)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS favorites (
		uid VARCHAR(64) NOT NULL,
		source VARCHAR(32) NOT NULL DEFAULT 'qq',
		song_id VARCHAR(191) NOT NULL DEFAULT '',
		position INT NOT NULL DEFAULT 0,
		song JSON NOT NULL,
		PRIMARY KEY (uid, source, song_id),
		KEY idx_favorites_uid_pos (uid, position)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS library_tombstones (
		kind VARCHAR(24) NOT NULL,
		uid VARCHAR(64) NOT NULL,
		tkey VARCHAR(400) NOT NULL,
		deleted_at VARCHAR(64) NOT NULL DEFAULT '',
		meta JSON NOT NULL,
		PRIMARY KEY (kind, uid, tkey)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS history (
		uid VARCHAR(64) NOT NULL,
		source VARCHAR(32) NOT NULL DEFAULT 'qq',
		song_id VARCHAR(191) NOT NULL DEFAULT '',
		name VARCHAR(255) NOT NULL DEFAULT '',
		artist VARCHAR(255) NOT NULL DEFAULT '',
		album VARCHAR(255) NOT NULL DEFAULT '',
		cover VARCHAR(1024) NOT NULL DEFAULT '',
		duration INT NOT NULL DEFAULT 0,
		play_count INT NOT NULL DEFAULT 0,
		listen_sec BIGINT NOT NULL DEFAULT 0,
		last_at BIGINT NOT NULL DEFAULT 0,
		meta JSON NOT NULL,
		PRIMARY KEY (uid, source, song_id),
		KEY idx_history_uid_last (uid, last_at),
		KEY idx_history_uid_count (uid, play_count)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS history_totals (
		uid VARCHAR(64) NOT NULL,
		listen_sec BIGINT NOT NULL DEFAULT 0,
		play_count BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (uid)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS likes (
		target_uid VARCHAR(64) NOT NULL,
		liker_uid VARCHAR(64) NOT NULL,
		created_at DATETIME(3) NOT NULL,
		PRIMARY KEY (target_uid, liker_uid),
		KEY idx_likes_liker (liker_uid)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS visits (
		uid VARCHAR(64) NOT NULL,
		visitor_id VARCHAR(64) NOT NULL,
		visitor_name VARCHAR(64) NOT NULL DEFAULT '',
		visitor_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		time VARCHAR(40) NOT NULL DEFAULT '',
		updated_at DATETIME(3) NOT NULL,
		PRIMARY KEY (uid, visitor_id),
		KEY idx_visits_uid_time (uid, updated_at)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS friend_requests (
		to_uid VARCHAR(64) NOT NULL,
		from_uid VARCHAR(64) NOT NULL,
		from_username VARCHAR(32) NOT NULL DEFAULT '',
		from_nickname VARCHAR(64) NOT NULL DEFAULT '',
		from_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		ts BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (to_uid, from_uid),
		KEY idx_freq_to_ts (to_uid, ts)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS friendships (
		uid VARCHAR(64) NOT NULL,
		friend_uid VARCHAR(64) NOT NULL,
		created_at DATETIME(3) NOT NULL,
		PRIMARY KEY (uid, friend_uid),
		KEY idx_friendships_friend (friend_uid)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS conversations (
		owner_uid VARCHAR(64) NOT NULL,
		conv_id VARCHAR(140) NOT NULL,
		peer_uid VARCHAR(64) NOT NULL DEFAULT '',
		peer_username VARCHAR(32) NOT NULL DEFAULT '',
		peer_nickname VARCHAR(64) NOT NULL DEFAULT '',
		peer_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		last_text VARCHAR(700) NOT NULL DEFAULT '',
		last_ts BIGINT NOT NULL DEFAULT 0,
		unread INT NOT NULL DEFAULT 0,
		PRIMARY KEY (owner_uid, conv_id),
		KEY idx_conversations_owner_ts (owner_uid, last_ts)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS messages (
		id BIGINT NOT NULL AUTO_INCREMENT,
		conv_id VARCHAR(140) NOT NULL,
		from_uid VARCHAR(64) NOT NULL DEFAULT '',
		to_uid VARCHAR(64) NOT NULL DEFAULT '',
		from_name VARCHAR(64) NOT NULL DEFAULT '',
		from_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		text VARCHAR(700) NOT NULL DEFAULT '',
		ts BIGINT NOT NULL DEFAULT 0,
		song JSON NULL,
		kind VARCHAR(16) NOT NULL DEFAULT 'text',
		media_url VARCHAR(1024) NOT NULL DEFAULT '',
		duration INT NOT NULL DEFAULT 0,
		recalled TINYINT NOT NULL DEFAULT 0,
		PRIMARY KEY (id),
		KEY idx_messages_conv_ts (conv_id, ts, id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS room_invites (
		id VARCHAR(32) NOT NULL,
		to_uid VARCHAR(64) NOT NULL,
		from_uid VARCHAR(64) NOT NULL DEFAULT '',
		from_username VARCHAR(32) NOT NULL DEFAULT '',
		from_nickname VARCHAR(64) NOT NULL DEFAULT '',
		from_avatar VARCHAR(1024) NOT NULL DEFAULT '',
		room_id VARCHAR(128) NOT NULL DEFAULT '',
		room_name VARCHAR(64) NOT NULL DEFAULT '',
		ts BIGINT NOT NULL DEFAULT 0,
		status VARCHAR(16) NOT NULL DEFAULT 'pending',
		PRIMARY KEY (id),
		KEY idx_room_invites_to_ts (to_uid, ts)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS source_cookies (
		uid VARCHAR(64) NOT NULL,
		provider VARCHAR(16) NOT NULL,
		value MEDIUMTEXT NOT NULL,
		updated_at DATETIME(3) NOT NULL,
		PRIMARY KEY (uid, provider)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

	`CREATE TABLE IF NOT EXISTS listen_stats (
		uid VARCHAR(64) NOT NULL,
		day_key CHAR(10) NOT NULL,
		hour TINYINT NOT NULL,
		song_key VARCHAR(255) NOT NULL,
		title VARCHAR(255) NOT NULL DEFAULT '',
		artist VARCHAR(255) NOT NULL DEFAULT '',
		album VARCHAR(255) NOT NULL DEFAULT '',
		cover_url VARCHAR(1024) NOT NULL DEFAULT '',
		duration_ms BIGINT NOT NULL DEFAULT 0,
		last_played_at BIGINT NOT NULL DEFAULT 0,
		play_count INT NOT NULL DEFAULT 0,
		first_played_at BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (uid, day_key, hour, song_key),
		KEY idx_listen_stats_uid_day (uid, day_key)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
}
