package accounts

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

func (h *handler) findUserOr404(w http.ResponseWriter, r *http.Request, username string) *userRow {
	username = strings.ToLower(strings.TrimSpace(username))
	user, err := h.userByUsername(r.Context(), username)
	if err != nil {
		h.failInternal(w, r, err)
		return nil
	}
	if user == nil {
		h.fail(w, r, http.StatusNotFound, "User not found")
		return nil
	}
	return user
}

// ---------------------------------------------------------------------------
// User search
// ---------------------------------------------------------------------------

func (h *handler) handleSearchUsers(w http.ResponseWriter, r *http.Request) {
	keyword := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("keyword")))
	if keyword == "" {
		h.ok(w, r, map[string]any{"items": []any{}})
		return
	}
	keyword = truncRunes(keyword, 32)
	viewer := h.viewerOrNull(r)
	viewerUID := ""
	if viewer != nil {
		viewerUID = viewer.uid
	}
	ctx := r.Context()
	users, err := h.searchUsersByKeyword(ctx, keyword, viewerUID)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	items, err := h.summariesWithStatus(ctx, users, viewerUID)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"items": items})
}

// searchUsersByKeyword 先走能用索引的前缀查询，结果不够再补一次包含查询。
//
// 之前是一条 `username LIKE '%kw%' OR LOWER(nickname) LIKE '%kw%' ORDER BY created_at`：
// LOWER() 让昵称索引失效、前导 % 让用户名索引失效、ORDER BY 再叠一次 filesort，
// 用户每次点搜索都要全表扫。现在：
//   - 用户名/昵称都用前缀命中（username 有唯一索引，nickname 新加普通索引）；
//   - 只有结果太少时才做一次包含扫描兜底；
//   - 排序放到内存里按「精确 > 前缀 > 包含」排，不再让 MySQL 排序。
func (h *handler) searchUsersByKeyword(ctx context.Context, keyword, viewerUID string) ([]*userRow, error) {
	escaped := likeEscape(keyword)
	prefix := escaped + "%"
	seen := make(map[string]bool)
	out := make([]*userRow, 0, 20)

	collect := func(rows *sql.Rows) error {
		defer rows.Close()
		for rows.Next() {
			u, err := scanUser(rows)
			if err != nil {
				return err
			}
			if u.uid == viewerUID || seen[u.uid] {
				continue
			}
			seen[u.uid] = true
			out = append(out, u)
		}
		return rows.Err()
	}

	rows, err := h.db.QueryContext(ctx,
		"SELECT "+userSelectColumns+" FROM users WHERE username LIKE ? LIMIT 40", prefix)
	if err != nil {
		return nil, err
	}
	if err := collect(rows); err != nil {
		return nil, err
	}
	if len(out) < 20 {
		rows, err = h.db.QueryContext(ctx,
			"SELECT "+userSelectColumns+" FROM users WHERE nickname LIKE ? LIMIT 40", prefix)
		if err != nil {
			return nil, err
		}
		if err := collect(rows); err != nil {
			return nil, err
		}
	}
	if len(out) < 10 && utf8.RuneCountInString(keyword) >= 2 {
		contains := "%" + escaped + "%"
		rows, err = h.db.QueryContext(ctx,
			"SELECT "+userSelectColumns+" FROM users WHERE username LIKE ? OR nickname LIKE ? LIMIT 40",
			contains, contains)
		if err != nil {
			return nil, err
		}
		if err := collect(rows); err != nil {
			return nil, err
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := searchUserRank(out[i], keyword), searchUserRank(out[j], keyword)
		if ri != rj {
			return ri < rj
		}
		if len(out[i].username) != len(out[j].username) {
			return len(out[i].username) < len(out[j].username)
		}
		return out[i].username < out[j].username
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out, nil
}

func searchUserRank(u *userRow, keyword string) int {
	username := strings.ToLower(u.username)
	nickname := strings.ToLower(u.nickname)
	switch {
	case username == keyword:
		return 0
	case strings.HasPrefix(username, keyword):
		return 1
	case nickname == keyword:
		return 2
	case strings.HasPrefix(nickname, keyword):
		return 3
	case strings.Contains(username, keyword):
		return 4
	case strings.Contains(nickname, keyword):
		return 5
	}
	return 6
}

// ---------------------------------------------------------------------------
// Friend relations
// ---------------------------------------------------------------------------

func (h *handler) handleFriendRequest(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "username"))
	if target == nil {
		return
	}
	if target.uid == me.uid {
		h.fail(w, r, http.StatusBadRequest, "不能添加自己为好友")
		return
	}
	ctx := r.Context()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	var friends int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM friendships WHERE uid = ? AND friend_uid = ?", me.uid, target.uid).Scan(&friends); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if friends > 0 {
		h.fail(w, r, http.StatusBadRequest, "你们已经是好友了")
		return
	}
	var targetApplied int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM friend_requests WHERE to_uid = ? AND from_uid = ?", me.uid, target.uid).Scan(&targetApplied); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if targetApplied > 0 {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM friend_requests WHERE to_uid = ? AND from_uid = ?", me.uid, target.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT IGNORE INTO friendships (uid, friend_uid, created_at) VALUES (?, ?, UTC_TIMESTAMP(3)), (?, ?, UTC_TIMESTAMP(3))`,
			me.uid, target.uid, target.uid, me.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if err := tx.Commit(); err != nil {
			h.failInternal(w, r, err)
			return
		}
		h.ok(w, r, map[string]any{"friendStatus": "friends", "becameFriends": true})
		return
	}
	var already int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM friend_requests WHERE to_uid = ? AND from_uid = ?", target.uid, me.uid).Scan(&already); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if already == 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO friend_requests (to_uid, from_uid, from_username, from_nickname, from_avatar, ts)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON DUPLICATE KEY UPDATE ts = VALUES(ts)`,
			target.uid, me.uid, me.username, displayNickname(me), me.avatar, unixNow()); err != nil {
			h.failInternal(w, r, err)
			return
		}
		// Keep at most the 100 newest requests per recipient.
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM friend_requests WHERE to_uid = ? AND from_uid NOT IN (
				SELECT from_uid FROM (
					SELECT from_uid FROM friend_requests WHERE to_uid = ? ORDER BY ts DESC, from_uid DESC LIMIT 100
				) keep
			)`, target.uid, target.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"friendStatus": "pending_out"})
}

func (h *handler) handleFriendRequests(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	rows, err := h.db.QueryContext(r.Context(),
		`SELECT from_uid, from_username, from_nickname, from_avatar, ts
		 FROM friend_requests WHERE to_uid = ? ORDER BY ts ASC, from_uid ASC`, me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]any, 0)
	for rows.Next() {
		var fromUID, fromUsername, fromNickname, fromAvatar string
		var ts int64
		if err := rows.Scan(&fromUID, &fromUsername, &fromNickname, &fromAvatar, &ts); err != nil {
			h.failInternal(w, r, err)
			return
		}
		items = append(items, map[string]any{
			"fromUid":      fromUID,
			"fromUsername": fromUsername,
			"fromNickname": fromNickname,
			"fromAvatar":   fromAvatar,
			"ts":           ts,
		})
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"items": items})
}

func (h *handler) handleFriendHandle(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "username"))
	if target == nil {
		return
	}
	accept := boolVal(input["accept"])
	ctx := r.Context()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		"DELETE FROM friend_requests WHERE to_uid = ? AND from_uid = ?", me.uid, target.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		h.fail(w, r, http.StatusNotFound, "申请不存在或已处理")
		return
	}
	if accept {
		if _, err := tx.ExecContext(ctx,
			`INSERT IGNORE INTO friendships (uid, friend_uid, created_at) VALUES (?, ?, UTC_TIMESTAMP(3)), (?, ?, UTC_TIMESTAMP(3))`,
			me.uid, target.uid, target.uid, me.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	status := "none"
	if accept {
		status = "friends"
	}
	h.ok(w, r, map[string]any{"friendStatus": status})
}

func (h *handler) handleFriends(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	rows, err := h.db.QueryContext(r.Context(),
		`SELECT `+userSelectColumnsU+`
		 FROM friendships f JOIN users u ON u.uid = f.friend_uid
		 WHERE f.uid = ? ORDER BY f.created_at ASC, u.uid ASC`, me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]any, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		s := h.userSummary(u)
		s["friendStatus"] = "friends"
		items = append(items, s)
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"items": items})
}

func (h *handler) handleFriendRemove(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "username"))
	if target == nil {
		return
	}
	if _, err := h.db.ExecContext(r.Context(),
		`DELETE FROM friendships WHERE (uid = ? AND friend_uid = ?) OR (uid = ? AND friend_uid = ?)`,
		me.uid, target.uid, target.uid, me.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{})
}

// ---------------------------------------------------------------------------
// Notifications summary
// ---------------------------------------------------------------------------

// handleSocialNotify 是客户端「私信未读 / 好友申请」轮询用的轻量接口：
// 只返回有未读的会话（最多 20 条）与最近的好友申请，不拉历史、不带歌曲 JSON。
func (h *handler) handleSocialNotify(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	ctx := r.Context()
	conversations := make([]any, 0)
	unreadTotal := 0
	rows, err := h.db.QueryContext(ctx,
		`SELECT conv_id, peer_uid, peer_username, peer_nickname, peer_avatar, last_text, last_ts, unread
		 FROM conversations WHERE owner_uid = ? AND unread > 0
		 ORDER BY last_ts DESC, conv_id ASC LIMIT 20`, me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	for rows.Next() {
		var cid, peerUID, peerUsername, peerNickname, peerAvatar, lastText string
		var lastTs int64
		var unread int
		if err := rows.Scan(&cid, &peerUID, &peerUsername, &peerNickname, &peerAvatar, &lastText, &lastTs, &unread); err != nil {
			rows.Close()
			h.failInternal(w, r, err)
			return
		}
		unreadTotal += unread
		conversations = append(conversations, map[string]any{
			"convId":       cid,
			"peerUid":      peerUID,
			"peerUsername": peerUsername,
			"peerNickname": peerNickname,
			"peerAvatar":   peerAvatar,
			"lastText":     lastText,
			"lastTs":       lastTs,
			"unread":       unread,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}

	requests := make([]any, 0)
	rows, err = h.db.QueryContext(ctx,
		`SELECT from_uid, from_username, from_nickname, from_avatar, ts
		 FROM friend_requests WHERE to_uid = ? ORDER BY ts DESC, from_uid DESC LIMIT 20`, me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	for rows.Next() {
		var fromUID, fromUsername, fromNickname, fromAvatar string
		var ts int64
		if err := rows.Scan(&fromUID, &fromUsername, &fromNickname, &fromAvatar, &ts); err != nil {
			rows.Close()
			h.failInternal(w, r, err)
			return
		}
		requests = append(requests, map[string]any{
			"fromUid":      fromUID,
			"fromUsername": fromUsername,
			"fromNickname": fromNickname,
			"fromAvatar":   fromAvatar,
			"ts":           ts,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{
		"unreadTotal":    unreadTotal,
		"conversations":  conversations,
		"friendRequests": requests,
	})
}

// ---------------------------------------------------------------------------
// Private chat
// ---------------------------------------------------------------------------

func convID(a, b string) string {
	pair := []string{a, b}
	sort.Strings(pair)
	return pair[0] + "_" + pair[1]
}

func (h *handler) handleChatConversations(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	rows, err := h.db.QueryContext(r.Context(),
		`SELECT conv_id, peer_uid, peer_username, peer_nickname, peer_avatar, last_text, last_ts, unread
		 FROM conversations WHERE owner_uid = ? ORDER BY last_ts DESC, conv_id ASC`, me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]any, 0)
	for rows.Next() {
		var cid, peerUID, peerUsername, peerNickname, peerAvatar, lastText string
		var lastTs int64
		var unread int
		if err := rows.Scan(&cid, &peerUID, &peerUsername, &peerNickname, &peerAvatar, &lastText, &lastTs, &unread); err != nil {
			h.failInternal(w, r, err)
			return
		}
		items = append(items, map[string]any{
			"convId":       cid,
			"peerUid":      peerUID,
			"peerUsername": peerUsername,
			"peerNickname": peerNickname,
			"peerAvatar":   peerAvatar,
			"lastText":     lastText,
			"lastTs":       lastTs,
			"unread":       unread,
		})
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"items": items})
}

func (h *handler) handleChatSend(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "toUsername"))
	if target == nil {
		return
	}
	text := strings.TrimSpace(str(input, "text"))
	var song map[string]any
	if sm := asMap(input["song"]); sm != nil {
		sid := strings.TrimSpace(str(sm, "id"))
		sname := strings.TrimSpace(str(sm, "name"))
		if sid != "" && sname != "" {
			source := str(sm, "source")
			if source != "qq" && source != "netease" {
				source = "qq"
			}
			song = map[string]any{
				"source":   source,
				"id":       sid,
				"name":     truncRunes(sname, 120),
				"artist":   truncRunes(strings.TrimSpace(str(sm, "artist")), 120),
				"album":    truncRunes(strings.TrimSpace(str(sm, "album")), 120),
				"cover":    strings.TrimSpace(str(sm, "cover")),
				"duration": intValOf(sm, "duration"),
				"link":     strings.TrimSpace(str(sm, "link")),
			}
		}
	}
	kind := "text"
	if str(input, "kind") == "voice" {
		kind = "voice"
	}
	mediaURL := strings.TrimSpace(str(input, "mediaUrl"))
	duration := intValOf(input, "duration")
	isVoice := kind == "voice" && mediaURL != "" && h.isSelfVoiceURL(r, mediaURL)
	if kind == "voice" && !isVoice {
		h.fail(w, r, http.StatusBadRequest, "语音地址无效")
		return
	}
	if duration < 0 || duration > 60 {
		duration = 0
	}
	if text == "" && song == nil && !isVoice {
		h.fail(w, r, http.StatusBadRequest, "消息不能为空")
		return
	}
	if target.uid == me.uid {
		h.fail(w, r, http.StatusBadRequest, "不能给自己发消息")
		return
	}
	ctx := r.Context()
	friends, err := h.areFriends(ctx, me.uid, target.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if !friends {
		h.fail(w, r, http.StatusForbidden, "仅好友之间可以私聊")
		return
	}
	text = truncRunes(text, 500)
	preview := text
	if isVoice {
		preview = "[语音]"
	} else if song != nil {
		preview = "🎵 " + phpString(song["name"])
	}
	cid := convID(me.uid, target.uid)
	ts := unixNow()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	var songArg any
	if song != nil {
		songArg = string(jsonBytes(song))
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO messages (conv_id, from_uid, to_uid, from_name, from_avatar, text, ts, song, kind, media_url, duration)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cid, me.uid, target.uid, displayNickname(me), me.avatar, text, ts, songArg, kind, mediaURL, duration)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	messageID, _ := res.LastInsertId()
	// Keep the last 200 messages of the conversation.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM messages WHERE conv_id = ? AND id NOT IN (
			SELECT id FROM (SELECT id FROM messages WHERE conv_id = ? ORDER BY id DESC LIMIT 200) keep
		)`, cid, cid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	for _, target2 := range []struct {
		owner     *userRow
		peer      *userRow
		increment int
	}{
		{me, target, 0},
		{target, me, 1},
	} {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO conversations (owner_uid, conv_id, peer_uid, peer_username, peer_nickname, peer_avatar, last_text, last_ts, unread)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON DUPLICATE KEY UPDATE peer_uid = VALUES(peer_uid), peer_username = VALUES(peer_username),
				peer_nickname = VALUES(peer_nickname), peer_avatar = VALUES(peer_avatar),
				last_text = VALUES(last_text), last_ts = VALUES(last_ts), unread = unread + ?`,
			target2.owner.uid, cid, target2.peer.uid, target2.peer.username, displayNickname(target2.peer),
			target2.peer.avatar, preview, ts, target2.increment, target2.increment); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"ts": ts, "messageId": messageID})
}

// chatRecallWindow 是私聊可撤回时限，与主流 IM 一致：发出后 2 分钟内。
const chatRecallWindow = 2 * time.Minute

// handleChatRecall 撤回自己发出的某条私聊。撤回后原文、歌曲、语音地址都会被清空，
// 只留一个 recalled 标记，客户端渲染成「你撤回了一条消息」。
func (h *handler) handleChatRecall(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "toUsername"))
	if target == nil {
		return
	}
	messageID := int64(intValOf(input, "messageId"))
	if messageID <= 0 {
		h.fail(w, r, http.StatusBadRequest, "messageId 不合法")
		return
	}
	ctx := r.Context()
	cid := convID(me.uid, target.uid)
	var ts int64
	var recalled int
	err := h.db.QueryRowContext(ctx,
		"SELECT ts, recalled FROM messages WHERE id = ? AND conv_id = ? AND from_uid = ?",
		messageID, cid, me.uid).Scan(&ts, &recalled)
	if errors.Is(err, sql.ErrNoRows) {
		h.fail(w, r, http.StatusNotFound, "消息不存在或已过期")
		return
	}
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if recalled != 0 {
		h.ok(w, r, map[string]any{"recalled": true, "messageId": messageID})
		return
	}
	if time.Since(time.Unix(ts, 0)) > chatRecallWindow {
		h.fail(w, r, http.StatusBadRequest, "超过 2 分钟，无法撤回")
		return
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE messages SET recalled = 1, text = '', song = NULL, kind = 'text', media_url = '', duration = 0
		 WHERE id = ? AND conv_id = ? AND from_uid = ?`,
		messageID, cid, me.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	// 会话列表的「最后一条」如果就是这条，跟着换成本地化的撤回提示。
	for _, row := range []struct {
		owner *userRow
		text  string
	}{
		{me, "你撤回了一条消息"},
		{target, "对方撤回了一条消息"},
	} {
		if _, err := tx.ExecContext(ctx,
			`UPDATE conversations SET last_text = ? WHERE owner_uid = ? AND conv_id = ? AND last_ts <= ?`,
			row.text, row.owner.uid, cid, ts); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"recalled": true, "messageId": messageID})
}

