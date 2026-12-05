package accounts

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 一起听（Listen Together）房间服务，移植自旧 Node 服务 listen.js。
//
// 设计取向保持一致：轮询式轻同步（App 每 5 秒拉 listen-state），进度以
// 「服务端时间戳 + 位置」为锚点外推；不做 WebSocket。
//
// 约束：
//   - 每个用户同时只在一个房间（create/join 自动退出旧房）；
//   - 房间 6 小时无人更新回收；房主离开移交下一位成员；
//   - 邀请 1 小时过期，接受/拒绝/过期都清掉；
//   - 队列最多 200 首，房间最多 20 人，房内聊天保留 120 条（对外最近 60 条）。

const (
	listenRoomTTLMs   = int64(6 * 3600 * 1000)
	listenInviteTTLMs = int64(3600 * 1000)
	listenMaxMembers  = 20
	listenMaxQueue    = 200
	listenChatKeep    = 120
	listenChatShow    = 60
)

// listenSong 是队列里的一首歌，字段名与客户端一致。
type listenSong struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int    `json:"duration"`
	Cover    string `json:"cover"`
	Source   string `json:"source"`
}

func (s listenSong) key() string { return s.ID + "|" + s.Source }

type listenChatMsg struct {
	ID     string `json:"id"`
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
	Text   string `json:"text"`
	TS     int64  `json:"ts"`
}

type listenRoom struct {
	Code        string          `json:"code"`
	Name        string          `json:"name"`
	HostUID     string          `json:"hostUid"`
	CreatedAt   string          `json:"createdAt"`
	UpdatedAt   string          `json:"updatedAt"`
	Revision    int             `json:"revision"`
	Members     []string        `json:"members"`
	Queue       []listenSong    `json:"queue"`
	QueueIndex  int             `json:"queueIndex"`
	PositionMs  int64           `json:"positionMs"`
	Playing     bool            `json:"playing"`
	PushedAtMs  int64           `json:"pushedAtMs"`
	ForceFollow bool            `json:"forceFollow"`
	Chat        []listenChatMsg `json:"chat"`
	ChatSeq     int             `json:"chatSeq"`
}

type listenInvite struct {
	ID          string `json:"id"`
	Code        string `json:"code"`
	RoomName    string `json:"roomName"`
	FromUID     string `json:"fromUid"`
	FromName    string `json:"fromName"`
	ToUID       string `json:"toUid"`
	CreatedAtMs int64  `json:"createdAtMs"`
}

type listenStore struct {
	Rooms   map[string]*listenRoom   `json:"rooms"`
	Invites map[string]*listenInvite `json:"invites"`
}

func (h *handler) listenFile() string {
	dir := filepath.Join(h.dataDir, "accounts")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, "listen.json")
}

func (h *handler) readListenStore() *listenStore {
	store := &listenStore{Rooms: map[string]*listenRoom{}, Invites: map[string]*listenInvite{}}
	raw, err := os.ReadFile(h.listenFile())
	if err == nil && len(raw) > 0 {
		var loaded listenStore
		if json.Unmarshal(raw, &loaded) == nil {
			if loaded.Rooms != nil {
				store.Rooms = loaded.Rooms
			}
			if loaded.Invites != nil {
				store.Invites = loaded.Invites
			}
		}
	}
	return store
}

func (h *handler) writeListenStore(store *listenStore) error {
	raw, err := json.Marshal(store)
	if err != nil {
		return err
	}
	tmp := h.listenFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, h.listenFile())
}

// pruneListen 清掉过期房间/邀请，返回是否有改动。
func pruneListen(store *listenStore) bool {
	now := time.Now()
	changed := false
	for code, room := range store.Rooms {
		at, err := time.Parse(time.RFC3339, room.UpdatedAt)
		if err != nil || now.Sub(at).Milliseconds() > listenRoomTTLMs {
			delete(store.Rooms, code)
			changed = true
		}
	}
	for id, invite := range store.Invites {
		if invite.CreatedAtMs <= 0 || now.UnixMilli()-invite.CreatedAtMs > listenInviteTTLMs {
			delete(store.Invites, id)
			changed = true
		}
	}
	return changed
}

