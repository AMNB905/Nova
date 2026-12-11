package accounts

import (
	"net/http"
	"strings"
)

// handlePrivacySettings 主页隐私开关（0.7.81）。
//
// 三个开关各自独立，缺省的字段保持原值：
//   - showOnline     主页是否显示「在线 / 最近活跃」
//   - showNowPlaying 主页是否显示「正在听」
//   - showVisitors   是否记录我去过谁的主页，以及我能否看到谁来过我这里
func (h *handler) handlePrivacySettings(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	showOnline := boolOrDefault(input, "showOnline", u.showOnline)
	showNowPlaying := boolOrDefault(input, "showNowPlaying", u.showNowPlaying)
	showVisitors := boolOrDefault(input, "showVisitors", u.showVisitors)
	if _, err := h.db.ExecContext(r.Context(),
		`UPDATE users SET show_online = ?, show_now_playing = ?, show_visitors = ? WHERE uid = ?`,
		boolToInt(showOnline), boolToInt(showNowPlaying), boolToInt(showVisitors), u.uid); err != nil {
		h.failInternal(w, r, err)
		return
	}
	u.showOnline, u.showNowPlaying, u.showVisitors = showOnline, showNowPlaying, showVisitors
	// 关掉访客记录时，顺手清掉「我来过谁」的痕迹，别让旧记录继续挂在那儿
	if !showVisitors {
		_, _ = h.db.ExecContext(r.Context(), "DELETE FROM visits WHERE visitor_id = ?", u.uid)
	}
	h.ok(w, r, map[string]any{"privacy": map[string]any{
		"showOnline":     showOnline,
		"showNowPlaying": showNowPlaying,
		"showVisitors":   showVisitors,
	}})
}

// handlePlaylistVisibility 把本地某个歌单设为公开 / 私有（公开后出现在主页）。
// 入参 playlistId 是云端 id（am_<localId>），和 public-profile 里回的一致。
func (h *handler) handlePlaylistVisibility(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	input, ok := h.readBody(w, r)
	if !ok {
		return
	}
	playlistID := strings.TrimSpace(str(input, "playlistId"))
	if playlistID == "" {
		h.fail(w, r, http.StatusBadRequest, "playlistId required")
		return
	}
	public := boolOrDefault(input, "public", false)
	res, err := h.db.ExecContext(r.Context(),
		"UPDATE playlists SET is_public = ? WHERE uid = ? AND id = ?",
		boolToInt(public), u.uid, playlistID)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		// RowsAffected 为 0 也可能是「值本来就一样」，再确认一次歌单是否存在
		var exists int
		if err := h.db.QueryRowContext(r.Context(),
			"SELECT COUNT(*) FROM playlists WHERE uid = ? AND id = ?", u.uid, playlistID).Scan(&exists); err != nil {
			h.failInternal(w, r, err)
			return
		}
		if exists == 0 {
			h.fail(w, r, http.StatusNotFound, "歌单不存在，先同步一次再试")
			return
		}
	}
	h.ok(w, r, map[string]any{"playlistId": playlistID, "public": public})
}

// boolOrDefault 宽容解析 JSON 布尔：true / 1 / "1" / "true" 都算真。
func boolOrDefault(input map[string]any, key string, def bool) bool {
	v, ok := input[key]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "1" || s == "true" || s == "yes"
	case nil:
		return def
	}
	return def
}
