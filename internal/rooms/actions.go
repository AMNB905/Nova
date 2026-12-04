package rooms

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ammusic/internal/httpx"
)

var voicePathRe = regexp.MustCompile(`(?i)^(?:.*)?/voice/([A-Za-z0-9.\-]+)\.(amr|aac|m4a|ogg|opus)$`)

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func (h *handler) actions() map[string]func(context.Context, *http.Request, *params) (string, any, error) {
	return map[string]func(context.Context, *http.Request, *params) (string, any, error){
		"create":        h.actCreate,
		"join":          h.actJoin,
		"leave":         h.actLeave,
		"heartbeat":     h.actHeartbeat,
		"status":        h.actStatus,
		"update":        h.actUpdate,
		"add_song":      h.actAddSong,
		"remove_song":   h.actRemoveSong,
		"reorder":       h.actReorder,
		"chat_send":     h.actChatSend,
		"chat_history":  h.actChatHistory,
		"order_request": h.actOrderRequest,
		"order_decide":  h.actOrderDecide,
		"web_toggle":    h.actWebToggle,
		"web_qr":        h.actWebQR,
		"voice_upload":  h.actVoiceUpload,
	}
}

// ---------------------------------------------------------------- create

func (h *handler) actCreate(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	name := trim(p.Get("name"))
	if name == "" || runeLen(name) > 20 {
		return "", nil, fail(1, "昵称不能为空或过长")
	}
	h.cleanup(ctx)

	uid := memberUID(p)
	isAccount := 0
	if isAccountRequest(p) {
		isAccount = 1
	}
	now := time.Now().Unix()

	tx, err := h.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, fail(1, "创建房间失败")
	}
	defer func() { _ = tx.Rollback() }()

	var rid string
	for i := 0; i < 30; i++ {
		cand := randomRoomID()
		var one int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM listen_rooms WHERE room_id=?", cand).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			rid = cand
			break
		}
		if err != nil {
			return "", nil, fail(1, "创建房间失败")
		}
	}
	if rid == "" {
		rid = randomRoomID()
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO listen_rooms(room_id,owner_uid,created_at,updated_at) VALUES(?,?,?,?)",
		rid, uid, now, now); err != nil {
		return "", nil, fail(1, "创建房间失败")
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO listen_room_members(room_id,uid,name,avatar,username,bio,is_account,last_seen) VALUES(?,?,?,?,?,?,?,?)",
		rid, uid, name, trim(p.Get("avatar")), strings.ToLower(trim(p.Get("username"))),
		truncRunes(trim(p.Get("bio")), 120), isAccount, now); err != nil {
		return "", nil, fail(1, "创建房间失败")
	}
	room, err := h.selectRoom(ctx, tx, rid, false)
	if err != nil || room == nil {
		return "", nil, fail(1, "创建房间失败")
	}
	out, err := h.roomPublicOut(ctx, tx, r, room)
	if err != nil {
		return "", nil, fail(1, "创建房间失败")
	}
	out["you"] = uid
	if err := tx.Commit(); err != nil {
		return "", nil, fail(1, "创建房间失败")
	}
	return "创建成功", out, nil
}

// ---------------------------------------------------------------- join

func (h *handler) actJoin(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	name := trim(p.Get("name"))
	if rid == "" || name == "" || runeLen(name) > 20 {
		return "", nil, fail(1, "房间号和昵称不能为空或过长")
	}
	fromWeb := p.Get("web") == "1"
	uid := memberUID(p)
	isAccount := 0
	if isAccountRequest(p) {
		isAccount = 1
	}
	avatar := trim(p.Get("avatar"))
	username := strings.ToLower(trim(p.Get("username")))
	bio := truncRunes(trim(p.Get("bio")), 120)
	now := time.Now().Unix()

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if fromWeb && !room.webEnabled {
			return nil, fail(5, "房主还没有开启网页一起听")
		}
		var count int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM listen_room_members WHERE room_id=?", rid).Scan(&count); err != nil {
			return nil, err
		}
		if count >= maxMembers {
			return nil, fail(3, "房间已满")
		}
		var one int
		err := tx.QueryRowContext(ctx,
			"SELECT 1 FROM listen_room_members WHERE room_id=? AND uid=?", rid, uid).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO listen_room_members(room_id,uid,name,avatar,username,bio,is_account,last_seen) VALUES(?,?,?,?,?,?,?,?)",
				rid, uid, name, avatar, username, bio, isAccount, now); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			if _, err := tx.ExecContext(ctx,
				"UPDATE listen_room_members SET name=?,avatar=?,username=?,bio=?,is_account=?,last_seen=? WHERE room_id=? AND uid=?",
				name, avatar, username, bio, isAccount, now, rid, uid); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", now, rid); err != nil {
			return nil, err
		}
		room, err = h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "加入房间失败")
	}
	outMap, _ := out.(map[string]any)
	if outMap != nil {
		outMap["you"] = uid
	}
	return "加入成功", outMap, nil
}

