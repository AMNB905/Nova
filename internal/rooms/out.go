package rooms

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

// roomPublicOut mirrors room_public_out_db(): the full room snapshot returned by
// status/join/create/update/... handlers.
func (h *handler) roomPublicOut(ctx context.Context, q querier, r *http.Request, room *roomRow) (map[string]any, error) {
	now := time.Now().Unix()
	flags := h.schema()

	members := make([]map[string]any, 0, 8)
	rows, err := q.QueryContext(ctx,
		"SELECT uid,name,avatar,username,bio,is_account,can_order,order_request,last_seen,listen_seconds,listen_count "+
			"FROM listen_room_members WHERE room_id=? ORDER BY join_order", room.id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var (
			uid, name             string
			avatar, username, bio sql.NullString
			isAccount, canOrder   int64
			orderRequest          int64
			lastSeen, listenSecs  int64
			listenCount           int64
		)
		if err := rows.Scan(&uid, &name, &avatar, &username, &bio, &isAccount, &canOrder, &orderRequest,
			&lastSeen, &listenSecs, &listenCount); err != nil {
			_ = rows.Close()
			return nil, err
		}
		members = append(members, map[string]any{
			"uid":            uid,
			"name":           name,
			"avatar":         roomMediaURL(r, avatar.String),
			"username":       username.String,
			"bio":            bio.String,
			"is_account":     isAccount == 1,
			"is_owner":       uid == room.owner,
			"online":         now-lastSeen < 30,
			"last_seen":      lastSeen,
			"listen_seconds": listenSecs,
			"listen_count":   listenCount,
			"can_order":      uid == room.owner || isAccount == 1 || canOrder == 1,
			"order_request":  orderRequest,
			"is_web_guest":   strings.HasPrefix(uid, "web"),
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	queue := make([]map[string]any, 0, 8)
	qrows, err := q.QueryContext(ctx,
		"SELECT song_id,name,artist,album,cover,duration,source,added_by FROM listen_room_queue "+
			"WHERE room_id=? ORDER BY sort_order,queue_id", room.id)
	if err != nil {
		return nil, err
	}
	for qrows.Next() {
		var (
			songID, name, artist, album string
			cover                       sql.NullString
			duration                    int64
			source, addedBy             string
		)
		if err := qrows.Scan(&songID, &name, &artist, &album, &cover, &duration, &source, &addedBy); err != nil {
			_ = qrows.Close()
			return nil, err
		}
		queue = append(queue, map[string]any{
			"id":       songID,
			"name":     name,
			"artist":   artist,
			"album":    album,
			"cover":    cover.String,
			"duration": duration,
			"source":   source,
			"added_by": addedBy,
		})
	}
	if err := qrows.Err(); err != nil {
		_ = qrows.Close()
		return nil, err
	}
	_ = qrows.Close()

	chatCols := "uid,name,text,created_at"
	if flags.voiceCols {
		chatCols = "uid,name,text,created_at,kind,media_url,media_duration"
	}
	type chatRow struct {
		uid, name, text string
		createdAt       int64
		kind            string
		mediaURL        string
		mediaDuration   int64
	}
	var chatRows []chatRow
	crows, err := q.QueryContext(ctx,
		"SELECT "+chatCols+" FROM listen_room_chat WHERE room_id=? ORDER BY message_id DESC LIMIT ?",
		room.id, maxChatRows)
	if err != nil {
		return nil, err
	}
	for crows.Next() {
		var c chatRow
		if flags.voiceCols {
			if err := crows.Scan(&c.uid, &c.name, &c.text, &c.createdAt, &c.kind, &c.mediaURL, &c.mediaDuration); err != nil {
				_ = crows.Close()
				return nil, err
			}
		} else {
			if err := crows.Scan(&c.uid, &c.name, &c.text, &c.createdAt); err != nil {
				_ = crows.Close()
				return nil, err
			}
			c.kind = "text"
		}
		chatRows = append(chatRows, c)
	}
	if err := crows.Err(); err != nil {
		_ = crows.Close()
		return nil, err
	}
	_ = crows.Close()

	chat := make([]map[string]any, 0, len(chatRows))
	for i := len(chatRows) - 1; i >= 0; i-- {
		c := chatRows[i]
		kind := "text"
		mediaURL := ""
		mediaDuration := int64(0)
		if flags.voiceCols {
			if c.kind == "voice" {
				kind = "voice"
			}
			mediaURL = roomMediaURL(r, c.mediaURL)
			mediaDuration = c.mediaDuration
		}
		chat = append(chat, map[string]any{
			"uid":       c.uid,
			"name":      c.name,
			"text":      c.text,
			"ts":        c.createdAt,
			"kind":      kind,
			"media_url": mediaURL,
			"duration":  mediaDuration,
		})
	}

	rank := make([]map[string]any, 0, 4)
	lrows, err := q.QueryContext(ctx,
		"SELECT source,song_id,title,play_count FROM listen_room_play_log WHERE room_id=? ORDER BY play_count DESC LIMIT 20",
		room.id)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var source, songID, title string
		var playCount int64
		if err := lrows.Scan(&source, &songID, &title, &playCount); err != nil {
			_ = lrows.Close()
			return nil, err
		}
		if title == "" {
			title = "#" + songID
		}
		rank = append(rank, map[string]any{
			"source":     source,
			"id":         songID,
			"title":      title,
			"play_count": playCount,
		})
	}
	if err := lrows.Err(); err != nil {
		_ = lrows.Close()
		return nil, err
	}
	_ = lrows.Close()

	var song any
	if room.songID.Valid {
		song = map[string]any{
			"id":       room.songID.String,
			"name":     room.songName.String,
			"artist":   room.songArtist.String,
			"album":    room.songAlbum.String,
			"cover":    room.songCover.String,
			"duration": room.songDuration,
			"source":   normalizeSource(room.songSource.String),
			"added_by": "",
		}
	}

	stateAt := room.stateAt
	if stateAt <= 0 {
		stateAt = room.updatedAt * 1000
	}

	return map[string]any{
		"room_id":     room.id,
		"owner":       room.owner,
		"members":     members,
		"song":        song,
		"position":    room.positionMS,
		"position_at": stateAt,
		"playing":     room.playing,
		"server_time": time.Now().UnixMilli(),
		"queue":       queue,
		"updated_at":  room.updatedAt,
		"web_enabled": room.webEnabled,
		"stats": map[string]any{
			"total_duration":      room.totalDuration,
			"total_duration_text": fmtSeconds(room.totalDuration),
			"total_count":         room.totalCount,
			"rank":                rank,
		},
		"chat": chat,
	}, nil
}

// chatOnly returns just the chat list (chat_history action).
func (h *handler) chatOnly(ctx context.Context, q querier, r *http.Request, room *roomRow) ([]map[string]any, error) {
	out, err := h.roomPublicOut(ctx, q, r, room)
	if err != nil {
		return nil, err
	}
	if chat, ok := out["chat"].([]map[string]any); ok {
		return chat, nil
	}
	return []map[string]any{}, nil
}