func (h *handler) handleChatHistory(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	rawUsername := r.URL.Query().Get("toUsername")
	if rawUsername == "" {
		rawUsername = str(input, "toUsername")
	}
	target := h.findUserOr404(w, r, rawUsername)
	if target == nil {
		return
	}
	before := int64(0)
	if v := r.URL.Query().Get("before"); v != "" {
		before = int64(parsePageInt(v, 0))
	} else {
		before = int64(intValOf(input, "before"))
	}
	limit := 30
	if v := r.URL.Query().Get("limit"); v != "" {
		limit = parsePageInt(v, 30)
	} else if _, present := input["limit"]; present {
		limit = intValOf(input, "limit")
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 50 {
		limit = 50
	}
	cid := convID(me.uid, target.uid)
	query := `SELECT id, from_uid, to_uid, from_name, from_avatar, text, ts, song, kind, media_url, duration, recalled
		FROM messages WHERE conv_id = ?`
	args := []any{cid}
	if before > 0 {
		query += " AND ts < ?"
		args = append(args, before)
	}
	query += " ORDER BY ts DESC, id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := h.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	var reversed []map[string]any
	for rows.Next() {
		var id int64
		var fromUID, toUID, fromName, fromAvatar, text, kind, mediaURL string
		var ts int64
		var duration, recalled int
		var songRaw []byte
		if err := rows.Scan(&id, &fromUID, &toUID, &fromName, &fromAvatar, &text, &ts, &songRaw, &kind, &mediaURL, &duration, &recalled); err != nil {
			h.failInternal(w, r, err)
			return
		}
		item := map[string]any{
			"id":         id,
			"fromUid":    fromUID,
			"toUid":      toUID,
			"fromName":   fromName,
			"fromAvatar": fromAvatar,
			"text":       text,
			"ts":         ts,
		}
		if recalled != 0 {
			item["recalled"] = true
			item["text"] = ""
		}
		if song := jsonMap(songRaw); song != nil {
			item["song"] = song
		}
		if kind == "voice" && mediaURL != "" {
			item["kind"] = "voice"
			item["mediaUrl"] = mediaURL
			item["duration"] = duration
		}
		reversed = append(reversed, item)
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	items := make([]any, 0, len(reversed))
	for i := len(reversed) - 1; i >= 0; i-- {
		items = append(items, reversed[i])
	}
	peer := h.userSummary(target)
	peer["friendStatus"] = h.friendStatus(r.Context(), me.uid, target.uid)
	h.ok(w, r, map[string]any{"peer": peer, "items": items})
}

func (h *handler) handleChatRead(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "toUsername"))
	if target == nil {
		return
	}
	if _, err := h.db.ExecContext(r.Context(),
		"UPDATE conversations SET unread = 0 WHERE owner_uid = ? AND conv_id = ?",
		me.uid, convID(me.uid, target.uid)); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{})
}