// ---------------------------------------------------------------- leave

func (h *handler) actLeave(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	uid := memberUID(p)
	_, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, nil
		}
		if _, err := requireMember(ctx, tx, rid, uid); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM listen_room_members WHERE room_id=? AND uid=?", rid, uid); err != nil {
			return nil, err
		}
		var next string
		err := tx.QueryRowContext(ctx,
			"SELECT uid FROM listen_room_members WHERE room_id=? ORDER BY join_order LIMIT 1", rid).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			for _, table := range []string{"listen_room_members", "listen_room_queue", "listen_room_chat", "listen_room_play_log", "listen_rooms"} {
				if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE room_id=?", rid); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		owner := room.owner
		if owner == uid {
			owner = next
		}
		// Web guests cannot control playback, so hand the room to an app member.
		if owner != room.owner && strings.HasPrefix(owner, "web") {
			var appOwner string
			err := tx.QueryRowContext(ctx,
				"SELECT uid FROM listen_room_members WHERE room_id=? AND uid NOT LIKE 'web%' ORDER BY join_order LIMIT 1",
				rid).Scan(&appOwner)
			if err == nil && appOwner != "" {
				owner = appOwner
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET owner_uid=?,updated_at=? WHERE room_id=?",
			owner, time.Now().Unix(), rid); err != nil {
			return nil, err
		}
		return nil, nil
	})
	// PHP swallows every failure here and still answers成功.
	_ = err
	return "已退出", nil, nil
}

// ---------------------------------------------------------------- heartbeat

func (h *handler) actHeartbeat(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	uid := memberUID(p)
	incr, _ := strconv.Atoi(trim(p.Get("incr")))
	if incr < 0 {
		incr = 0
	}
	if incr > 10 {
		incr = 10
	}
	now := time.Now().Unix()
	rid := trim(p.Get("room"))

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if _, err := requireMember(ctx, tx, rid, uid); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_room_members SET last_seen=?,listen_seconds=listen_seconds+? WHERE room_id=? AND uid=?",
			now, incr, rid, uid); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=?,total_duration=total_duration+? WHERE room_id=?",
			now, incr, rid); err != nil {
			return nil, err
		}
		room, err := h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "心跳失败")
	}
	return "ok", out, nil
}

// ---------------------------------------------------------------- status

func (h *handler) actStatus(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	room, err := h.selectRoom(ctx, h.d.DB, rid, false)
	if err != nil {
		return "", nil, fail(1, "查询失败")
	}
	if room == nil {
		return "", nil, fail(2, "房间不存在或已过期")
	}
	if uid := trim(p.Get("uid")); uid != "" {
		if _, err := requireMember(ctx, h.d.DB, rid, uid); err != nil {
			return "", nil, failMsg(err, "查询失败")
		}
	}
	out, err := h.roomPublicOut(ctx, h.d.DB, r, room)
	if err != nil {
		return "", nil, fail(1, "查询失败")
	}
	return "ok", out, nil
}

// ---------------------------------------------------------------- update

