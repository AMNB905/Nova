package accounts

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	// listenStaleSwitchGuardMs：切歌后这段时间内不接受「切回刚才那首」的上行。
	listenStaleSwitchGuardMs = 3_000
)

// listenStaleBack 判断这次上行是不是「刚切走又切回来」的迟到请求。
// 客户端切歌的一瞬间，上一次 push 可能还带着上一首在网络上飞；落到服务端时
// 房间已经换歌了，照收就会把全房拽回上一首（用户反馈的「一切歌就跳回去」）。
func listenStaleBack(room *listenRoom, key string, nowMs int64) bool {
	if room == nil || key == "" || room.PrevSongKey != key {
		return false
	}
	if room.LastSwitchMs <= 0 {
		return false
	}
	return nowMs-room.LastSwitchMs < listenStaleSwitchGuardMs
}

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

// listenPlayEntry 是本房「这首歌被切到过几次」的计数（统计页热门排行用）。
type listenPlayEntry struct {
	Source string `json:"source"`
	Title  string `json:"title"`
	Count  int    `json:"count"`
}

type listenRoom struct {
	Code          string          `json:"code"`
	Name          string          `json:"name"`
	HostUID       string          `json:"hostUid"`
	CreatedAt     string          `json:"createdAt"`
	UpdatedAt     string          `json:"updatedAt"`
	Revision      int             `json:"revision"`
	Members       []string        `json:"members"`
	Queue         []listenSong    `json:"queue"`
	QueueIndex    int             `json:"queueIndex"`
	PositionMs    int64           `json:"positionMs"`
	Playing       bool            `json:"playing"`
	PushedAtMs    int64           `json:"pushedAtMs"`
	ForceFollow   bool            `json:"forceFollow"`
	ControllerUID string          `json:"controllerUid"`
	Chat          []listenChatMsg `json:"chat"`
	ChatSeq       int             `json:"chatSeq"`
	// 0.7.77：统计与在线状态（对齐旧版 PHP 一起听的口径）。
	// TotalDuration 是本房累计收听秒数（由成员心跳 incr 累加），TotalCount 是累计「切到一首歌」次数。
	TotalDuration int64                       `json:"totalDuration"`
	TotalCount    int                         `json:"totalCount"`
	PlayLog       map[string]*listenPlayEntry `json:"playLog,omitempty"`
	// MemberSeen 记录每个成员最后一次活跃时刻（Unix 毫秒）；30 秒内算在线。
	MemberSeen map[string]int64 `json:"memberSeen,omitempty"`
	// MemberSeconds/MemberCount 是成员在本房的收听时长与切歌次数。
	MemberSeconds map[string]int64 `json:"memberSeconds,omitempty"`
	MemberCount   map[string]int   `json:"memberCount,omitempty"`
	// 0.7.78：切歌防抖。PrevSongKey 是刚切走的那首，LastSwitchMs 是切歌时刻。
	// 客户端切歌瞬间「还在路上」的那次上行会带着上一首到达，这里挡掉，避免全房被拽回去。
	PrevSongKey  string `json:"prevSongKey,omitempty"`
	LastSwitchMs int64  `json:"lastSwitchMs,omitempty"`
}

// ensureStats 保证统计用的 map 都已经初始化（老房间从 listen.json 反序列化时是 nil）。
func (r *listenRoom) ensureStats() {
	if r.PlayLog == nil {
		r.PlayLog = map[string]*listenPlayEntry{}
	}
	if r.MemberSeen == nil {
		r.MemberSeen = map[string]int64{}
	}
	if r.MemberSeconds == nil {
		r.MemberSeconds = map[string]int64{}
	}
	if r.MemberCount == nil {
		r.MemberCount = map[string]int{}
	}
}

// markSeen 记一次活跃（成员拉状态或心跳都会走到这里）。
func (r *listenRoom) markSeen(uid string) {
	if uid == "" {
		return
	}
	r.ensureStats()
	r.MemberSeen[uid] = time.Now().UnixMilli()
}