// ---------------------------------------------------------------------------
// Voice upload
// ---------------------------------------------------------------------------

func voiceExtFor(data []byte, filename string) string {
	if len(data) >= 5 && string(data[:5]) == "#!AMR" {
		return "amr"
	}
	if len(data) >= 4 && string(data[:4]) == "OggS" {
		if strings.EqualFold(strings.TrimPrefix(fileExt(filename), "."), "opus") {
			return "opus"
		}
		return "ogg"
	}
	if len(data) >= 8 && string(data[4:8]) == "ftyp" {
		return "m4a"
	}
	if len(data) >= 2 && data[0] == 0xFF && (data[1]&0xF6) == 0xF0 {
		return "aac"
	}
	switch http.DetectContentType(data) {
	case "audio/amr", "audio/3gpp":
		return "amr"
	case "audio/aac", "audio/x-aac":
		return "aac"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "m4a"
	case "audio/ogg", "application/ogg":
		return "ogg"
	case "audio/opus":
		return "opus"
	}
	mime := http.DetectContentType(data)
	if mime == "application/octet-stream" || mime == "text/plain" {
		switch strings.ToLower(strings.TrimPrefix(fileExt(filename), ".")) {
		case "amr":
			return "amr"
		case "aac":
			return "aac"
		case "m4a":
			return "m4a"
		case "ogg":
			return "ogg"
		case "opus":
			return "opus"
		}
	}
	return ""
}