func (h *handler) actUpdate(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	uid := memberUID(p)
	now := time.Now().Unix()
	flags := h.schema()

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if _, err := requireMember(ctx, tx, rid, uid); err != nil {
			return nil, err
		}
		if room.owner != uid {
			return nil, fail(4, "只有房主可以控制播放")
		}

		id := trim(p.Get("song_id"))
		name := truncRunes(trim(p.Get("song_name")), 255)
		artist := truncRunes(trim(p.Get("song_artist")), 255)
		album := truncRunes(trim(p.Get("song_album")), 255)
		cover := trim(p.Get("song_cover"))
		duration, _ := strconv.ParseInt(trim(p.Get("song_duration")), 10, 64)
		if duration < 0 {
			duration = 0
		}
		position, _ := strconv.ParseInt(trim(p.Get("position")), 10, 64)
		if position < 0 {
			position = 0
		}
		playing := 0
		if p.Get("playing") == "1" {
			playing = 1
		}
		totalCount := room.totalCount

		var songID, songSource, songName, songArtist, songAlbum, songCover any
		if id != "" && id != "0" {
			src := normalizeSource(p.Get("song_source"))
			changed := !room.songID.Valid || room.songID.String != id || normalizeSource(room.songSource.String) != src
			if changed {
				title := strings.Trim(trim(p.Get("song_name"))+" - "+trim(p.Get("song_artist")), " -")
				if _, err := tx.ExecContext(ctx,
					"INSERT INTO listen_room_play_log(room_id,source,song_id,title,play_count) VALUES(?,?,?,?,1) "+
						"ON DUPLICATE KEY UPDATE title=VALUES(title),play_count=play_count+1",
					rid, src, id, title); err != nil {
					return nil, err
				}
				if _, err := tx.ExecContext(ctx,
					"UPDATE listen_room_members SET listen_count=listen_count+1 WHERE room_id=? AND uid=?",
					rid, uid); err != nil {
					return nil, err
				}
				totalCount++
			}
			songID, songSource, songName, songArtist, songAlbum, songCover = id, src, name, artist, album, cover
		}

		stateAt := ""
		args := []any{songID, songSource, songName, songArtist, songAlbum, songCover, duration,
			position, playing, totalCount, now}
		if flags.stateAt {
			stateAt = ",state_at=?"
			args = append(args, time.Now().UnixMilli())
		}
		args = append(args, rid)
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET song_id=?,song_source=?,song_name=?,song_artist=?,song_album=?,song_cover=?,"+
				"song_duration=?,position_ms=?,playing=?,total_count=?,updated_at=?"+stateAt+" WHERE room_id=?",
			args...); err != nil {
			return nil, err
		}
		room, err := h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "更新播放状态失败")
	}
	return "ok", out, nil
}

// ---------------------------------------------------------------- queue

func (h *handler) actAddSong(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	uid := memberUID(p)
	id := trim(p.Get("song_id"))
	if id == "" || id == "0" {
		return "", nil, fail(1, "缺少歌曲信息")
	}
	source := normalizeSource(p.Get("song_source"))
	now := time.Now().Unix()
	rid := trim(p.Get("room"))

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if _, err := requireOrderPermission(ctx, tx, room, uid); err != nil {
			return nil, err
		}
		var sort int64
		if err := tx.QueryRowContext(ctx,
			"SELECT COALESCE(MAX(sort_order),0)+1 FROM listen_room_queue WHERE room_id=?", rid).Scan(&sort); err != nil {
			return nil, err
		}
		duration, _ := strconv.ParseInt(trim(p.Get("song_duration")), 10, 64)
		if duration < 0 {
			duration = 0
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT IGNORE INTO listen_room_queue(room_id,song_id,source,name,artist,album,cover,duration,added_by,sort_order) VALUES(?,?,?,?,?,?,?,?,?,?)",
			rid, id, source, truncRunes(trim(p.Get("song_name")), 255), truncRunes(trim(p.Get("song_artist")), 255),
			truncRunes(trim(p.Get("song_album")), 255), trim(p.Get("song_cover")), duration, uid, sort); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", now, rid); err != nil {
			return nil, err
		}
		room, err := h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "添加失败")
	}
	return "ok", out, nil
}

