package accounts

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
)

func imageExtFor(mime, filename string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	}
	// Extension fallback: some upload pipelines strip magic bytes detection to
	// application/octet-stream even for valid images.
	if mime == "application/octet-stream" || mime == "text/plain" || mime == "" {
		ext := strings.ToLower(strings.TrimPrefix(fileExt(filename), "."))
		switch ext {
		case "jpg", "jpeg":
			return "jpg"
		case "png":
			return "png"
		case "webp":
			return "webp"
		}
	}
	return ""
}

func fileExt(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i:]
	}
	return ""
}

// videoExtFor 用文件头识别主页封面可用的横屏/视频容器（MP4 / MOV / WebM）。
// 不信任客户端 MIME 与扩展名，避免把任意文件当视频存进公开目录。
func videoExtFor(data []byte) string {
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		if string(data[8:12]) == "qt  " {
			return "mov"
		}
		return "mp4"
	}
	if len(data) >= 4 && data[0] == 0x1a && data[1] == 0x45 && data[2] == 0xdf && data[3] == 0xa3 {
		return "webm"
	}
	return ""
}

// uploadImage ports PHP $uploadImage: auth, size/MIME validation, atomic write
// and URL assembly.
func (h *handler) uploadImage(w http.ResponseWriter, r *http.Request, field, label, maxLabel string, maxBytes int64, prefix, saveErr string) (*userRow, string, bool) {
	u, data, filename, ok := h.readUpload(w, r, field, label, maxLabel, maxBytes)
	if !ok {
		return nil, "", false
	}
	mime := http.DetectContentType(data)
	ext := imageExtFor(mime, filename)
	if ext == "" {
		h.fail(w, r, http.StatusBadRequest, "仅支持 JPG、PNG 或 WebP 图片")
		return nil, "", false
	}
	name := u.uid
	if prefix != "" {
		name += "-" + prefix
	}
	name += "-" + randomHex(6) + "." + ext
	if err := h.writeFileAtomic(h.avatarsDir(), name, data); err != nil {
		h.fail(w, r, http.StatusInternalServerError, saveErr)
		return nil, "", false
	}
	url := h.mediaBase(r) + h.accountBasePath(r) + "/avatars/" + name
	return u, url, true
}

// readUpload 统一处理登录校验、multipart 解析、字段读取和大小上限。
func (h *handler) readUpload(w http.ResponseWriter, r *http.Request, field, label, maxLabel string, maxBytes int64) (*userRow, []byte, string, bool) {
	u := h.requireUser(w, r)
	if u == nil {
		return nil, nil, "", false
	}
	if err := r.ParseMultipartForm(maxBytes + (1 << 20)); err != nil {
		h.fail(w, r, http.StatusBadRequest, label)
		return nil, nil, "", false
	}
	file, header, err := r.FormFile(field)
	if err != nil {
		h.fail(w, r, http.StatusBadRequest, label)
		return nil, nil, "", false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		h.fail(w, r, http.StatusBadRequest, label)
		return nil, nil, "", false
	}
	if len(data) < 1 || int64(len(data)) > maxBytes {
		h.fail(w, r, http.StatusBadRequest, maxLabel)
		return nil, nil, "", false
	}
	return u, data, header.Filename, true
}

// ---------------------------------------------------------------------------
// Image uploads
// ---------------------------------------------------------------------------

func (h *handler) handleAvatar(w http.ResponseWriter, r *http.Request) {
	u, url, ok := h.uploadImage(w, r, "avatar", "请选择头像图片", "头像大小需小于 2MB", 2*1024*1024, "", "头像保存失败")
	if !ok {
		return
	}
	if err := h.updateUserField(r.Context(), u.uid, "avatar", url); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.avatar = url
	data, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"avatar": url, "user": data})
}

const (
	maxBannerImageBytes = 4 << 20
	maxBannerVideoBytes = 20 << 20
)

