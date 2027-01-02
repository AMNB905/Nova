// Package accounts implements the user Accounts module of the AMBFQ backend:
// registration/login, profiles and uploads, cloud library, listening history,
// social features (friends, chat, room invites, likes, visits) and account
// export/import/migration/deletion.
package accounts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/bcrypt"

	"ammusic/internal/deps"
)

const (
	sessionTTLSeconds = 30 * 24 * 60 * 60
	// maxJSONBodyBytes bounds JSON request bodies. Library sync can carry
	// thousands of songs, so this is deliberately larger than a typical API.
	maxJSONBodyBytes = 8 * 1024 * 1024
)

type handler struct {
	d          *deps.Deps
	db         *sql.DB
	dataDir    string
	routeTable map[string]http.HandlerFunc
	// listenMu 串行化一起听房间的读改写（单进程 JSON 存储）。
	listenMu sync.Mutex
	// listenCache 是 listen.json 的进程内副本：轮询（5 秒/人）不必每次读盘+反序列化。
	// 写仍然落盘保证重启不丢房间；listenSavedAt 只做可观测用。
	listenCache   *listenStore
	listenSavedAt time.Time
	// listenUserCache 缓存房间成员的资料摘要，避免每个成员每轮询一次都查库。
	listenUserMu    sync.Mutex
	listenUserCache map[string]listenUserEntry
}

// Register mounts the accounts API and its static file directories.
func Register(mux *http.ServeMux, d *deps.Deps) error {
	if mux == nil || d == nil {
		return errors.New("accounts: nil mux or deps")
	}
	h := &handler{d: d, db: d.DB}
	if d.Cfg != nil {
		h.dataDir = d.Cfg.DataDir
	}
	if h.dataDir == "" {
		h.dataDir = "data"
	}
	if err := EnsureSchema(context.Background(), d.DB); err != nil {
		return err
	}
	if d.Cfg != nil && strings.TrimSpace(d.Cfg.Accounts.LegacyDir) != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		if err := ImportLegacy(ctx, d.DB, d.Cfg.Accounts.LegacyDir); err != nil {
			slog.Warn("accounts: legacy import failed", "err", err)
		}
		cancel()
	}
	h.routeTable = h.routes()
	mux.HandleFunc("/Accounts/api.php", h.serve)
	mux.Handle("/Accounts/avatars/", http.StripPrefix("/Accounts/avatars/",
		http.FileServer(http.Dir(filepath.Join(h.dataDir, "accounts", "avatars")))))
	mux.Handle("/Accounts/voice/", http.StripPrefix("/Accounts/voice/",
		http.FileServer(http.Dir(filepath.Join(h.dataDir, "accounts", "voice")))))

	// 根路径别名：accounts.xiaorou.top 直接命中 /api.php、/avatars/*、/voice/*，
	// 和旧的独立账户服务保持同一套 URL（隧道无需做路径重写）。
	mux.HandleFunc("/api.php", h.serve)
	mux.Handle("/avatars/", http.StripPrefix("/avatars/",
		http.FileServer(http.Dir(filepath.Join(h.dataDir, "accounts", "avatars")))))
	mux.Handle("/voice/", http.StripPrefix("/voice/",
		http.FileServer(http.Dir(filepath.Join(h.dataDir, "accounts", "voice")))))
	return nil
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	fn, ok := h.routes()[action]
	if !ok {
		h.out(w, r, http.StatusNotFound, map[string]any{"code": 404, "message": "Unknown action"})
		return
	}
	if h.db == nil {
		h.out(w, r, http.StatusInternalServerError, map[string]any{"code": 500, "message": "数据库未配置"})
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			h.out(w, r, http.StatusInternalServerError, map[string]any{"code": 500, "message": "Server error"})
		}
	}()
	fn(w, r)
}