func (h *handler) actRemoveSong(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	uid := memberUID(p)
	id := trim(p.Get("song_id"))
	source := normalizeSource(p.Get("song_source"))
	rid := trim(p.Get("room"))

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if _, err := requireMember(ctx, tx, rid, uid); err != nil {
			return nil, err
		}
		var queueID int64
		var addedBy string
		err := tx.QueryRowContext(ctx,
			"SELECT queue_id,added_by FROM listen_room_queue WHERE room_id=? AND source=? AND song_id=?",
			rid, source, id).Scan(&queueID, &addedBy)
		if errors.Is(err, sql.ErrNoRows) {
			return h.roomPublicOut(ctx, tx, r, room)
		}
		if err != nil {
			return nil, err
		}
		if room.owner != uid && addedBy != uid {
			return nil, fail(4, "只能删除自己添加的歌曲")
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM listen_room_queue WHERE queue_id=?", queueID); err != nil {
			return nil, err
		}
		now := time.Now().Unix()
		if room.songID.Valid && room.songID.String == id && normalizeSource(room.songSource.String) == source {
			if _, err := tx.ExecContext(ctx,
				"UPDATE listen_rooms SET playing=0,position_ms=0,updated_at=? WHERE room_id=?", now, rid); err != nil {
				return nil, err
			}
		} else if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", now, rid); err != nil {
			return nil, err
		}
		room, err = h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "移除失败")
	}
	return "ok", out, nil
}

func (h *handler) actReorder(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	uid := memberUID(p)
	var tokens []string
	for _, part := range strings.Split(trim(p.Get("order")), ",") {
		if t := trim(part); t != "" {
			tokens = append(tokens, t)
		}
	}
	rid := trim(p.Get("room"))

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if _, err := requireMember(ctx, tx, rid, uid); err != nil {
			return nil, err
		}
		if room.owner != uid {
			return nil, fail(4, "只有房主可以排序队列")
		}
		type qrow struct {
			queueID int64
			key     string
		}
		var rows []qrow
		cur, err := tx.QueryContext(ctx,
			"SELECT queue_id,source,song_id FROM listen_room_queue WHERE room_id=? ORDER BY sort_order,queue_id", rid)
		if err != nil {
			return nil, err
		}
		for cur.Next() {
			var id int64
			var src, song string
			if err := cur.Scan(&id, &src, &song); err != nil {
				_ = cur.Close()
				return nil, err
			}
			rows = append(rows, qrow{queueID: id, key: src + ":" + song})
		}
		if err := cur.Err(); err != nil {
			_ = cur.Close()
			return nil, err
		}
		_ = cur.Close()

		by := make(map[string]qrow, len(rows))
		for _, x := range rows {
			by[x.key] = x
		}
		ordered := make([]qrow, 0, len(rows))
		used := make(map[int64]bool, len(rows))
		for _, key := range tokens {
			if x, ok := by[key]; ok && !used[x.queueID] {
				ordered = append(ordered, x)
				used[x.queueID] = true
			}
		}
		for _, x := range rows {
			if !used[x.queueID] {
				ordered = append(ordered, x)
				used[x.queueID] = true
			}
		}
		for i, x := range ordered {
			if _, err := tx.ExecContext(ctx,
				"UPDATE listen_room_queue SET sort_order=? WHERE queue_id=?", i+1, x.queueID); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", time.Now().Unix(), rid); err != nil {
			return nil, err
		}
		updated, err := h.selectRoom(ctx, tx, rid, false)
		if err != nil || updated == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, updated)
	})
	if err != nil {
		return "", nil, failMsg(err, "排序失败")
	}
	return "ok", out, nil
}

// ---------------------------------------------------------------- chat