func parseListenSong(v any) *listenSong {
	m := asMap(v)
	if m == nil {
		return nil
	}
	id := strings.TrimSpace(str(m, "id"))
	if id == "" {
		return nil
	}
	source := str(m, "source")
	if source == "" {
		source = "qq"
	}
	return &listenSong{
		ID:       id,
		Name:     str(m, "name"),
		Artist:   str(m, "artist"),
		Album:    str(m, "album"),
		Duration: intValOf(m, "duration"),
		Cover:    str(m, "cover"),
		Source:   source,
	}
}

func (r *listenRoom) currentSong() *listenSong {
	if len(r.Queue) > 0 {
		idx := r.QueueIndex
		if idx < 0 {
			idx = 0
		}
		if idx >= len(r.Queue) {
			idx = len(r.Queue) - 1
		}
		song := r.Queue[idx]
		return &song
	}
	return nil
}

func (r *listenRoom) hasMember(uid string) bool {
	for _, m := range r.Members {
		if m == uid {
			return true
		}
	}
	return false
}

func (r *listenRoom) touch() {
	r.UpdatedAt = listenNowISO()
	r.Revision++
}

func listenNowISO() string {
	return time.Now().Format("2006-01-02T15:04:05-07:00")
}

func (s *listenStore) roomOfUser(uid string) *listenRoom {
	for _, room := range s.Rooms {
		if room.hasMember(uid) {
			return room
		}
	}
	return nil
}

// leaveAllRooms 退出所有房间；房主离开时移交给下一位成员。
func leaveAllRooms(store *listenStore, uid string) {
	for code, room := range store.Rooms {
		if !room.hasMember(uid) {
			continue
		}
		kept := make([]string, 0, len(room.Members))
		for _, m := range room.Members {
			if m != uid {
				kept = append(kept, m)
			}
		}
		room.Members = kept
		if len(room.Members) == 0 {
			delete(store.Rooms, code)
			continue
		}
		if room.HostUID == uid {
			room.HostUID = room.Members[0]
		}
		room.touch()
	}
}

func newListenCode(store *listenStore) string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	for attempt := 0; attempt < 40; attempt++ {
		b := make([]byte, 6)
		if _, err := rand.Read(b); err != nil {
			break
		}
		var sb strings.Builder
		for i := 0; i < 6; i++ {
			sb.WriteByte(alphabet[int(b[i])%len(alphabet)])
		}
		code := sb.String()
		if store.Rooms[code] == nil {
			return code
		}
	}
	now := time.Now()
	return now.Format("150405")
}

// roomView 组装返回给客户端的房间结构（成员资料实时从 users 表取）。
func (h *handler) roomView(ctx context.Context, room *listenRoom) map[string]any {
	members := make([]any, 0, len(room.Members))
	for _, uid := range room.Members {
		u, err := h.userByID(ctx, uid)
		if err != nil || u == nil {
			continue
		}
		members = append(members, h.userSummary(u))
	}
	hostName := ""
	if host, err := h.userByID(ctx, room.HostUID); err == nil && host != nil {
		hostName = displayNickname(host)
	}
	queue := room.Queue
	if queue == nil {
		queue = []listenSong{}
	}
	queueIndex := room.QueueIndex
	if queueIndex < 0 {
		queueIndex = 0
	}
	if queueIndex > len(queue)-1 {
		queueIndex = len(queue) - 1
	}
	if queueIndex < 0 {
		queueIndex = 0
	}
	chat := room.Chat
	if chat == nil {
		chat = []listenChatMsg{}
	}
	if len(chat) > listenChatShow {
		chat = chat[len(chat)-listenChatShow:]
	}
	var song any
	if cur := room.currentSong(); cur != nil {
		song = cur
	}
	return map[string]any{
		"code":        room.Code,
		"name":        room.Name,
		"hostUid":     room.HostUID,
		"hostName":    hostName,
		"createdAt":   room.CreatedAt,
		"updatedAt":   room.UpdatedAt,
		"revision":    room.Revision,
		"members":     members,
		"memberCount": len(members),
		"song":        song,
		"queue":       queue,
		"queueIndex":  queueIndex,
		"positionMs":  room.PositionMs,
		"playing":     room.Playing,
		"forceFollow": room.ForceFollow,
		"pushedAtMs":  room.PushedAtMs,
		"chat":        chat,
		"chatSeq":     room.ChatSeq,
	}
}