func (h *handler) handleVoiceUpload(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	const voiceMax = 1 << 20
	if err := r.ParseMultipartForm(voiceMax + (1 << 20)); err != nil {
		h.fail(w, r, http.StatusBadRequest, "未收到语音文件")
		return
	}
	file, header, err := r.FormFile("voice")
	if err != nil {
		h.fail(w, r, http.StatusBadRequest, "未收到语音文件")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, voiceMax+1))
	if err != nil {
		h.fail(w, r, http.StatusBadRequest, "未收到语音文件")
		return
	}
	if len(data) < 1 || len(data) > voiceMax {
		h.fail(w, r, http.StatusBadRequest, "语音文件需小于 1MB")
		return
	}
	duration := 0
	if v := r.FormValue("duration"); v != "" {
		duration = parsePageInt(v, 0)
	} else if v := r.URL.Query().Get("duration"); v != "" {
		duration = parsePageInt(v, 0)
	}
	if duration < 0 || duration > 60 {
		duration = 0
	}
	ext := voiceExtFor(data, header.Filename)
	if ext == "" {
		h.fail(w, r, http.StatusBadRequest, "语音格式不支持（仅 AMR / AAC / OGG）")
		return
	}
	name := "pm-" + randomHex(8) + "." + ext
	if err := h.writeFileAtomic(h.voiceDir(), name, data); err != nil {
		h.fail(w, r, http.StatusInternalServerError, "语音保存失败")
		return
	}
	url := h.mediaBase(r) + h.accountBasePath(r) + "/voice/" + name
	h.ok(w, r, map[string]any{"url": url, "duration": duration})
}