func (h *handler) actChatSend(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	uid := memberUID(p)
	kind := "text"
	if p.Get("kind") == "voice" {
		kind = "voice"
	}

	text := ""
	mediaURL := ""
	mediaDuration := int64(0)

	if kind == "voice" {
		mediaURL = trim(p.Get("media_url"))
		if mediaURL == "" {
			return "", nil, fail(1, "语音地址不能为空")
		}
		if runeLen(mediaURL) > 255 {
			return "", nil, fail(1, "语音地址过长")
		}
		if d, err := strconv.ParseInt(trim(p.Get("duration")), 10, 64); err == nil {
			mediaDuration = d
		}
		if mediaDuration < 0 || mediaDuration > voiceMaxSecs {
			mediaDuration = 0
		}
		host := requestHost(r)
		if host == "" {
			return "", nil, fail(1, "语音地址无效")
		}
		u, err := url.Parse(mediaURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, host) {
			return "", nil, fail(1, "语音地址无效")
		}
		m := voicePathRe.FindStringSubmatch(u.Path)
		if m == nil {
			return "", nil, fail(1, "语音地址无效")
		}
		if st, err := os.Stat(filepath.Join(h.voiceDir, m[1]+"."+strings.ToLower(m[2]))); err != nil || st.IsDir() {
			return "", nil, fail(1, "语音文件不存在，请重新录制")
		}
		text = "[语音]"
	} else {
		text = truncRunes(trim(p.Get("text")), 500)
		if text == "" {
			return "", nil, fail(1, "消息不能为空")
		}
	}

	now := time.Now().Unix()
	rid := trim(p.Get("room"))
	flags := h.schema()

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		member, err := requireMember(ctx, tx, rid, uid)
		if err != nil {
			return nil, err
		}
		if now-num(member["last_chat_at"]) < 1 {
			return nil, fail(4, "发送过于频繁")
		}
		if h.d.KV != nil {
			ok, err := h.d.KV.SetNX(ctx, "rooms:chat:"+rid+":"+uid, "1", time.Second)
			if err == nil && !ok {
				return nil, fail(4, "发送过于频繁")
			}
		}
		if flags.voiceCols {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO listen_room_chat(room_id,uid,name,text,created_at,kind,media_url,media_duration) VALUES(?,?,?,?,?,?,?,?)",
				rid, uid, str(member["name"]), text, now, kind, mediaURL, mediaDuration); err != nil {
				return nil, err
			}
		} else {
			if kind == "voice" {
				return nil, fail(1, "服务端暂不支持语音消息，请稍后再试")
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO listen_room_chat(room_id,uid,name,text,created_at) VALUES(?,?,?,?,?)",
				rid, uid, str(member["name"]), text, now); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_room_members SET last_chat_at=?,last_seen=? WHERE room_id=? AND uid=?",
			now, now, rid, uid); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM listen_room_chat WHERE room_id=? AND message_id NOT IN ("+
				"SELECT message_id FROM (SELECT message_id FROM listen_room_chat WHERE room_id=? "+
				"ORDER BY message_id DESC LIMIT 100) AS keep_rows)", rid, rid); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", now, rid); err != nil {
			return nil, err
		}
		var count int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM listen_room_chat WHERE room_id=?", rid).Scan(&count); err != nil {
			return nil, err
		}
		return map[string]any{"count": count}, nil
	})
	if err != nil {
		return "", nil, failMsg(err, "消息发送失败")
	}
	return "ok", out, nil
}

func (h *handler) actChatHistory(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	room, err := h.selectRoom(ctx, h.d.DB, rid, false)
	if err != nil {
		return "", nil, fail(1, "查询失败")
	}
	if room == nil {
		return "", nil, fail(2, "房间不存在或已过期")
	}
	chat, err := h.chatOnly(ctx, h.d.DB, r, room)
	if err != nil {
		return "", nil, fail(1, "查询失败")
	}
	return "ok", map[string]any{"chat": chat}, nil
}

// ---------------------------------------------------------------- order

func (h *handler) actOrderRequest(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	uid := memberUID(p)
	if rid == "" {
		return "", nil, fail(1, "参数不完整")
	}
	msg := ""
	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		member, err := requireMember(ctx, tx, rid, uid)
		if err != nil {
			return nil, err
		}
		if memberCanOrder(room, member) {
			msg = "你已有添加歌曲的权限"
			room, err = h.selectRoom(ctx, tx, rid, false)
			if err != nil || room == nil {
				return nil, err
			}
			return h.roomPublicOut(ctx, tx, r, room)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_room_members SET order_request=1 WHERE room_id=? AND uid=?", rid, uid); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", time.Now().Unix(), rid); err != nil {
			return nil, err
		}
		room, err = h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		msg = "申请已提交，等待房主批准"
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "申请失败")
	}
	return msg, out, nil
}