func (h *handler) handleBanner(w http.ResponseWriter, r *http.Request) {
	u, data, filename, ok := h.readUpload(w, r, "banner", "请选择背景图片或视频", "背景图片需小于 4MB，视频需小于 20MB", maxBannerVideoBytes)
	if !ok {
		return
	}
	ext := videoExtFor(data)
	if ext == "" {
		// 不是视频就按图片走：图片仍保持 4MB 上限，类型按文件头判。
		if int64(len(data)) > maxBannerImageBytes {
			h.fail(w, r, http.StatusBadRequest, "背景图大小需小于 4MB")
			return
		}
		ext = imageExtFor(http.DetectContentType(data), filename)
		if ext == "" {
			h.fail(w, r, http.StatusBadRequest, "仅支持 JPG、PNG、WebP 图片或 MP4、WebM、MOV 视频")
			return
		}
	}
	name := u.uid + "-banner-" + randomHex(6) + "." + ext
	if err := h.writeFileAtomic(h.avatarsDir(), name, data); err != nil {
		h.fail(w, r, http.StatusInternalServerError, "背景图保存失败")
		return
	}
	url := h.mediaBase(r) + h.accountBasePath(r) + "/avatars/" + name
	if err := h.updateUserField(r.Context(), u.uid, "banner", url); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.banner = url
	payload, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"banner": url, "user": payload})
}

func (h *handler) handleWallpaper(w http.ResponseWriter, r *http.Request) {
	u, url, ok := h.uploadImage(w, r, "wallpaper", "请选择背景图片", "背景图大小需小于 6MB", 6*1024*1024, "wallpaper", "背景图保存失败")
	if !ok {
		return
	}
	if err := h.updateUserField(r.Context(), u.uid, "wallpaper", url); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.wallpaper = url
	data, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"wallpaper": url, "user": data})
}

func (h *handler) handlePlaylistCover(w http.ResponseWriter, r *http.Request) {
	_, url, ok := h.uploadImage(w, r, "cover", "请选择封面图片", "封面大小需小于 4MB", 4*1024*1024, "cover", "封面保存失败")
	if !ok {
		return
	}
	h.ok(w, r, map[string]any{"cover": url})
}

// ---------------------------------------------------------------------------
// Source bindings (netease / qq)
// ---------------------------------------------------------------------------

const (
	providerNetease = "netease"
	providerQQ      = "qq"
)

func (h *handler) saveSourceCookie(ctx context.Context, uid, provider, value string) error {
	_, err := h.db.ExecContext(ctx, `INSERT INTO source_cookies (uid, provider, value, updated_at)
		VALUES (?, ?, ?, UTC_TIMESTAMP(3))
		ON DUPLICATE KEY UPDATE value = VALUES(value), updated_at = UTC_TIMESTAMP(3)`, uid, provider, value)
	return err
}