func myListenInvites(store *listenStore, uid string) []map[string]any {
	now := time.Now().UnixMilli()
	out := make([]map[string]any, 0)
	for _, invite := range store.Invites {
		if invite.ToUID != uid || now-invite.CreatedAtMs > listenInviteTTLMs {
			continue
		}
		out = append(out, map[string]any{
			"id":          invite.ID,
			"code":        invite.Code,
			"roomName":    invite.RoomName,
			"fromUid":     invite.FromUID,
			"fromName":    invite.FromName,
			"createdAtMs": invite.CreatedAtMs,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return intVal(out[i]["createdAtMs"]) > intVal(out[j]["createdAtMs"])
	})
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

func listenRoomCode(input map[string]any) string {
	return strings.ToUpper(strings.TrimSpace(str(input, "code")))
}

// roomForMember 返回房间；房间不存在 / 不是成员时直接写错误响应并返回 nil。
func (h *handler) roomForMember(w http.ResponseWriter, r *http.Request, store *listenStore, code string, me *userRow, requireMember bool) *listenRoom {
	room := store.Rooms[code]
	if room == nil {
		h.fail(w, r, http.StatusNotFound, "房间不存在或已结束")
		return nil
	}
	if requireMember && !room.hasMember(me.uid) {
		h.fail(w, r, http.StatusForbidden, "不在这个房间里")
		return nil
	}
	return room
}

func (h *handler) listenCreate(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	leaveAllRooms(store, me.uid)
	code := newListenCode(store)

	queue := make([]listenSong, 0, 4)
	for _, item := range asSlice(input["queue"]) {
		if song := parseListenSong(item); song != nil && len(queue) < listenMaxQueue {
			queue = append(queue, *song)
		}
	}
	if len(queue) == 0 {
		if song := parseListenSong(input["song"]); song != nil {
			queue = append(queue, *song)
		}
	}
	name := truncRunes(strings.TrimSpace(str(input, "name")), 24)
	if name == "" {
		name = displayNickname(me) + "的房间"
	}
	now := listenNowISO()
	room := &listenRoom{
		Code:        code,
		Name:        name,
		HostUID:     me.uid,
		CreatedAt:   now,
		UpdatedAt:   now,
		Revision:    1,
		Members:     []string{me.uid},
		Queue:       queue,
		QueueIndex:  0,
		ForceFollow: boolVal(input["forceFollow"]),
	}
	store.Rooms[code] = room
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenJoin(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	code := listenRoomCode(input)
	room := store.Rooms[code]
	if room == nil {
		h.fail(w, r, http.StatusNotFound, "房间不存在或已结束")
		return
	}
	if !room.hasMember(me.uid) {
		if len(room.Members) >= listenMaxMembers {
			h.fail(w, r, http.StatusBadRequest, "房间人数已满")
			return
		}
		leaveAllRooms(store, me.uid)
		room = store.Rooms[code]
		if room == nil {
			h.fail(w, r, http.StatusNotFound, "房间不存在或已结束")
			return
		}
		room.Members = append(room.Members, me.uid)
		room.touch()
	}
	room.UpdatedAt = listenNowISO()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenLeave(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	if _, ok := h.readBody(w, r); !ok {
		return
	}
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	leaveAllRooms(store, me.uid)
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "left": true})
}

func (h *handler) listenState(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))
	mine := store.roomOfUser(me.uid)
	var mineView any
	if mine != nil {
		mineView = h.roomView(ctx, mine)
	}
	if code == "" {
		_ = h.writeListenStore(store)
		h.out(w, r, http.StatusOK, map[string]any{
			"code": 0, "room": mineView, "mine": mineView, "invites": myListenInvites(store, me.uid),
		})
		return
	}
	room := store.Rooms[code]
	if room == nil {
		_ = h.writeListenStore(store)
		h.out(w, r, http.StatusOK, map[string]any{
			"code": 0, "room": nil, "mine": mineView, "invites": myListenInvites(store, me.uid),
		})
		return
	}
	// 拉状态即活跃信号：只刷房间心跳，成员表由 join/leave 维护。
	room.UpdatedAt = listenNowISO()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	view := h.roomView(ctx, room)
	h.out(w, r, http.StatusOK, map[string]any{
		"code": 0, "room": view, "mine": view, "invites": myListenInvites(store, me.uid),
	})
}