func (h *handler) actOrderDecide(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	uid := memberUID(p)
	target := trim(p.Get("target"))
	approve := 0
	if n, _ := strconv.Atoi(trim(p.Get("approve"))); n == 1 {
		approve = 1
	}
	all := false
	if n, _ := strconv.Atoi(trim(p.Get("all"))); n == 1 {
		all = true
	}
	if rid == "" || uid == "" {
		return "", nil, fail(1, "参数不完整")
	}
	if !all && target == "" {
		return "", nil, fail(1, "缺少申请人")
	}

	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if room.owner != uid {
			return nil, fail(4, "只有房主可以处理点歌申请")
		}
		now := time.Now().Unix()
		if all {
			reqState := 3
			if approve == 1 {
				reqState = 2
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE listen_room_members SET can_order=?, order_request=? WHERE room_id=? AND order_request=1 AND uid<>?",
				approve, reqState, rid, uid); err != nil {
				return nil, err
			}
		} else {
			if _, err := requireMember(ctx, tx, rid, target); err != nil {
				return nil, err
			}
			reqState := 3
			if approve == 1 {
				reqState = 2
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE listen_room_members SET can_order=?, order_request=? WHERE room_id=? AND uid=?",
				approve, reqState, rid, target); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET updated_at=? WHERE room_id=?", now, rid); err != nil {
			return nil, err
		}
		room, err := h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "处理失败")
	}
	msg := "已拒绝该访客的点歌申请"
	if approve == 1 {
		msg = "已允许该访客点歌"
	}
	return msg, out, nil
}

// ---------------------------------------------------------------- web

func (h *handler) actWebToggle(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	uid := memberUID(p)
	enabled := 0
	if n, _ := strconv.Atoi(trim(p.Get("enabled"))); n == 1 {
		enabled = 1
	}
	if rid == "" {
		return "", nil, fail(1, "参数不完整")
	}
	out, err := h.withRoomLock(ctx, rid, func(tx *sql.Tx, room *roomRow) (any, error) {
		if room == nil {
			return nil, fail(2, "房间不存在或已过期")
		}
		if room.owner != uid {
			return nil, fail(4, "只有房主可以开启网页一起听")
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE listen_rooms SET web_enabled=?, updated_at=? WHERE room_id=?",
			enabled, time.Now().Unix(), rid); err != nil {
			return nil, err
		}
		room, err := h.selectRoom(ctx, tx, rid, false)
		if err != nil || room == nil {
			return nil, err
		}
		return h.roomPublicOut(ctx, tx, r, room)
	})
	if err != nil {
		return "", nil, failMsg(err, "操作失败")
	}
	msg := "已关闭网页一起听"
	if enabled == 1 {
		msg = "已开启网页一起听"
	}
	return msg, out, nil
}