// ---------------------------------------------------------------------------
// Room invitations
// ---------------------------------------------------------------------------

func (h *handler) handleRoomInvite(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "username"))
	if target == nil {
		return
	}
	roomID := truncRunes(strings.TrimSpace(str(input, "roomId")), 128)
	roomName := truncRunes(strings.TrimSpace(str(input, "roomName")), 40)
	ctx := r.Context()
	friends, err := h.areFriends(ctx, me.uid, target.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if !friends {
		h.fail(w, r, http.StatusForbidden, "仅好友之间可以邀请")
		return
	}
	if roomID == "" {
		h.fail(w, r, http.StatusBadRequest, "房间号不能为空")
		return
	}
	if _, err := h.db.ExecContext(ctx,
		`INSERT INTO room_invites (id, to_uid, from_uid, from_username, from_nickname, from_avatar, room_id, room_name, ts, status)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending')`,
		randomHex(8), target.uid, me.uid, me.username, displayNickname(me), me.avatar, roomID, roomName, unixNow()); err != nil {
		h.failInternal(w, r, err)
		return
	}
	// Keep the newest 50 invitations per recipient.
	if _, err := h.db.ExecContext(ctx,
		`DELETE FROM room_invites WHERE to_uid = ? AND id NOT IN (
			SELECT id FROM (SELECT id FROM room_invites WHERE to_uid = ? ORDER BY ts DESC, id DESC LIMIT 50) keep
		)`, target.uid, target.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{})
}