func (h *handler) routes() map[string]http.HandlerFunc {
	if h.routeTable != nil {
		return h.routeTable
	}
	h.routeTable = map[string]http.HandlerFunc{
		// bootstrap / auth
		"config":        h.handleConfig,
		"announcements": h.handleAnnouncements,
		"update":        h.handleUpdate,
		"register":      h.handleRegister,
		"login":         h.handleLogin,
		"logout":        h.handleLogout,

		// profile / uploads / bindings
		"avatar":               h.handleAvatar,
		"banner":               h.handleBanner,
		"wallpaper":            h.handleWallpaper,
		"playlist-cover":       h.handlePlaylistCover,
		"netease-bind":         h.handleNeteaseBind,
		"netease-unbind":       h.handleNeteaseUnbind,
		"netease-cookie-save":  h.handleNeteaseCookieSave,
		"netease-cookie-clear": h.handleNeteaseCookieClear,
		"qq-bind":              h.handleQQBind,
		"qq-unbind":            h.handleQQUnbind,
		"qq-cookie-save":       h.handleQQCookieSave,
		"qq-cookie-clear":      h.handleQQCookieClear,
		"favorite-order":       h.handleFavoriteOrder,
		"profile":              h.handleProfile,
		"me":                   h.handleMe,
		"heartbeat":            h.handleHeartbeat,
		"public-profile":       h.handlePublicProfile,
		"status":               h.handleStatus,

		// social
		"search-users":       h.handleSearchUsers,
		"friend-request":     h.handleFriendRequest,
		"friend-requests":    h.handleFriendRequests,
		"friend-handle":      h.handleFriendHandle,
		"friends":            h.handleFriends,
		"friend-remove":      h.handleFriendRemove,
		"chat-conversations": h.handleChatConversations,
		"chat-send":          h.handleChatSend,
		"chat-history":       h.handleChatHistory,
		"chat-read":          h.handleChatRead,
		"chat-recall":        h.handleChatRecall,
		"social-notify":      h.handleSocialNotify,
		"voice-upload":       h.handleVoiceUpload,
		"room-invite":        h.handleRoomInvite,
		"room-invitations":   h.handleRoomInvitations,
		"room-invite-handle": h.handleRoomInviteHandle,
		"room-invite-clear":  h.handleRoomInviteClear,
		"like":               h.handleLike,
		"visit":              h.handleVisit,

		// library
		"public-playlist-songs": h.handlePublicPlaylistSongs,
		"library":               h.handleLibrary,
		"sync":                  h.handleSync,

		// history
		"history-record":     h.handleHistoryRecord,
		"history-list":       h.handleHistoryList,
		"history-public":     h.handleHistoryPublic,
		"history-visibility": h.handleHistoryVisibility,

		// 听歌成就（App 账户页 / 他人主页）
		"profile-privacy":      h.handlePrivacySettings,
		"playlist-visibility":  h.handlePlaylistVisibility,
		"profile-stats":        h.handleProfileStats,
		"profile-stats-public": h.handleProfileStatsPublic,

		// 听歌统计明细云端备份（重装/换机登录后恢复）
		"listen-stats":        h.handleListeningStatsList,
		"listen-stats-upload": h.handleListeningStatsUpload,
		// 回忆坐标：单曲首次播放 / 累计次数 / 常听时段 / 红心时间等云端备份
		"song-memory": h.handleSongMemory,

		// listen together（移植自 Node listen.js）
		"listen-create":        h.listenCreate,
		"listen-join":          h.listenJoin,
		"listen-leave":         h.listenLeave,
		"listen-state":         h.listenState,
		"listen-chat":          h.listenChat,
		"listen-push":          h.listenPush,
		"listen-addsong":       h.listenAddSong,
		"listen-removesong":    h.listenRemoveSong,
		"listen-reorder":       h.listenReorder,
		"listen-skip":          h.listenSkip,
		"listen-forcefollow":   h.listenForceFollow,
		"listen-heartbeat":     h.listenHeartbeat,
		"listen-invite":        h.listenInvite,
		"listen-invite-handle": h.listenInviteHandle,
		"listen-list":          h.listenList,

		// account data plane
		"account-delete":  h.handleAccountDelete,
		"account-migrate": h.handleAccountMigrate,
		"account-export":  h.handleAccountExport,
		"account-import":  h.handleAccountImport,
	}
	return h.routeTable
}

// ---------------------------------------------------------------------------
// Response / request plumbing
// ---------------------------------------------------------------------------