func (h *handler) listenChat(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	text := strings.TrimSpace(str(input, "text"))
	if text == "" {
		h.fail(w, r, http.StatusBadRequest, "消息不能为空")
		return
	}
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, true)
	if room == nil {
		return
	}
	entry := listenChatMsg{
		ID:     randomHex(6),
		UID:    me.uid,
		Name:   displayNickname(me),
		Avatar: me.avatar,
		Text:   truncRunes(text, 200),
		TS:     time.Now().Unix(),
	}
	room.Chat = append(room.Chat, entry)
	if len(room.Chat) > listenChatKeep {
		room.Chat = room.Chat[len(room.Chat)-listenChatKeep:]
	}
	room.ChatSeq++
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "message": entry, "chatSeq": room.ChatSeq})
}

func (h *handler) listenPush(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, true)
	if room == nil {
		return
	}
	_, hasPosition := input["positionMs"]
	positionMs := int64(intVal(input["positionMs"]))
	if positionMs < 0 {
		positionMs = 0
	}
	if song := parseListenSong(input["song"]); song != nil {
		if len(room.Queue) == 0 {
			room.Queue = []listenSong{*song}
			room.QueueIndex = 0
			room.PositionMs = positionMs
		} else {
			idx := -1
			for i := range room.Queue {
				if room.Queue[i].key() == song.key() {
					idx = i
					break
				}
			}
			switch {
			case idx >= 0 && idx != room.QueueIndex:
				// 换到队列里另一首 → 重置进度
				room.QueueIndex = idx
				room.PositionMs = positionMs
			case idx >= 0 && hasPosition:
				room.PositionMs = positionMs
			case idx >= 0:
				// 同一首歌且没带进度：只当作心跳
			default:
				room.Queue = append(room.Queue, *song)
				room.QueueIndex = len(room.Queue) - 1
				room.PositionMs = positionMs
			}
		}
	} else if hasPosition {
		room.PositionMs = positionMs
	}
	if playing, ok := input["playing"]; ok {
		room.Playing = boolVal(playing)
	}
	room.PushedAtMs = time.Now().UnixMilli()
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenAddSong(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, true)
	if room == nil {
		return
	}
	song := parseListenSong(input["song"])
	if song == nil {
		h.fail(w, r, http.StatusBadRequest, "歌曲信息缺失")
		return
	}
	added := false
	exists := false
	for i := range room.Queue {
		if room.Queue[i].key() == song.key() {
			exists = true
			break
		}
	}
	if !exists {
		if len(room.Queue) >= listenMaxQueue {
			h.fail(w, r, http.StatusBadRequest, "队列已满")
			return
		}
		room.Queue = append(room.Queue, *song)
		if len(room.Queue) == 1 {
			room.QueueIndex = 0
		}
		added = true
	}
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room), "added": added})
}