func (h *handler) sourceCookieExists(ctx context.Context, uid, provider string) bool {
	var n int
	if err := h.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM source_cookies WHERE uid = ? AND provider = ?", uid, provider).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

func (h *handler) clearSourceCookie(ctx context.Context, uid, provider string) error {
	_, err := h.db.ExecContext(ctx, "DELETE FROM source_cookies WHERE uid = ? AND provider = ?", uid, provider)
	return err
}

func (h *handler) handleNeteaseBind(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	uid := strings.TrimSpace(str(input, "neteaseUid"))
	nickname := strings.TrimSpace(str(input, "neteaseNickname"))
	avatar := strings.TrimSpace(str(input, "neteaseAvatar"))
	if uid == "" || !digitsOnly(uid) {
		h.fail(w, r, http.StatusBadRequest, "网易云 UID 无效")
		return
	}
	nickname = truncRunes(nickname, 64)
	if avatar != "" && !validURL(avatar) {
		h.fail(w, r, http.StatusBadRequest, "头像地址无效")
		return
	}
	if _, err := h.db.ExecContext(r.Context(),
		`UPDATE users SET netease_uid = ?, netease_nickname = ?, netease_avatar = ? WHERE uid = ?`,
		uid, nickname, avatar, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.neteaseUID, u.neteaseNick, u.neteaseAvatar = uid, nickname, avatar
	data, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

func (h *handler) handleNeteaseUnbind(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	ctx := r.Context()
	if _, err := h.db.ExecContext(ctx,
		`UPDATE users SET netease_uid = '', netease_nickname = '', netease_avatar = '' WHERE uid = ?`, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	_ = h.clearSourceCookie(ctx, u.uid, providerNetease)
	u.neteaseUID, u.neteaseNick, u.neteaseAvatar = "", "", ""
	data, err := h.publicUser(ctx, u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

func (h *handler) handleNeteaseCookieSave(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	cookie := strings.TrimSpace(str(input, "cookie"))
	if cookie == "" || !strings.Contains(strings.ToUpper(cookie), "MUSIC_U=") {
		h.fail(w, r, http.StatusBadRequest, "Cookie 无效（缺少 MUSIC_U）")
		return
	}
	if len(cookie) > 8192 {
		h.fail(w, r, http.StatusRequestEntityTooLarge, "Cookie too large")
		return
	}
	if err := h.saveSourceCookie(r.Context(), u.uid, providerNetease, string(jsonBytes(map[string]any{"cookie": cookie}))); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"saved": true})
}

func (h *handler) handleNeteaseCookieClear(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	if err := h.clearSourceCookie(r.Context(), u.uid, providerNetease); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"cleared": true})
}

func (h *handler) handleQQBind(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	uin := strings.TrimSpace(str(input, "qqUin"))
	nickname := strings.TrimSpace(str(input, "qqNickname"))
	avatar := strings.TrimSpace(str(input, "qqAvatar"))
	if uin != "" && !digitsOnly(uin) {
		h.fail(w, r, http.StatusBadRequest, "QQ 号无效")
		return
	}
	nickname = truncRunes(nickname, 64)
	if avatar != "" && !validURL(avatar) {
		h.fail(w, r, http.StatusBadRequest, "头像地址无效")
		return
	}
	if _, err := h.db.ExecContext(r.Context(),
		`UPDATE users SET qq_uin = ?, qq_nickname = ?, qq_avatar = ? WHERE uid = ?`,
		uin, nickname, avatar, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.qqUIN, u.qqNickname, u.qqAvatar = uin, nickname, avatar
	data, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

func (h *handler) handleQQUnbind(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	ctx := r.Context()
	if _, err := h.db.ExecContext(ctx,
		`UPDATE users SET qq_uin = '', qq_nickname = '', qq_avatar = '' WHERE uid = ?`, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	_ = h.clearSourceCookie(ctx, u.uid, providerQQ)
	u.qqUIN, u.qqNickname, u.qqAvatar = "", "", ""
	data, err := h.publicUser(ctx, u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

var qqUinRe = regexp.MustCompile(`(^|;\s*)(uin|wxuin)=[^;]+`)

func (h *handler) handleQQCookieSave(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	cookie := strings.TrimSpace(str(input, "cookie"))
	clean := map[string]string{}
	if m := asMap(input["cookiesMap"]); m != nil {
		for k, v := range m {
			kk := strings.TrimSpace(k)
			vv := strings.TrimSpace(phpString(v))
			if kk != "" && vv != "" {
				clean[kk] = vv
			}
		}
	}
	hasKey := clean["qqmusic_key"] != "" || strings.Contains(strings.ToLower(cookie), "qqmusic_key=")
	hasUin := clean["uin"] != "" || clean["wxuin"] != "" || qqUinRe.MatchString(cookie)
	if cookie == "" && len(clean) == 0 {
		h.fail(w, r, http.StatusBadRequest, "Cookie 为空")
		return
	}
	if !hasKey {
		h.fail(w, r, http.StatusBadRequest, "Cookie 无效（缺少 qqmusic_key）")
		return
	}
	if !hasUin {
		h.fail(w, r, http.StatusBadRequest, "Cookie 无效（缺少 uin / wxuin）")
		return
	}
	if len(cookie) > 16384 {
		h.fail(w, r, http.StatusRequestEntityTooLarge, "Cookie too large")
		return
	}
	value := map[string]any{"cookie": cookie, "cookies": clean}
	if err := h.saveSourceCookie(r.Context(), u.uid, providerQQ, string(jsonBytes(value))); err != nil {
		h.failInternal(w, r, err)
		return
	}
	uin := clean["uin"]
	if uin == "" {
		uin = clean["wxuin"]
	}
	h.ok(w, r, map[string]any{"saved": true, "uin": uin})
}

func (h *handler) handleQQCookieClear(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	if err := h.clearSourceCookie(r.Context(), u.uid, providerQQ); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"cleared": true})
}

// ---------------------------------------------------------------------------
// "I like" ordering preferences
// ---------------------------------------------------------------------------

func (h *handler) handleFavoriteOrder(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	for _, field := range []string{"favoritePinnedKeys", "favoriteCustomOrder"} {
		if _, present := input[field]; !present {
			continue
		}
		keys := normalizeSongKeys(stringsFromAny(input[field]))
		column := "favorite_pinned_keys"
		if field == "favoriteCustomOrder" {
			column = "favorite_custom_order"
		}
		if _, err := h.db.ExecContext(ctx, "UPDATE users SET "+column+" = ? WHERE uid = ?", encodeKeyArray(keys), u.uid); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if column == "favorite_pinned_keys" {
			u.pinnedKeys = keys
		} else {
			u.customOrder = keys
		}
	}
	data, err := h.publicUser(ctx, u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

// ---------------------------------------------------------------------------
// Profile / me / heartbeat / public profile / status
// ---------------------------------------------------------------------------

func (h *handler) handleProfile(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	// 按字段覆盖：没带上的字段保持库里原值（App 只提交改动的字段）。
	nickname := strings.TrimSpace(valueOrString(input, "nickname", u.nickname))
	avatar := strings.TrimSpace(valueOrString(input, "avatar", u.avatar))
	bio := strings.TrimSpace(valueOrString(input, "bio", u.bio))
	theme := strings.TrimSpace(valueOrString(input, "profileTheme", u.profileTheme))
	if theme == "" {
		theme = "aurora"
	}
	emoji := strings.TrimSpace(valueOrString(input, "statusEmoji", u.statusEmoji))
	if emoji == "" {
		emoji = "🎧"
	}
	statusText := strings.TrimSpace(valueOrString(input, "statusText", u.statusText))
	statusCover := strings.TrimSpace(valueOrString(input, "statusCover", u.statusCover))
	statusSong := strings.TrimSpace(valueOrString(input, "statusSong", u.statusSong))
	statusLyric := strings.TrimSpace(valueOrString(input, "statusLyric", u.statusLyric))
	banner := strings.TrimSpace(valueOrString(input, "banner", u.banner))
	wallpaper := strings.TrimSpace(valueOrString(input, "wallpaper", u.wallpaper))

	switch theme {
	case "aurora", "sunset", "ocean", "forest", "mono":
	default:
		theme = "aurora"
	}
	switch emoji {
	case "🎧", "🎵", "🎸", "🌙", "✨", "🔥", "🌊", "💜":
	default:
		emoji = "🎧"
	}
	if runeLen(nickname) < 2 || runeLen(nickname) > 24 {
		h.fail(w, r, http.StatusBadRequest, "昵称需为 2-24 个字符")
		return
	}
	if runeLen(bio) > 120 {
		h.fail(w, r, http.StatusBadRequest, "签名不能超过 120 个字符")
		return
	}
	if runeLen(statusText) > 40 {
		h.fail(w, r, http.StatusBadRequest, "音乐状态不能超过 40 个字符")
		return
	}
	if avatar != "" && !validURL(avatar) {
		h.fail(w, r, http.StatusBadRequest, "头像地址无效")
		return
	}
	if banner != "" && !validURL(banner) {
		h.fail(w, r, http.StatusBadRequest, "背景图地址无效")
		return
	}
	if wallpaper != "" && !validURL(wallpaper) {
		h.fail(w, r, http.StatusBadRequest, "背景图地址无效")
		return
	}
	if _, err := h.db.ExecContext(r.Context(),
		`UPDATE users SET nickname = ?, avatar = ?, bio = ?, profile_theme = ?, status_emoji = ?,
			status_text = ?, status_cover = ?, status_song = ?, status_lyric = ?, banner = ?, wallpaper = ?
		 WHERE uid = ?`,
		nickname, avatar, bio, theme, emoji, statusText, statusCover, statusSong, statusLyric, banner, wallpaper, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.nickname, u.avatar, u.bio, u.profileTheme = nickname, avatar, bio, theme
	u.statusEmoji, u.statusText, u.statusCover, u.statusSong, u.statusLyric = emoji, statusText, statusCover, statusSong, statusLyric
	u.banner, u.wallpaper = banner, wallpaper
	data, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

func valueOrString(input map[string]any, key, def string) string {
	if v, ok := input[key]; ok {
		return phpString(v)
	}
	return def
}

func (h *handler) handleMe(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	ctx := r.Context()
	data, err := h.publicUser(ctx, u, u)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	visitors, err := h.visitorsFor(ctx, u.uid, 50)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	list := make([]any, 0, len(visitors))
	for _, v := range visitors {
		list = append(list, map[string]any{
			"visitorId":     v.visitorID,
			"visitorName":   v.visitorName,
			"visitorAvatar": v.visitorAvatar,
			"time":          v.time,
		})
	}
	data["visitors"] = list
	data["neteaseCookieSaved"] = h.sourceCookieExists(ctx, u.uid, providerNetease)
	data["qqCookieSaved"] = h.sourceCookieExists(ctx, u.uid, providerQQ)
	h.ok(w, r, map[string]any{"user": data})
}

func (h *handler) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	if _, err := h.db.ExecContext(r.Context(), "UPDATE users SET last_active_at = UTC_TIMESTAMP(3) WHERE uid = ?", u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"online": true})
}

func (h *handler) handlePublicProfile(w http.ResponseWriter, r *http.Request) {
	username := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("username")))
	if username == "" {
		h.fail(w, r, http.StatusBadRequest, "Username required")
		return
	}
	ctx := r.Context()
	user, err := h.userByUsername(ctx, username)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if user == nil {
		h.fail(w, r, http.StatusNotFound, "User not found")
		return
	}
	viewer := h.viewerOrNull(r)
	data, err := h.publicUser(ctx, user, viewer)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}

func (h *handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	text := strings.TrimSpace(str(input, "statusText"))
	cover := strings.TrimSpace(str(input, "statusCover"))
	song := strings.TrimSpace(str(input, "statusSong"))
	lyric := strings.TrimSpace(str(input, "statusLyric"))
	if runeLen(text) > 40 {
		h.fail(w, r, http.StatusBadRequest, "音乐状态不能超过 40 个字符")
		return
	}
	if runeLen(lyric) > 100 {
		h.fail(w, r, http.StatusBadRequest, "歌词不能超过 100 个字符")
		return
	}
	if cover != "" && !validURL(cover) {
		h.fail(w, r, http.StatusBadRequest, "状态封面地址无效")
		return
	}
	if _, err := h.db.ExecContext(r.Context(),
		`UPDATE users SET status_text = ?, status_cover = ?, status_song = ?, status_lyric = ? WHERE uid = ?`,
		text, cover, song, lyric, u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.statusText, u.statusCover, u.statusSong, u.statusLyric = text, cover, song, lyric
	data, err := h.publicUser(r.Context(), u, nil)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, map[string]any{"user": data})
}