func (h *handler) out(w http.ResponseWriter, r *http.Request, status int, v any) {
	body := mediaURLDeep(v, r)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

func (h *handler) ok(w http.ResponseWriter, r *http.Request, payload map[string]any) {
	payload["code"] = 0
	h.out(w, r, http.StatusOK, payload)
}

func (h *handler) fail(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if code < 100 || code > 599 {
		code = http.StatusBadRequest
	}
	h.out(w, r, code, map[string]any{"code": code, "message": msg})
}

func (h *handler) failInternal(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("internal error", "method", r.Method, "path", r.URL.Path, "err", err)
	h.fail(w, r, http.StatusInternalServerError, "Server error")
}

// readBody mirrors PHP body(): 2MB limit, JSON object (empty map otherwise).
func (h *handler) readBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		h.fail(w, r, http.StatusBadRequest, "Request too large")
		return nil, false
	}
	if len(raw) > maxJSONBodyBytes {
		h.fail(w, r, http.StatusRequestEntityTooLarge, "Request too large")
		return nil, false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, true
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return map[string]any{}, true
	}
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	return map[string]any{}, true
}

// ---------------------------------------------------------------------------
// Media URL normalisation (PHP media_url / media_url_deep)
// ---------------------------------------------------------------------------

var mediaKeyRe = regexp.MustCompile(`(?i)(avatar|cover|banner|wallpaper)`)

func mediaURLDeep(v any, r *http.Request) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if s, ok := val.(string); ok && mediaKeyRe.MatchString(k) {
				t[k] = mediaURL(r, s)
				continue
			}
			t[k] = mediaURLDeep(val, r)
		}
		return t
	case []any:
		for i := range t {
			t[i] = mediaURLDeep(t[i], r)
		}
		return t
	default:
		return v
	}
}

func mediaURL(r *http.Request, raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return u
	}
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "blob:") {
		return u
	}
	if !strings.HasPrefix(lower, "http://") || requestScheme(r) != "https" {
		return u
	}
	rest := u[7:]
	host := rest
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host = rest[:i]
	}
	host = strings.ToLower(stripPort(host))
	self := requestHost(r)
	if self == "" || host != self {
		return u
	}
	return "https://" + rest
}

func requestScheme(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-Proto"); v != "" {
		first := strings.ToLower(strings.TrimSpace(strings.Split(v, ",")[0]))
		if first == "https" || first == "http" {
			return first
		}
	}
	if strings.ToLower(r.Header.Get("X-Forwarded-Ssl")) == "on" {
		return "https"
	}
	if r.TLS != nil {
		return "https"
	}
	if r.URL != nil && r.URL.Scheme == "https" {
		return "https"
	}
	return "http"
}

func requestHost(r *http.Request) string {
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	host = strings.ToLower(host)
	var b strings.Builder
	for _, c := range host {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == ':' {
			b.WriteRune(c)
		}
	}
	return strings.ToLower(stripPort(b.String()))
}

func stripPort(host string) string {
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		port := host[i+1:]
		if port != "" && digitsOnly(port) {
			return host[:i]
		}
	}
	return host
}

// urlHost returns the request host exactly as the client used it (with port),
// which is what PHP concatenates into upload URLs.
func urlHost(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-Host"); v != "" {
		return v
	}
	return r.Host
}

// accountBasePath is the public path of this module, including the /Music
// prefix that the router strips.
func (h *handler) accountBasePath(r *http.Request) string {
	dir := path.Dir(r.URL.Path)
	if dir == "" || dir == "." || dir == "/" {
		dir = "/Accounts"
	}
	prefix := ""
	if h.d != nil && h.d.Cfg != nil && len(h.d.Cfg.URLPrefixes) > 0 {
		prefix = strings.TrimRight(h.d.Cfg.URLPrefixes[0], "/")
	}
	return prefix + dir
}

func (h *handler) mediaBase(r *http.Request) string {
	return requestScheme(r) + "://" + urlHost(r)
}

func (h *handler) isSelfVoiceURL(r *http.Request, raw string) bool {
	host := requestHost(r)
	if host == "" {
		return false
	}
	dir := h.accountBasePath(r)
	pattern := `(?i)^https?://` + regexp.QuoteMeta(host) + regexp.QuoteMeta(dir) + `/voice/[A-Za-z0-9.\-]+\.(amr|aac|m4a|ogg|opus)$`
	ok, err := regexp.MatchString(pattern, raw)
	return err == nil && ok
}