func (h *handler) listenRemoveSong(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, true)
	if room == nil {
		return
	}
	rawIndex, hasIndex := input["index"]
	index := intVal(rawIndex)
	if !hasIndex || index < 0 || index >= len(room.Queue) {
		h.fail(w, r, http.StatusBadRequest, "index 不合法")
		return
	}
	room.Queue = append(room.Queue[:index], room.Queue[index+1:]...)
	switch {
	case len(room.Queue) == 0:
		room.QueueIndex = 0
	case index < room.QueueIndex:
		room.QueueIndex--
	default:
		if room.QueueIndex > len(room.Queue)-1 {
			room.QueueIndex = len(room.Queue) - 1
		}
	}
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenReorder(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, true)
	if room == nil {
		return
	}
	keys := asStringSlice(input["songIds"])
	if len(keys) != len(room.Queue) {
		h.fail(w, r, http.StatusBadRequest, "songIds 与队列不一致")
		return
	}
	byKey := make(map[string]listenSong, len(room.Queue))
	for _, song := range room.Queue {
		byKey[song.key()] = song
	}
	reordered := make([]listenSong, 0, len(keys))
	for _, key := range keys {
		song, found := byKey[key]
		if !found {
			h.fail(w, r, http.StatusBadRequest, "songIds 与队列不一致")
			return
		}
		reordered = append(reordered, song)
	}
	current := room.currentSong()
	room.Queue = reordered
	room.QueueIndex = 0
	if current != nil {
		for i := range reordered {
			if reordered[i].key() == current.key() {
				room.QueueIndex = i
				break
			}
		}
	}
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenSkip(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, true)
	if room == nil {
		return
	}
	rawIndex, hasIndex := input["index"]
	index := intVal(rawIndex)
	if !hasIndex || index < 0 || index >= len(room.Queue) {
		h.fail(w, r, http.StatusBadRequest, "index 不合法")
		return
	}
	room.QueueIndex = index
	room.PositionMs = 0
	room.Playing = true
	room.PushedAtMs = time.Now().UnixMilli()
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenForceFollow(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	room := h.roomForMember(w, r, store, listenRoomCode(input), me, false)
	if room == nil {
		return
	}
	if room.HostUID != me.uid {
		h.fail(w, r, http.StatusForbidden, "只有房主能改强制跟听")
		return
	}
	room.ForceFollow = boolVal(input["force"])
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

func (h *handler) listenInvite(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	code := listenRoomCode(input)
	room := h.roomForMember(w, r, store, code, me, true)
	if room == nil {
		return
	}
	target, err := h.userByUsername(ctx, strings.TrimSpace(str(input, "username")))
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if target == nil {
		h.fail(w, r, http.StatusNotFound, "用户不存在")
		return
	}
	if room.hasMember(target.uid) {
		h.fail(w, r, http.StatusBadRequest, "已经在房间里了")
		return
	}
	for id, invite := range store.Invites {
		if invite.ToUID == target.uid && invite.Code == code {
			delete(store.Invites, id)
		}
	}
	inviteID := randomHex(6)
	store.Invites[inviteID] = &listenInvite{
		ID:          inviteID,
		Code:        code,
		RoomName:    room.Name,
		FromUID:     me.uid,
		FromName:    displayNickname(me),
		ToUID:       target.uid,
		CreatedAtMs: time.Now().UnixMilli(),
	}
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "invited": true, "inviteId": inviteID})
}

func (h *handler) listenInviteHandle(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	pruneListen(store)
	inviteID := str(input, "inviteId")
	invite := store.Invites[inviteID]
	if invite == nil || invite.ToUID != me.uid {
		h.fail(w, r, http.StatusNotFound, "邀请不存在或已过期")
		return
	}
	delete(store.Invites, inviteID)
	var roomView any
	if boolVal(input["accept"]) {
		code := strings.ToUpper(invite.Code)
		if target := store.Rooms[code]; target != nil {
			if target.hasMember(me.uid) {
				roomView = h.roomView(ctx, target)
			} else if len(target.Members) < listenMaxMembers {
				leaveAllRooms(store, me.uid)
				if after := store.Rooms[code]; after != nil {
					after.Members = append(after.Members, me.uid)
					after.touch()
					roomView = h.roomView(ctx, after)
				}
			}
		}
	}
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": roomView})
}

func (h *handler) listenList(w http.ResponseWriter, r *http.Request) {
	me := h.requireUser(w, r)
	if me == nil {
		return
	}
	ctx := r.Context()
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	store := h.readListenStore()
	if pruneListen(store) {
		_ = h.writeListenStore(store)
	}
	type item struct {
		code        string
		name        string
		hostName    string
		memberCount int
		songName    string
		updatedAt   string
	}
	items := make([]item, 0, len(store.Rooms))
	for _, room := range store.Rooms {
		hostName := ""
		if host, err := h.userByID(ctx, room.HostUID); err == nil && host != nil {
			hostName = displayNickname(host)
		}
		songName := ""
		if cur := room.currentSong(); cur != nil {
			songName = cur.Name
		}
		items = append(items, item{
			code:        room.Code,
			name:        room.Name,
			hostName:    hostName,
			memberCount: len(room.Members),
			songName:    songName,
			updatedAt:   room.UpdatedAt,
		})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].updatedAt > items[j].updatedAt })
	if len(items) > 30 {
		items = items[:30]
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"code":        it.code,
			"name":        it.name,
			"hostName":    it.hostName,
			"memberCount": it.memberCount,
			"songName":    it.songName,
			"updatedAt":   it.updatedAt,
		})
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "items": out})
}