// countPlay 记一次「切到某首歌」：本房排行 +1，并给切歌的人加一次收听计数。
func (r *listenRoom) countPlay(song *listenSong, byUID string) {
	if song == nil {
		return
	}
	r.ensureStats()
	key := song.key()
	entry := r.PlayLog[key]
	if entry == nil {
		entry = &listenPlayEntry{Source: song.Source}
		r.PlayLog[key] = entry
	}
	if entry.Source == "" {
		entry.Source = song.Source
	}
	if title := strings.TrimSpace(song.Name + " - " + song.Artist); title != "" && title != "-" {
		entry.Title = strings.Trim(title, " -")
	}
	entry.Count++
	r.TotalCount++
	if byUID != "" {
		r.MemberCount[byUID]++
	}
}

// addListenSeconds 累加收听时长（心跳上报的秒数，单次最多 15 秒，防止一夜挂机刷出天文数字）。
func (r *listenRoom) addListenSeconds(uid string, incr int64) {
	if incr <= 0 {
		return
	}
	if incr > 15 {
		incr = 15
	}
	r.ensureStats()
	r.MemberSeconds[uid] += incr
	r.TotalDuration += incr
}

// listenOnline 判断成员是否在线（30 秒内有活跃）。
func listenOnline(seenMs int64) bool {
	return seenMs > 0 && time.Now().UnixMilli()-seenMs < 30_000
}