// ---------------------------------------------------------------------------
// Users / sessions
// ---------------------------------------------------------------------------

type userRow struct {
	uid            string
	username       string
	nickname       string
	avatar         string
	bio            string
	profileTheme   string
	statusEmoji    string
	statusText     string
	statusCover    string
	statusSong     string
	statusLyric    string
	banner         string
	wallpaper      string
	listenID       string
	passwordHash   string
	createdAtISO   string
	historyPublic  bool
	showOnline     bool
	showNowPlaying bool
	showVisitors   bool
	neteaseUID     string
	neteaseNick    string
	neteaseAvatar  string
	qqUIN          string
	qqNickname     string
	qqAvatar       string
	pinnedKeys     []string
	customOrder    []string
	banned         bool
	lastActiveUnix int64
}

const userSelectColumns = `uid, username, nickname, avatar, bio, profile_theme, status_emoji,
	status_text, status_cover, status_song, status_lyric, banner, wallpaper, listen_id,
	password_hash, DATE_FORMAT(created_at, '%Y-%m-%dT%H:%i:%s+00:00'), history_public,
	netease_uid, netease_nickname, netease_avatar, qq_uin, qq_nickname, qq_avatar,
	favorite_pinned_keys, favorite_custom_order, banned, last_active_at,
	show_online, show_now_playing, show_visitors`

// userSelectColumnsU is userSelectColumns with every column qualified by the
// users table alias "u" (for joins where uid would otherwise be ambiguous).
const userSelectColumnsU = `u.uid, u.username, u.nickname, u.avatar, u.bio, u.profile_theme, u.status_emoji,
	u.status_text, u.status_cover, u.status_song, u.status_lyric, u.banner, u.wallpaper, u.listen_id,
	u.password_hash, DATE_FORMAT(u.created_at, '%Y-%m-%dT%H:%i:%s+00:00'), u.history_public,
	u.netease_uid, u.netease_nickname, u.netease_avatar, u.qq_uin, u.qq_nickname, u.qq_avatar,
	u.favorite_pinned_keys, u.favorite_custom_order, u.banned, u.last_active_at,
	u.show_online, u.show_now_playing, u.show_visitors`

type scanner interface {
	Scan(dest ...any) error
}

func scanUser(row scanner) (*userRow, error) {
	var u userRow
	var pinned, custom sql.NullString
	var historyPublic, banned, showOnline, showNowPlaying, showVisitors int
	// last_active_at 存的是 UTC；DSN 带 loc=UTC，交给驱动解析成 time.Time 再取 Unix，
	// 避免 MySQL 会话时区（UTC+8）把 UNIX_TIMESTAMP() 算成早 8 小时、误判离线。
	var lastActive sql.NullTime
	err := row.Scan(&u.uid, &u.username, &u.nickname, &u.avatar, &u.bio, &u.profileTheme,
		&u.statusEmoji, &u.statusText, &u.statusCover, &u.statusSong, &u.statusLyric,
		&u.banner, &u.wallpaper, &u.listenID, &u.passwordHash, &u.createdAtISO,
		&historyPublic, &u.neteaseUID, &u.neteaseNick, &u.neteaseAvatar,
		&u.qqUIN, &u.qqNickname, &u.qqAvatar, &pinned, &custom, &banned, &lastActive,
		&showOnline, &showNowPlaying, &showVisitors)
	if err != nil {
		return nil, err
	}
	if lastActive.Valid {
		u.lastActiveUnix = lastActive.Time.Unix()
	}
	u.historyPublic = historyPublic != 0
	u.showOnline = showOnline != 0
	u.showNowPlaying = showNowPlaying != 0
	u.showVisitors = showVisitors != 0
	u.banned = banned != 0
	u.pinnedKeys = decodeKeyArray(pinned)
	u.customOrder = decodeKeyArray(custom)
	return &u, nil
}

