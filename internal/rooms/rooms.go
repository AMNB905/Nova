// Package rooms implements the "listen together" room API (PHP /Music/api.php +
// src/actions/*.php). All state lives in MySQL; every write happens inside a
// transaction holding a SELECT ... FOR UPDATE on the room row, mirroring the
// PHP helper with_room_lock().
package rooms

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ammusic/internal/deps"
	"ammusic/internal/httpx"
)

const (
	maxMembers    = 20
	expireSeconds = 1800
	maxChatRows   = 100
	voiceMaxBytes = 1 << 20
	voiceMaxSecs  = 60
)

type apiError struct {
	code int
	msg  string
}

func (e *apiError) Error() string { return e.msg }

func fail(code int, msg string) error { return &apiError{code: code, msg: msg} }

// failMsg converts an arbitrary error into the action-specific PHP message
// (each PHP action has its own catch-all resp(1, '...') string).
func failMsg(err error, msg string) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	return fail(1, msg)
}

// writeResp mirrors PHP resp($code, $msg, $data): HTTP 200, always with a
// msg and data key.
func writeResp(w http.ResponseWriter, status, code int, msg string, data any) {
	httpx.JSON(w, status, struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data any    `json:"data"`
	}{Code: code, Msg: msg, Data: data})
}

// schemaFlags records which optional columns actually exist, matching the PHP
// degradation paths when ALTER TABLE is not permitted.
type schemaFlags struct {
	stateAt    bool
	webEnabled bool
	voiceCols  bool
}

type handler struct {
	d        *deps.Deps
	voiceDir string

	mu      sync.Mutex
	ready   bool
	lastTry time.Time
	lastErr error
	flags   schemaFlags
}

func dataDir(d *deps.Deps) string {
	if d != nil && d.Cfg != nil && strings.TrimSpace(d.Cfg.DataDir) != "" {
		return d.Cfg.DataDir
	}
	return "data"
}

// Register mounts the room API, the web room page and the voice file store.
func Register(mux *http.ServeMux, d *deps.Deps) error {
	h := &handler{d: d, voiceDir: filepath.Join(dataDir(d), "voice")}
	if err := h.loadPage(); err != nil {
		return err
	}
	if d != nil && d.DB != nil {
		// Best effort: a transient failure is retried on the next request.
		_ = h.ensure(context.Background())
	}
	mux.HandleFunc("/api.php", h.apiHandler)
	mux.HandleFunc("/room", h.roomHandler)
	mux.HandleFunc("/room/", h.roomHandler)
	mux.HandleFunc("/voice/", h.voiceHandler)
	return nil
}

// apiHandler is the /api.php entry point; the operation comes from ?action=.
func (h *handler) apiHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeOptions(w)
		return
	}
	if h.d.DB == nil {
		httpx.JSON(w, http.StatusInternalServerError, map[string]any{"code": 500, "msg": "数据库未配置"})
		return
	}
	if err := h.ensure(r.Context()); err != nil {
		writeResp(w, http.StatusOK, 500, "房间数据库不可用", nil)
		return
	}
	p := newParams(r)
	action := p.Get("action")
	fn, ok := h.actions()[action]
	if action == "" || !ok {
		writeResp(w, http.StatusOK, 1, "未知操作", nil)
		return
	}
	msg, data, err := fn(r.Context(), r, p)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			writeResp(w, http.StatusOK, ae.code, ae.msg, nil)
			return
		}
		writeResp(w, http.StatusOK, 1, "操作失败", nil)
		return
	}
	writeResp(w, http.StatusOK, 0, msg, data)
}

func writeOptions(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type")
	h.Set("Content-Length", "0")
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- parameters

type params struct {
	v url.Values
}

// newParams merges POST form fields then GET parameters (PHP's request_order
// "GP" gives query parameters precedence).
func newParams(r *http.Request) *params {
	v := url.Values{}
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			var raw []byte
			if body := httpx.Body(r); len(body) > 0 {
				raw = body
			} else if err := r.ParseForm(); err == nil {
				for k, vv := range r.PostForm {
					v[k] = append([]string(nil), vv...)
				}
			}
			if len(raw) > 0 {
				if vals, err := url.ParseQuery(string(raw)); err == nil {
					for k, vv := range vals {
						v[k] = append([]string(nil), vv...)
					}
				}
			}
		}
	}
	for k, vv := range r.URL.Query() {
		v[k] = append([]string(nil), vv...)
	}
	return &params{v: v}
}