// listenDurationText 把秒数格式化成「1小时2分」这种中文短句。
func listenDurationText(sec int64) string {
	if sec <= 0 {
		return "0秒"
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	switch {
	case h > 0:
		return strconv.FormatInt(h, 10) + "小时" + strconv.FormatInt(m, 10) + "分"
	case m > 0:
		return strconv.FormatInt(m, 10) + "分" + strconv.FormatInt(s, 10) + "秒"
	default:
		return strconv.FormatInt(s, 10) + "秒"
	}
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
	if h.listenCache != nil {
		return h.listenCache
	}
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
	h.listenCache = store
	return store
}

func (h *handler) writeListenStore(store *listenStore) error {
	h.listenCache = store
	raw, err := json.Marshal(store)
	if err != nil {
		return err
	}
	tmp := h.listenFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, h.listenFile()); err != nil {
		return err
	}
	h.listenSavedAt = time.Now()
	return nil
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

// applyListenDuration 把播放器实测时长补到房间当前曲目上。
// 只补「房间还没有时长」的情况：已有非 0 值时保持原样，避免预览片段覆盖完整长度。
func applyListenDuration(room *listenRoom, durationMs int64) {
	if room == nil || durationMs < 1000 || len(room.Queue) == 0 {
		return
	}
	idx := room.QueueIndex
	if idx < 0 {
		idx = 0
	}
	if idx >= len(room.Queue) {
		idx = len(room.Queue) - 1
	}
	if room.Queue[idx].Duration > 0 {
		return
	}
	room.Queue[idx].Duration = int(durationMs / 1000)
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

type listenUserEntry struct {
	summary map[string]any
	at      time.Time
}

// listenUserSummary 取成员摘要，30 秒内复用。轮询每 5 秒一轮、每轮都要画成员头像，
// 直接查库会把「一起听」的 QPS 放大到 人数²；这里把单个用户资料压成一次/半分钟。
func (h *handler) listenUserSummary(ctx context.Context, uid string) (map[string]any, string) {
	now := time.Now()
	h.listenUserMu.Lock()
	if entry, ok := h.listenUserCache[uid]; ok && now.Sub(entry.at) < 30*time.Second {
		h.listenUserMu.Unlock()
		nickname, _ := entry.summary["nickname"].(string)
		return entry.summary, nickname
	}
	h.listenUserMu.Unlock()

	u, err := h.userByID(ctx, uid)
	if err != nil || u == nil {
		return nil, ""
	}
	summary := h.userSummary(u)
	h.listenUserMu.Lock()
	if h.listenUserCache == nil {
		h.listenUserCache = map[string]listenUserEntry{}
	}
	h.listenUserCache[uid] = listenUserEntry{summary: summary, at: now}
	h.listenUserMu.Unlock()
	return summary, displayNickname(u)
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
		if room.ControllerUID == uid || room.ControllerUID == "" {
			room.ControllerUID = room.HostUID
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
	room.ensureStats()
	members := make([]any, 0, len(room.Members))
	for _, uid := range room.Members {
		summary, _ := h.listenUserSummary(ctx, uid)
		if summary == nil {
			continue
		}
		// 复制一份再加统计字段：summary 是 30 秒缓存的对象，直接写会把「在线/时长」
		// 固化到缓存里，后面所有房间都读到同一个人的旧数值。
		entry := make(map[string]any, len(summary)+5)
		for k, v := range summary {
			entry[k] = v
		}
		seen := room.MemberSeen[uid]
		entry["online"] = listenOnline(seen)
		entry["lastSeen"] = seen
		entry["listenSeconds"] = room.MemberSeconds[uid]
		entry["listenCount"] = room.MemberCount[uid]
		entry["isHost"] = uid == room.HostUID
		members = append(members, entry)
	}
	hostName := ""
	if _, name := h.listenUserSummary(ctx, room.HostUID); name != "" {
		hostName = name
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
		// 0.7.76：跟听不再有开关，全房统一跟房主。老客户端读这个字段会把开关锁成「强制」，
		// 行为正好和新口径一致，所以这里恒定输出 true。
		"forceFollow":   true,
		"controllerUid": room.ControllerUID,
		"pushedAtMs":    room.PushedAtMs,
		// 0.7.76：响应时刻（服务端时钟）。客户端据此算「锚点已经过去多久」，
		// 不再拿本机墙上时钟去减 pushedAtMs——两端时钟差几十秒会互相拽进度。
		"serverNowMs": time.Now().UnixMilli(),
		"chat":        chat,
		"chatSeq":     room.ChatSeq,
		"stats":       listenStatsView(room),
	}
}

// listenStatsView 组装本房统计：累计收听时长/切歌次数 + 热门排行（最多 20 首）。
func listenStatsView(room *listenRoom) map[string]any {
	room.ensureStats()
	rank := make([]map[string]any, 0, len(room.PlayLog))
	for key, entry := range room.PlayLog {
		if entry == nil || entry.Count <= 0 {
			continue
		}
		id, source := key, entry.Source
		if i := strings.Index(key, "|"); i >= 0 {
			id, source = key[:i], key[i+1:]
		}
		if source == "" {
			source = "qq"
		}
		title := entry.Title
		if title == "" {
			title = "#" + id
		}
		rank = append(rank, map[string]any{
			"source":    source,
			"id":        id,
			"title":     title,
			"playCount": entry.Count,
		})
	}
	sort.SliceStable(rank, func(i, j int) bool {
		return intVal(rank[i]["playCount"]) > intVal(rank[j]["playCount"])
	})
	if len(rank) > 20 {
		rank = rank[:20]
	}
	return map[string]any{
		"totalDuration":     room.TotalDuration,
		"totalDurationText": listenDurationText(room.TotalDuration),
		"totalCount":        room.TotalCount,
		"rank":              rank,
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
		Code:          code,
		Name:          name,
		HostUID:       me.uid,
		CreatedAt:     now,
		UpdatedAt:     now,
		Revision:      1,
		Members:       []string{me.uid},
		Queue:         queue,
		QueueIndex:    0,
		PushedAtMs:    time.Now().UnixMilli(),
		ForceFollow:   boolVal(input["forceFollow"]),
		ControllerUID: me.uid,
	}
	// 带歌进房就是「开始一起听」：不置 Playing 的话，房主一进房就会被 App 按房间状态
	// 自动暂停（房间说暂停→对齐成暂停），而且再也推不回「在放」——就是「莫名暂停」。
	if len(queue) > 0 {
		room.Playing = true
	}
	room.countPlay(room.currentSong(), me.uid)
	room.markSeen(me.uid)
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
	room.markSeen(me.uid)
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
	pruned := pruneListen(store)
	code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))
	mine := store.roomOfUser(me.uid)
	var mineView any
	if mine != nil {
		mineView = h.roomView(ctx, mine)
	}
	if code == "" {
		if pruned {
			_ = h.writeListenStore(store)
		}
		h.out(w, r, http.StatusOK, map[string]any{
			"code": 0, "room": mineView, "mine": mineView, "invites": myListenInvites(store, me.uid),
		})
		return
	}
	room := store.Rooms[code]
	// 只有房间里的人才能查到房间状态（含队列、聊天）。知道房号不等于能旁观。
	if room == nil || !room.hasMember(me.uid) {
		if pruned {
			_ = h.writeListenStore(store)
		}
		h.out(w, r, http.StatusOK, map[string]any{
			"code": 0, "room": nil, "mine": mineView, "invites": myListenInvites(store, me.uid),
		})
		return
	}
	// 拉状态即活跃信号：刷新心跳，但只在真正需要时落盘（每 30 秒最多一次），
	// 否则 5 个人轮询就是每秒重写整份 listen.json。
	room.UpdatedAt = listenNowISO()
	room.markSeen(me.uid)
	if pruned || time.Since(h.listenSavedAt) > 30*time.Second {
		if err := h.writeListenStore(store); err != nil {
			h.failInternal(w, r, err)
			return
		}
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
	nowMs := time.Now().UnixMilli()
	controller := room.ControllerUID
	if controller == "" {
		controller = room.HostUID
	}
	switched := false
	prevKey := ""
	if prev := room.currentSong(); prev != nil {
		prevKey = prev.key()
	}
	// 换歌只有房主（或当前控制者）能改：否则谁都能把全房的歌顶掉。
	if song := parseListenSong(input["song"]); song != nil && (me.uid == controller || me.uid == room.HostUID) {
		if len(room.Queue) == 0 {
			room.Queue = []listenSong{*song}
			room.QueueIndex = 0
			room.PositionMs = positionMs
			switched = true
		} else {
			idx := -1
			for i := range room.Queue {
				if room.Queue[i].key() == song.key() {
					idx = i
					break
				}
			}
			// 刚切走 3 秒内又收到「切回刚才那首」：多半是切歌瞬间还在路上的旧上行，
			// 收下就会把全房拽回上一首（用户反馈的「一切歌就跳回去」）。
			staleBack := listenStaleBack(room, song.key(), nowMs)
			switch {
			case staleBack:
				// 丢掉，房间保持不动
			case idx >= 0 && idx != room.QueueIndex:
				// 换到队列里另一首 → 重置进度，并由切歌的人接管进度锚点
				room.QueueIndex = idx
				room.PositionMs = positionMs
				switched = true
			case idx < 0:
				// 队列里没有这首：是客户端手里的旧状态（歌被删/被替掉了）。
				// 以前这里会 append 进去，于是「删掉的歌」被一次上行复活并顶掉当前曲目。
			}
		}
	}
	if switched {
		if prevKey != "" {
			room.PrevSongKey = prevKey
		}
		room.LastSwitchMs = nowMs
		room.ControllerUID = me.uid
		room.PushedAtMs = nowMs
		room.countPlay(room.currentSong(), me.uid)
		// 换歌的人就是新的锚点：进度和播放态都按他的来。
		// （以前这里不动 Playing，房主自动接下一首后房间可能还停在「暂停」，
		//   全房下一轮就跟着被暂停——「莫名暂停」的另一半根因。）
		if hasPosition {
			room.PositionMs = positionMs
		}
		if playing, ok := input["playing"]; ok {
			room.Playing = boolVal(playing)
		}
	} else if me.uid == controller {
		// 同一首歌只认「当前控制者」的进度，否则多人各推各的，跟听进度会来回跳。
		if hasPosition {
			room.PositionMs = positionMs
		}
		if playing, ok := input["playing"]; ok {
			room.Playing = boolVal(playing)
		}
		room.PushedAtMs = nowMs
	}
	// 播放器实测总时长：房主/控制者每次上行都会带 durationMs（毫秒）。
	// 房间里的曲目元数据很多本来就是 0（搜索接口没给），不补的话一起听页和
	// 歌词对齐都会把 0 当总时长。只补 0 → 真实值，不覆盖已有值。
	if me.uid == controller || me.uid == room.HostUID {
		applyListenDuration(room, int64(intVal(input["durationMs"])))
	}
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
			// 空房第一次加歌＝开播；否则房间停在 playing=false，
			// App 会把「房间暂停」当成指令，把正在放的这首按停。
			room.PositionMs = 0
			room.Playing = true
			room.PushedAtMs = time.Now().UnixMilli()
			room.ControllerUID = room.HostUID
			room.countPlay(room.currentSong(), me.uid)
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
	removedCurrent := index == room.QueueIndex
	removedKey := room.Queue[index].key()
	room.Queue = append(room.Queue[:index], room.Queue[index+1:]...)
	switch {
	case len(room.Queue) == 0:
		room.QueueIndex = 0
		room.PositionMs = 0
		room.Playing = false
	case index < room.QueueIndex:
		room.QueueIndex--
	case removedCurrent:
		room.PrevSongKey = removedKey
		room.LastSwitchMs = time.Now().UnixMilli()
		// 删掉了正在播的这首：顺位接上下一首，进度归零，由房主重新掌舵
		if room.QueueIndex > len(room.Queue)-1 {
			room.QueueIndex = len(room.Queue) - 1
		}
		room.PositionMs = 0
		room.Playing = true
		room.PushedAtMs = time.Now().UnixMilli()
		room.ControllerUID = room.HostUID
		room.countPlay(room.currentSong(), me.uid)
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
	// 只有房主能替全房切歌；成员点队列只是「加歌/看歌」，不该把别人的歌顶掉。
	if room.HostUID != "" && me.uid != room.HostUID {
		h.fail(w, r, http.StatusForbidden, "只有房主能切歌")
		return
	}
	if index != room.QueueIndex || !room.Playing {
		// 真的换歌才重置进度；「点当前这首加入」不能把全房间的进度打回 0。
		if prev := room.currentSong(); prev != nil && prev.key() != room.Queue[index].key() {
			room.PrevSongKey = prev.key()
		}
		room.LastSwitchMs = time.Now().UnixMilli()
		room.QueueIndex = index
		room.PositionMs = 0
		room.Playing = true
		room.PushedAtMs = time.Now().UnixMilli()
		room.countPlay(room.currentSong(), me.uid)
	}
	room.ControllerUID = room.HostUID
	room.touch()
	if err := h.writeListenStore(store); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

// listenForceFollow 是 0.7.33 遗留的「强制跟听」开关。0.7.76 起跟听没有开关
// （全房统一跟随房主，进度差 10 秒内算同步），这里保留接口只为让老客户端不报错：
// 校验通过就原样返回房间，不再改任何状态。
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
	room.ForceFollow = true
	room.touch()
	h.out(w, r, http.StatusOK, map[string]any{"code": 0, "room": h.roomView(ctx, room)})
}

// listenHeartbeat 是 0.7.77 新增的收听心跳：成员每隔几秒上报「这段时间听了几秒」，
// 用来做成员在线状态与本房累计收听时长/次数统计（对齐旧版 PHP 一起听的口径）。
// 心跳本身不参与播放控制——进度锚点只认 listen-push，避免心跳把房间进度拖着走。
func (h *handler) listenHeartbeat(w http.ResponseWriter, r *http.Request) {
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
	room.addListenSeconds(me.uid, int64(intVal(input["incr"])))
	room.markSeen(me.uid)
	room.UpdatedAt = listenNowISO()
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
		target := store.Rooms[code]
		if target == nil {
			_ = h.writeListenStore(store)
			h.fail(w, r, http.StatusNotFound, "房间已结束")
			return
		}
		if !target.hasMember(me.uid) {
			if len(target.Members) >= listenMaxMembers {
				_ = h.writeListenStore(store)
				h.fail(w, r, http.StatusBadRequest, "房间人数已满")
				return
			}
			leaveAllRooms(store, me.uid)
			if after := store.Rooms[code]; after != nil {
				after.Members = append(after.Members, me.uid)
				after.touch()
				roomView = h.roomView(ctx, after)
			}
		} else {
			roomView = h.roomView(ctx, target)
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