func decodeKeyArray(v sql.NullString) []string {
	if !v.Valid || strings.TrimSpace(v.String) == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(v.String), &out); err != nil {
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodeKeyArray(keys []string) any {
	if len(keys) == 0 {
		return nil
	}
	return string(jsonBytes(keys))
}

func (h *handler) userByID(ctx context.Context, uid string) (*userRow, error) {
	row := h.db.QueryRowContext(ctx, "SELECT "+userSelectColumns+" FROM users WHERE uid = ?", uid)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (h *handler) userByUsername(ctx context.Context, username string) (*userRow, error) {
	row := h.db.QueryRowContext(ctx, "SELECT "+userSelectColumns+" FROM users WHERE username = ?", username)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (h *handler) bearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// requireUser implements PHP userFromToken(): 401 with the exact messages.
func (h *handler) requireUser(w http.ResponseWriter, r *http.Request) *userRow {
	token := h.bearerToken(r)
	if token == "" {
		h.fail(w, r, http.StatusUnauthorized, "Authentication required")
		return nil
	}
	ctx := r.Context()
	var userID string
	var valid int
	err := h.db.QueryRowContext(ctx,
		"SELECT user_id, (expires_at > UTC_TIMESTAMP(3)) FROM sessions WHERE token_hash = ?",
		tokenHash(token)).Scan(&userID, &valid)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && valid == 0) {
		h.fail(w, r, http.StatusUnauthorized, "Session expired")
		return nil
	}
	if err != nil {
		h.failInternal(w, r, err)
		return nil
	}
	u, err := h.userByID(ctx, userID)
	if err != nil {
		h.failInternal(w, r, err)
		return nil
	}
	if u == nil {
		h.fail(w, r, http.StatusUnauthorized, "User not found")
		return nil
	}
	if u.banned {
		h.fail(w, r, http.StatusUnauthorized, "Account disabled")
		return nil
	}
	return u
}

// viewerOrNull implements PHP viewerOrNull(): nil for anonymous/expired/banned.
func (h *handler) viewerOrNull(r *http.Request) *userRow {
	token := h.bearerToken(r)
	if token == "" {
		return nil
	}
	ctx := r.Context()
	var userID string
	var valid int
	if err := h.db.QueryRowContext(ctx,
		"SELECT user_id, (expires_at > UTC_TIMESTAMP(3)) FROM sessions WHERE token_hash = ?",
		tokenHash(token)).Scan(&userID, &valid); err != nil {
		return nil
	}
	if valid == 0 {
		return nil
	}
	u, err := h.userByID(ctx, userID)
	if err != nil || u == nil || u.banned {
		return nil
	}
	return u
}

func (h *handler) issueToken(ctx context.Context, uid string) (string, error) {
	token := randomHex(32)
	expires := time.Now().UTC().Add(time.Duration(sessionTTLSeconds) * time.Second)
	_, err := h.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		 VALUES (?, ?, ?, UTC_TIMESTAMP(3))`,
		tokenHash(token), uid, expires.Format("2006-01-02 15:04:05.000"))
	if err != nil {
		return "", err
	}
	return token, nil
}

func hashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	s := string(b)
	// PHP password_hash() emits $2y$; keep the database portable between the
	// PHP and Go backends.
	if strings.HasPrefix(s, "$2a$") {
		s = "$2y$" + s[4:]
	}
	return s, nil
}

func verifyPassword(hash, pw string) bool {
	if hash == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

func isDuplicateKey(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}

// ---------------------------------------------------------------------------
// misc helpers shared by handlers
// ---------------------------------------------------------------------------

func (h *handler) avatarsDir() string { return filepath.Join(h.dataDir, "accounts", "avatars") }
func (h *handler) voiceDir() string   { return filepath.Join(h.dataDir, "accounts", "voice") }

func (h *handler) writeFileAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func (h *handler) updateUserField(ctx context.Context, uid, column string, value any) error {
	_, err := h.db.ExecContext(ctx, "UPDATE users SET "+column+" = ? WHERE uid = ?", value, uid)
	return err
}

func parsePageInt(v string, def int) int {
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func (h *handler) isUserOnline(u *userRow) bool {
	if u == nil || u.lastActiveUnix <= 0 {
		return false
	}
	return time.Now().Unix()-u.lastActiveUnix < 90
}

func fmtInt(v int) string { return strconv.Itoa(v) }