func (p *params) Get(name string) string {
	if p == nil {
		return ""
	}
	if vv, ok := p.v[name]; ok && len(vv) > 0 {
		return vv[0]
	}
	return ""
}

// ---------------------------------------------------------------- helpers

func trim(s string) string { return strings.TrimSpace(s) }

func truncRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

func randomRoomID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%06d", time.Now().UnixNano()%900000+100000)
	}
	n := int(b[0])<<16 | int(b[1])<<8 | int(b[2])
	return fmt.Sprintf("%06d", 100000+n%900000)
}

// memberUID mirrors room_member_uid(): account users map to a_<LISTENID>,
// otherwise the client supplied uid (sanitised) is used.
func memberUID(p *params) string {
	listenID := upperAlnum(p.Get("listen_id"))
	if listenID != "" {
		return "a_" + listenID
	}
	client := sanitizeUID(trim(p.Get("uid")))
	if client != "" {
		return client
	}
	return "u" + randomHex(12)
}

func upperAlnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(trim(s)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeUID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isAccountRequest(p *params) bool { return trim(p.Get("listen_id")) != "" }

// normalizeSource mirrors normalize_source(): only qq / netease are valid.
func normalizeSource(s string) string {
	s = trim(s)
	if s == "netease" {
		return s
	}
	return "qq"
}

func fmtSeconds(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	if sec >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", sec/3600, (sec%3600)/60, sec%60)
	}
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}