func (h *handler) handleRoomInvitations(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	rows, err := h.db.QueryContext(r.Context(),
		`SELECT id, from_uid, from_username, from_nickname, from_avatar, room_id, room_name, ts, status
		 FROM room_invites WHERE to_uid = ? ORDER BY ts DESC, id DESC`, me.uid)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]any, 0)
	for rows.Next() {
		var id, fromUID, fromUsername, fromNickname, fromAvatar, roomID, roomName, status string
		var ts int64
		if err := rows.Scan(&id, &fromUID, &fromUsername, &fromNickname, &fromAvatar, &roomID, &roomName, &ts, &status); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if status == "" {
			status = "pending"
		}
		items = append(items, map[string]any{
			"id":           id,
			"fromUid":      fromUID,
			"fromUsername": fromUsername,
			"fromNickname": fromNickname,
			"fromAvatar":   fromAvatar,
			"roomId":       roomID,
			"roomName":     roomName,
			"ts":           ts,
			"status":       status,
		})
	}
	if err := rows.Err(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"items": items})
}

func (h *handler) handleRoomInviteHandle(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	inviteID := strings.TrimSpace(str(input, "inviteId"))
	action := str(input, "action")
	if action == "" {
		action = "accept"
	}
	if inviteID == "" {
		h.fail(w, r, http.StatusBadRequest, "邀请 ID 不能为空")
		return
	}
	var existing int
	if err := h.db.QueryRowContext(r.Context(),
		"SELECT COUNT(*) FROM room_invites WHERE id = ? AND to_uid = ?", inviteID, me.uid).Scan(&existing); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if existing == 0 {
		h.fail(w, r, http.StatusNotFound, "邀请不存在或已处理")
		return
	}
	status := "accepted"
	if action == "expire" {
		status = "expired"
	}
	if _, err := h.db.ExecContext(r.Context(),
		"UPDATE room_invites SET status = ? WHERE id = ? AND to_uid = ?", status, inviteID, me.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{})
}