func (h *handler) actWebQR(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	rid := trim(p.Get("room"))
	uid := memberUID(p)
	if rid == "" {
		return "", nil, fail(1, "参数不完整")
	}
	room, err := h.selectRoom(ctx, h.d.DB, rid, false)
	if err != nil {
		return "", nil, fail(1, "查询失败")
	}
	if room == nil {
		return "", nil, fail(2, "房间不存在或已过期")
	}
	if _, err := requireMember(ctx, h.d.DB, rid, uid); err != nil {
		return "", nil, failMsg(err, "查询失败")
	}
	link := h.webRoomURL(r, rid)
	qr, err := qrMatrix(link, "M")
	if err != nil {
		return "", nil, fail(1, "二维码生成失败")
	}
	rows := make([]string, 0, qr.Size)
	for _, row := range qr.Modules {
		var b strings.Builder
		b.Grow(len(row))
		for _, v := range row {
			if v {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows = append(rows, b.String())
	}
	return "ok", map[string]any{
		"url":         link,
		"web_enabled": room.webEnabled,
		"size":        qr.Size,
		"version":     qr.Version,
		"ecc":         qr.ECC,
		"mask":        qr.Mask,
		"rows":        rows,
	}, nil
}

// ---------------------------------------------------------------- voice

func (h *handler) actVoiceUpload(ctx context.Context, r *http.Request, p *params) (string, any, error) {
	fileData, filename, fields, err := readMultipart(r)
	if err != nil {
		return "", nil, fail(1, "未收到语音文件")
	}
	for k, v := range fields {
		if p.Get(k) == "" {
			p.v.Set(k, v)
		}
	}
	uid := memberUID(p)
	rid := trim(p.Get("room"))

	room, err := h.selectRoom(ctx, h.d.DB, rid, false)
	if err != nil {
		return "", nil, fail(1, "查询失败")
	}
	if room == nil {
		return "", nil, fail(2, "房间不存在或已过期")
	}
	if _, err := requireMember(ctx, h.d.DB, rid, uid); err != nil {
		return "", nil, failMsg(err, "查询失败")
	}
	if fileData == nil || len(fileData) == 0 {
		return "", nil, fail(1, "未收到语音文件")
	}
	if len(fileData) > voiceMaxBytes {
		return "", nil, fail(1, "语音文件需小于 1MB")
	}
	ext, ok := detectVoiceExt(fileData)
	if !ok {
		return "", nil, fail(1, "语音格式不支持（仅 AMR / AAC / OGG）")
	}
	duration, _ := strconv.ParseInt(trim(p.Get("duration")), 10, 64)
	if duration < 0 || duration > voiceMaxSecs {
		duration = 0
	}

	if err := os.MkdirAll(h.voiceDir, 0o755); err != nil {
		return "", nil, fail(500, "语音存储目录不可用")
	}
	roomPart := sanitizeUID(rid)
	if roomPart == "" {
		roomPart = "0"
	}
	name := "r" + roomPart + "-" + randomHex(8) + "." + ext
	dest := filepath.Join(h.voiceDir, name)
	tmp := filepath.Join(h.voiceDir, "."+name+"."+randomHex(6)+".tmp")
	if err := os.WriteFile(tmp, fileData, 0o644); err != nil {
		return "", nil, fail(500, "语音保存失败")
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return "", nil, fail(500, "语音保存失败")
	}
	_ = os.Chmod(dest, 0o644)
	_ = filename

	host := requestHost(r)
	if host == "" {
		host = "xiaorou.top"
	}
	link := requestScheme(r) + "://" + host + h.publicBase(r) + "/voice/" + name
	return "ok", map[string]any{"url": link, "duration": duration}, nil
}

// readMultipart extracts the "voice" file part and form fields. The body may
// already be cached by the guard middleware, in which case it is re-read from
// memory instead of the (single-use) request body.
func readMultipart(r *http.Request) ([]byte, string, map[string]string, error) {
	fields := map[string]string{}
	ct := r.Header.Get("Content-Type")
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil || !strings.HasPrefix(mt, "multipart/") {
		return nil, "", fields, errors.New("not multipart")
	}
	boundary := params["boundary"]
	if boundary == "" {
		return nil, "", fields, errors.New("missing boundary")
	}
	var reader *multipart.Reader
	if body := httpx.Body(r); len(body) > 0 {
		reader = multipart.NewReader(bytes.NewReader(body), boundary)
	} else if r.Body != nil {
		reader = multipart.NewReader(r.Body, boundary)
	} else {
		return nil, "", fields, errors.New("empty body")
	}
	var data []byte
	filename := ""
	for {
		part, err := reader.NextPart()
		if err != nil {
			break
		}
		name := part.FormName()
		if name == "voice" || name == "file" {
			buf := &bytes.Buffer{}
			if _, err := buf.ReadFrom(part); err == nil {
				data = buf.Bytes()
				filename = part.FileName()
			}
			_ = part.Close()
			continue
		}
		if name != "" {
			buf := &bytes.Buffer{}
			if _, err := buf.ReadFrom(part); err == nil {
				fields[name] = strings.TrimSpace(buf.String())
			}
		}
		_ = part.Close()
	}
	return data, filename, fields, nil
}

// detectVoiceExt sniffs the container like PHP's finfo whitelist.
func detectVoiceExt(b []byte) (string, bool) {
	if len(b) < 8 {
		return "", false
	}
	if bytes.HasPrefix(b, []byte("#!AMR")) {
		return "amr", true
	}
	if bytes.HasPrefix(b, []byte("OggS")) {
		return "ogg", true
	}
	if bytes.Equal(b[4:8], []byte("ftyp")) {
		return "m4a", true
	}
	// ADTS AAC: 12-bit sync word 0xFFF, layer bits 00.
	if b[0] == 0xFF && (b[1]&0xF6) == 0xF0 {
		return "aac", true
	}
	return "", false
}