func requestScheme(r *http.Request) string {
	if r == nil {
		return "http"
	}
	if xf := r.Header.Get("X-Forwarded-Proto"); xf != "" {
		if p := strings.ToLower(strings.TrimSpace(strings.Split(xf, ",")[0])); p == "https" || p == "http" {
			return p
		}
	}
	if strings.EqualFold(r.Header.Get("X-Forwarded-Ssl"), "on") {
		return "https"
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func requestHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	var b strings.Builder
	for _, c := range host {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == ':' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// roomMediaURL mirrors room_media_url(): absolute-ise relative paths and
// upgrade http:// to https:// on https requests.
func roomMediaURL(r *http.Request, raw string) string {
	u := trim(raw)
	if u == "" {
		return ""
	}
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "blob:") {
		return u
	}
	if u[0] == '/' {
		host := requestHost(r)
		if host == "" {
			return u
		}
		return requestScheme(r) + "://" + host + u
	}
	if requestScheme(r) == "https" && strings.HasPrefix(strings.ToLower(u), "http://") {
		return "https://" + u[7:]
	}
	return u
}

// apiBase returns the deployment prefix seen by the client for a request that
// was routed straight to "/api.php" ("" when the router already stripped it).
func apiBase(r *http.Request) string {
	path := ""
	if r != nil && r.URL != nil {
		path = r.URL.Path
	}
	if strings.HasSuffix(path, "/api.php") {
		return strings.TrimSuffix(path, "/api.php")
	}
	return ""
}

// pagePrefix is like apiBase but for the "/room/" page path.
func pagePrefix(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	p := r.URL.Path
	for _, suffix := range []string{"/room/index.php", "/room/", "/room"} {
		if strings.HasSuffix(p, suffix) {
			return strings.TrimSuffix(p, suffix)
		}
	}
	return ""
}

// publicBase resolves the public URL prefix (e.g. "/Music") used to build
// absolute links. Subpath deployments are detected from the request path;
// stripped routers fall back to the configured URL prefixes.
func (h *handler) publicBase(r *http.Request) string {
	if b := apiBase(r); b != "" {
		return b
	}
	if b := pagePrefix(r); b != "" {
		return b
	}
	if h.d != nil && h.d.Cfg != nil {
		for _, p := range h.d.Cfg.URLPrefixes {
			if p = strings.TrimRight(strings.TrimSpace(p), "/"); p != "" {
				return p
			}
		}
	}
	return ""
}

// webRoomURL mirrors web_room_url().
func (h *handler) webRoomURL(r *http.Request, roomID string) string {
	host := requestHost(r)
	if host == "" {
		host = "xiaorou.top"
	}
	return requestScheme(r) + "://" + host + h.publicBase(r) + "/room/?r=" + roomID
}

// ---------------------------------------------------------------- schema

const createRoomsTable = `CREATE TABLE IF NOT EXISTS listen_rooms (
	room_id VARCHAR(16) PRIMARY KEY,
	owner_uid VARCHAR(80) NOT NULL,
	song_id VARCHAR(128) NULL,
	song_source VARCHAR(16) NULL,
	song_name VARCHAR(255) NULL,
	song_artist VARCHAR(255) NULL,
	song_album VARCHAR(255) NULL,
	song_cover TEXT NULL,
	song_duration INT NOT NULL DEFAULT 0,
	position_ms INT NOT NULL DEFAULT 0,
	playing TINYINT(1) NOT NULL DEFAULT 0,
	total_duration INT NOT NULL DEFAULT 0,
	total_count INT NOT NULL DEFAULT 0,
	created_at INT NOT NULL,
	updated_at INT NOT NULL,
	web_enabled TINYINT(1) NOT NULL DEFAULT 0,
	state_at BIGINT NOT NULL DEFAULT 0,
	INDEX idx_listen_rooms_updated (updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createMembersTable = `CREATE TABLE IF NOT EXISTS listen_room_members (
	room_id VARCHAR(16) NOT NULL,
	uid VARCHAR(80) NOT NULL,
	name VARCHAR(80) NOT NULL,
	avatar TEXT NULL,
	username VARCHAR(64) NULL,
	bio VARCHAR(255) NULL,
	is_account TINYINT(1) NOT NULL DEFAULT 0,
	can_order TINYINT(1) NOT NULL DEFAULT 0,
	order_request TINYINT NOT NULL DEFAULT 0,
	join_order BIGINT NOT NULL AUTO_INCREMENT,
	last_seen INT NOT NULL,
	listen_seconds INT NOT NULL DEFAULT 0,
	listen_count INT NOT NULL DEFAULT 0,
	last_chat_at INT NOT NULL DEFAULT 0,
	PRIMARY KEY (room_id, uid),
	UNIQUE KEY uq_listen_member_order (join_order),
	INDEX idx_listen_members_room (room_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createQueueTable = `CREATE TABLE IF NOT EXISTS listen_room_queue (
	queue_id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
	room_id VARCHAR(16) NOT NULL,
	song_id VARCHAR(128) NOT NULL,
	source VARCHAR(16) NOT NULL,
	name VARCHAR(255) NOT NULL,
	artist VARCHAR(255) NOT NULL DEFAULT '',
	album VARCHAR(255) NOT NULL DEFAULT '',
	cover TEXT NULL,
	duration INT NOT NULL DEFAULT 0,
	added_by VARCHAR(80) NOT NULL,
	sort_order BIGINT NOT NULL,
	UNIQUE KEY uq_listen_queue_song (room_id, source, song_id),
	INDEX idx_listen_queue_order (room_id, sort_order)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createChatTable = `CREATE TABLE IF NOT EXISTS listen_room_chat (
	message_id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
	room_id VARCHAR(16) NOT NULL,
	uid VARCHAR(80) NOT NULL,
	name VARCHAR(80) NOT NULL,
	text VARCHAR(500) NOT NULL,
	kind VARCHAR(8) NOT NULL DEFAULT 'text',
	media_url VARCHAR(255) NOT NULL DEFAULT '',
	media_duration INT NOT NULL DEFAULT 0,
	created_at INT NOT NULL,
	INDEX idx_listen_chat_room (room_id, message_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

const createPlayLogTable = `CREATE TABLE IF NOT EXISTS listen_room_play_log (
	room_id VARCHAR(16) NOT NULL,
	source VARCHAR(16) NOT NULL,
	song_id VARCHAR(128) NOT NULL,
	title VARCHAR(512) NOT NULL DEFAULT '',
	play_count INT NOT NULL DEFAULT 0,
	PRIMARY KEY (room_id, source, song_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`

// EnsureSchema creates the listen_room_* tables. It is idempotent and safe to
// call concurrently; failures are retried at most every 5 seconds.
func (h *handler) ensure(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready {
		return nil
	}
	if h.lastErr != nil && time.Since(h.lastTry) < 5*time.Second {
		return h.lastErr
	}
	h.lastTry = time.Now()
	err := h.ensureSchema(ctx)
	h.lastErr = err
	h.ready = err == nil
	return err
}

func (h *handler) ensureSchema(ctx context.Context) error {
	db := h.d.DB
	if db == nil {
		return errors.New("database not configured")
	}
	for _, stmt := range []string{createRoomsTable, createMembersTable, createQueueTable, createChatTable, createPlayLogTable} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	alter := [][3]string{
		{"listen_rooms", "web_enabled", "ALTER TABLE listen_rooms ADD COLUMN web_enabled TINYINT(1) NOT NULL DEFAULT 0"},
		{"listen_rooms", "state_at", "ALTER TABLE listen_rooms ADD COLUMN state_at BIGINT NOT NULL DEFAULT 0"},
		{"listen_room_members", "can_order", "ALTER TABLE listen_room_members ADD COLUMN can_order TINYINT(1) NOT NULL DEFAULT 0"},
		{"listen_room_members", "order_request", "ALTER TABLE listen_room_members ADD COLUMN order_request TINYINT NOT NULL DEFAULT 0"},
		{"listen_room_chat", "kind", "ALTER TABLE listen_room_chat ADD COLUMN kind VARCHAR(8) NOT NULL DEFAULT 'text'"},
		{"listen_room_chat", "media_url", "ALTER TABLE listen_room_chat ADD COLUMN media_url VARCHAR(255) NOT NULL DEFAULT ''"},
		{"listen_room_chat", "media_duration", "ALTER TABLE listen_room_chat ADD COLUMN media_duration INT NOT NULL DEFAULT 0"},
	}
	for _, a := range alter {
		if _, err := db.ExecContext(ctx, a[2]); err != nil {
			// Missing ALTER permission is tolerated (the PHP code degrades too);
			// the column probe below records what is actually available.
			continue
		}
	}
	flags := schemaFlags{}
	if ok, err := h.hasColumn(ctx, "listen_rooms", "web_enabled"); err == nil {
		flags.webEnabled = ok
	}
	if ok, err := h.hasColumn(ctx, "listen_rooms", "state_at"); err == nil {
		flags.stateAt = ok
	}
	kindOK, err1 := h.hasColumn(ctx, "listen_room_chat", "kind")
	urlOK, err2 := h.hasColumn(ctx, "listen_room_chat", "media_url")
	durOK, err3 := h.hasColumn(ctx, "listen_room_chat", "media_duration")
	flags.voiceCols = err1 == nil && err2 == nil && err3 == nil && kindOK && urlOK && durOK
	h.flags = flags
	if err := os.MkdirAll(h.voiceDir, 0o755); err != nil {
		// Voice storage is optional for the rest of the API.
		_ = err
	}
	return nil
}

func (h *handler) hasColumn(ctx context.Context, table, column string) (bool, error) {
	var n int
	err := h.d.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND COLUMN_NAME=?",
		table, column).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (h *handler) schema() schemaFlags {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.flags
}

// ---------------------------------------------------------------- room rows

type roomRow struct {
	id            string
	owner         string
	songID        sql.NullString
	songSource    sql.NullString
	songName      sql.NullString
	songArtist    sql.NullString
	songAlbum     sql.NullString
	songCover     sql.NullString
	songDuration  int64
	positionMS    int64
	playing       bool
	totalDuration int64
	totalCount    int64
	createdAt     int64
	updatedAt     int64
	webEnabled    bool
	stateAt       int64
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (h *handler) roomColumns() string {
	cols := "room_id,owner_uid,song_id,song_source,song_name,song_artist,song_album,song_cover," +
		"song_duration,position_ms,playing,total_duration,total_count,created_at,updated_at"
	f := h.schema()
	if f.webEnabled {
		cols += ",web_enabled"
	} else {
		cols += ",0"
	}
	if f.stateAt {
		cols += ",state_at"
	} else {
		cols += ",0"
	}
	return cols
}

func (h *handler) selectRoom(ctx context.Context, q querier, roomID string, forUpdate bool) (*roomRow, error) {
	query := "SELECT " + h.roomColumns() + " FROM listen_rooms WHERE room_id=?"
	if forUpdate {
		query += " FOR UPDATE"
	}
	var (
		room     roomRow
		web      int64
		stateAt  int64
		playing  int64
		songID   sql.NullString
		src      sql.NullString
		name     sql.NullString
		artist   sql.NullString
		album    sql.NullString
		cover    sql.NullString
		songDur  int64
		position int64
	)
	err := q.QueryRowContext(ctx, query, roomID).Scan(
		&room.id, &room.owner, &songID, &src, &name, &artist, &album, &cover,
		&songDur, &position, &playing, &room.totalDuration, &room.totalCount,
		&room.createdAt, &room.updatedAt, &web, &stateAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	room.songID, room.songSource, room.songName, room.songArtist, room.songAlbum, room.songCover = songID, src, name, artist, album, cover
	room.songDuration = songDur
	room.positionMS = position
	room.playing = playing != 0
	room.webEnabled = web != 0
	room.stateAt = stateAt
	return &room, nil
}

// withRoomLock runs fn inside a transaction holding the room row lock.
func (h *handler) withRoomLock(ctx context.Context, roomID string, fn func(*sql.Tx, *roomRow) (any, error)) (any, error) {
	tx, err := h.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := h.selectRoom(ctx, tx, roomID, true)
	if err != nil {
		return nil, err
	}
	out, err := fn(tx, room)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func lookupRoom(ctx context.Context, h *handler, q querier, roomID string) (*roomRow, error) {
	return h.selectRoom(ctx, q, roomID, false)
}

var _ = lookupRoom

// cleanup deletes rooms untouched for longer than expireSeconds.
func (h *handler) cleanup(ctx context.Context) {
	cut := time.Now().Unix() - expireSeconds
	rows, err := h.d.DB.QueryContext(ctx, "SELECT room_id FROM listen_rooms WHERE updated_at<?", cut)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()
	for _, id := range ids {
		h.deleteRoom(ctx, id)
	}
}

func (h *handler) deleteRoom(ctx context.Context, roomID string) {
	tx, err := h.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range []string{"listen_room_members", "listen_room_queue", "listen_room_chat", "listen_room_play_log", "listen_rooms"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE room_id=?", roomID); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

// requireMember mirrors require_member(): code 4 "成员不存在" when absent.
func requireMember(ctx context.Context, q querier, roomID, uid string) (map[string]any, error) {
	m, err := loadMember(ctx, q, roomID, uid)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fail(4, "成员不存在")
	}
	return m, nil
}

func loadMember(ctx context.Context, q querier, roomID, uid string) (map[string]any, error) {
	row := q.QueryRowContext(ctx,
		"SELECT uid,name,avatar,username,bio,is_account,can_order,order_request,last_seen,listen_seconds,listen_count,last_chat_at FROM listen_room_members WHERE room_id=? AND uid=?",
		roomID, uid)
	var (
		mUID, mName             string
		avatar, username, bio   sql.NullString
		isAccount, canOrder     int64
		orderRequest            int64
		lastSeen, listenSecs    int64
		listenCount, lastChatAt int64
	)
	err := row.Scan(&mUID, &mName, &avatar, &username, &bio, &isAccount, &canOrder, &orderRequest,
		&lastSeen, &listenSecs, &listenCount, &lastChatAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"uid": mUID, "name": mName,
		"avatar": avatar.String, "username": username.String, "bio": bio.String,
		"is_account": isAccount, "can_order": canOrder, "order_request": orderRequest,
		"last_seen": lastSeen, "listen_seconds": listenSecs, "listen_count": listenCount,
		"last_chat_at": lastChatAt,
	}, nil
}

func memberCanOrder(room *roomRow, member map[string]any) bool {
	if room.owner == str(member["uid"]) {
		return true
	}
	if num(member["is_account"]) == 1 {
		return true
	}
	return num(member["can_order"]) == 1
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func num(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case bool:
		if n {
			return 1
		}
	}
	return 0
}

// requireOrderPermission mirrors require_order_permission() (code 6).
func requireOrderPermission(ctx context.Context, q querier, room *roomRow, uid string) (map[string]any, error) {
	m, err := requireMember(ctx, q, room.id, uid)
	if err != nil {
		return nil, err
	}
	if !memberCanOrder(room, m) {
		if num(m["order_request"]) == 1 {
			return nil, fail(6, "点歌申请已提交，等待房主批准")
		}
		return nil, fail(6, "需要房主授权后才能点歌（可在网页点「申请点歌」）")
	}
	return m, nil
}

// jsonValue is a small helper for responses that need explicit nulls.
func jsonValue(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

var _ = jsonValue