func (h *handler) handleRoomInviteClear(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	inviteID := strings.TrimSpace(str(input, "inviteId"))
	var res sql.Result
	var err error
	if inviteID != "" {
		res, err = h.db.ExecContext(r.Context(),
			"DELETE FROM room_invites WHERE id = ? AND to_uid = ? AND status IN ('accepted','expired')", inviteID, me.uid)
	} else {
		res, err = h.db.ExecContext(r.Context(),
			"DELETE FROM room_invites WHERE to_uid = ? AND status IN ('accepted','expired')", me.uid)
	}
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	removed, _ := res.RowsAffected()
	h.ok(w, r, map[string]any{"removed": removed})
}

// ---------------------------------------------------------------------------
// Profile likes / visits
// ---------------------------------------------------------------------------

func (h *handler) handleLike(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "username"))
	if target == nil {
		return
	}
	if target.uid == me.uid {
		h.fail(w, r, http.StatusBadRequest, "不能给自己的主页点赞")
		return
	}
	ctx := r.Context()
	var existing int
	if err := h.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM likes WHERE target_uid = ? AND liker_uid = ?", target.uid, me.uid).Scan(&existing); err != nil {
		h.failInternal(w, r, err)
		return
	}
	liked := existing == 0
	if liked {
		if _, err := h.db.ExecContext(ctx,
			"INSERT IGNORE INTO likes (target_uid, liker_uid, created_at) VALUES (?, ?, UTC_TIMESTAMP(3))",
			target.uid, me.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
	} else {
		if _, err := h.db.ExecContext(ctx,
			"DELETE FROM likes WHERE target_uid = ? AND liker_uid = ?", target.uid, me.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
	}
	var count int
	if err := h.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM likes WHERE target_uid = ?", target.uid).Scan(&count); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"liked": liked, "likes": count})
}

func (h *handler) handleVisit(w http.ResponseWriter, r *http.Request) {
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	target := h.findUserOr404(w, r, str(input, "username"))
	if target == nil {
		return
	}
	viewer := h.viewerOrNull(r)
	ctx := r.Context()
	if viewer != nil && viewer.uid == target.uid {
		count, err := h.countQuery(ctx, "SELECT COUNT(*) FROM visits WHERE uid = ?", target.uid)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		if !target.showVisitors {
			count = 0
		}
		h.ok(w, r, map[string]any{"visits": count})
		return
	}
	// 关掉访客记录的人，访问别人主页不留痕迹（0.7.81）
	if viewer != nil && !viewer.showVisitors {
		count, err := h.countQuery(ctx, "SELECT COUNT(*) FROM visits WHERE uid = ?", target.uid)
		if err != nil {
			h.failInternal(w, r, err)
			return
		}
		h.ok(w, r, map[string]any{"visits": count, "recorded": false})
		return
	}
	visitorID := "anonymous"
	visitorName := "游客"
	visitorAvatar := ""
	if viewer != nil {
		visitorID = viewer.uid
		visitorName = displayNickname(viewer)
		visitorAvatar = viewer.avatar
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM visits WHERE uid = ? AND visitor_id = ?", target.uid, visitorID); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO visits (uid, visitor_id, visitor_name, visitor_avatar, time, updated_at)
		 VALUES (?, ?, ?, ?, ?, UTC_TIMESTAMP(3))`,
		target.uid, visitorID, visitorName, visitorAvatar, nowISO()); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM visits WHERE uid = ? AND visitor_id NOT IN (
			SELECT visitor_id FROM (SELECT visitor_id FROM visits WHERE uid = ? ORDER BY updated_at DESC, visitor_id DESC LIMIT 50) keep
		)`, target.uid, target.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM visits WHERE uid = ?", target.uid).Scan(&count); err != nil {
		h.failInternal(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"visits": count})
}

