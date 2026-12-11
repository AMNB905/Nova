package accounts

import (
	"context"
	"sort"
	"strings"
	"time"
)

func (h *handler) countQuery(ctx context.Context, query string, args ...any) (int, error) {
	var n int
	err := h.db.QueryRowContext(ctx, query, args...).Scan(&n)
	return n, err
}

// friendStatus ports PHP friendStatusOf(): self / friends / pending_out /
// pending_in / none.
func (h *handler) friendStatus(ctx context.Context, viewerUID, targetUID string) string {
	if viewerUID == targetUID {
		return "self"
	}
	if viewerUID == "" {
		return "none"
	}
	var friends, outgoing, incoming int
	if err := h.db.QueryRowContext(ctx,
		`SELECT
			(SELECT COUNT(*) FROM friendships WHERE uid = ? AND friend_uid = ?),
			(SELECT COUNT(*) FROM friend_requests WHERE to_uid = ? AND from_uid = ?),
			(SELECT COUNT(*) FROM friend_requests WHERE to_uid = ? AND from_uid = ?)`,
		viewerUID, targetUID, targetUID, viewerUID, viewerUID, targetUID).Scan(&friends, &outgoing, &incoming); err != nil {
		return "none"
	}
	if friends > 0 {
		return "friends"
	}
	if outgoing > 0 {
		return "pending_out"
	}
	if incoming > 0 {
		return "pending_in"
	}
	return "none"
}

func (h *handler) areFriends(ctx context.Context, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	var n int
	err := h.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM friendships WHERE uid = ? AND friend_uid = ?", a, b).Scan(&n)
	return n > 0, err
}

// displayNickname mirrors PHP's `$u['nickname'] ?? $u['username']`: an empty
// stored nickname falls back to the username.
func displayNickname(u *userRow) string {
	if u == nil {
		return ""
	}
	if u.nickname != "" {
		return u.nickname
	}
	return u.username
}

func (h *handler) userSummary(u *userRow) map[string]any {
	nickname := u.nickname
	if nickname == "" {
		nickname = u.username
	}
	emoji := u.statusEmoji
	if emoji == "" {
		emoji = "🎧"
	}
	theme := u.profileTheme
	if theme == "" {
		theme = "aurora"
	}
	return map[string]any{
		"id":          u.uid,
		"username":    u.username,
		"nickname":    nickname,
		"avatar":      u.avatar,
		"statusEmoji": emoji,
		"statusText":  u.statusText,
		// 正在听也带上：好友列表要能直接画「正在听《歌名》」，不用再逐个人拉主页
		"statusCover":  u.statusCover,
		"statusSong":   u.statusSong,
		"statusLyric":  u.statusLyric,
		"profileTheme": theme,
		"online":       h.isUserOnline(u),
		"lastActiveAt": lastActiveISO(u),
	}
}

func lastActiveISO(u *userRow) string {
	if u.lastActiveUnix <= 0 {
		return ""
	}
	return isoFromUnix(u.lastActiveUnix)
}

type playlistSummary struct {
	id        string
	name      string
	cover     string
	songCount int
	createdAt int
}

// publicUser ports PHP publicUser(); viewer is nil for anonymous requests.
func (h *handler) publicUser(ctx context.Context, u *userRow, viewer *userRow) (map[string]any, error) {
	uid := u.uid

	favoritesCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM favorites WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	playlistsCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM playlists WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	friendsCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM friendships WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	likesCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM likes WHERE target_uid = ?", uid)
	if err != nil {
		return nil, err
	}
	visitsCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM visits WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}

	// Public playlist wall: first 40 library playlists, only public ones.
	type plRow struct {
		id     string
		name   string
		cover  string
		public bool
		meta   map[string]any
	}
	var pls []plRow
	rows, err := h.db.QueryContext(ctx,
		"SELECT id, name, cover, is_public, meta FROM playlists WHERE uid = ? ORDER BY position, id LIMIT 40", uid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p plRow
		var isPublic int
		var metaRaw []byte
		if err := rows.Scan(&p.id, &p.name, &p.cover, &isPublic, &metaRaw); err != nil {
			rows.Close()
			return nil, err
		}
		p.public = isPublic != 0
		p.meta = jsonMap(metaRaw)
		if p.public {
			pls = append(pls, p)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	covers := map[string]string{}
	if len(pls) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(pls)), ",")
		args := make([]any, 0, len(pls)+1)
		args = append(args, uid)
		for _, p := range pls {
			args = append(args, p.id)
		}
		srows, err := h.db.QueryContext(ctx,
			"SELECT playlist_id, song FROM playlist_songs WHERE uid = ? AND playlist_id IN ("+placeholders+") ORDER BY playlist_id, position, song_id",
			args...)
		if err != nil {
			return nil, err
		}
		for srows.Next() {
			var plID string
			var raw []byte
			if err := srows.Scan(&plID, &raw); err != nil {
				srows.Close()
				return nil, err
			}
			sm := jsonMap(raw)
			if sm == nil {
				continue
			}
			if _, ok := covers[plID]; ok {
				continue
			}
			if cover := str(sm, "cover"); cover != "" && validURL(cover) {
				covers[plID] = cover
			}
		}
		if err := srows.Err(); err != nil {
			srows.Close()
			return nil, err
		}
		srows.Close()
	}

	summaries := make([]playlistSummary, 0, len(pls))
	for _, p := range pls {
		songCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM playlist_songs WHERE uid = ? AND playlist_id = ?", uid, p.id)
		if err != nil {
			return nil, err
		}
		cover := p.cover
		if cover == "" || !validURL(cover) {
			if c := covers[p.id]; c != "" {
				cover = c
			}
		}
		summaries = append(summaries, playlistSummary{
			id:        p.id,
			name:      p.name,
			cover:     cover,
			songCount: songCount,
			createdAt: intVal(p.meta["createdAt"]),
		})
	}
	sort.SliceStable(summaries, func(i, j int) bool { return summaries[i].createdAt > summaries[j].createdAt })
	publicPlaylists := make([]any, 0, len(summaries))
	for _, s := range summaries {
		publicPlaylists = append(publicPlaylists, map[string]any{
			"id":        s.id,
			"name":      s.name,
			"cover":     s.cover,
			"songCount": s.songCount,
			"createdAt": s.createdAt,
		})
	}

	viewerUID := ""
	if viewer != nil {
		viewerUID = viewer.uid
	}
	isLiked := false
	if viewer != nil && viewer.uid != uid {
		var n int
		if err := h.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM likes WHERE target_uid = ? AND liker_uid = ?", uid, viewer.uid).Scan(&n); err == nil {
			isLiked = n > 0
		}
	}

	nickname := u.nickname
	if nickname == "" {
		nickname = u.username
	}
	emoji := u.statusEmoji
	if emoji == "" {
		emoji = "🎧"
	}
	theme := u.profileTheme
	if theme == "" {
		theme = "aurora"
	}
	listenID := u.listenID
	if listenID == "" {
		if len(uid) > 12 {
			listenID = uid[:12]
		} else {
			listenID = uid
		}
	}

	// 主页隐私（0.7.81）：在线状态 / 正在听 / 访客记录。
	// 自己看自己永远给真实值；别人（含未登录游客）按开关遮蔽。
	masked := viewer == nil || viewer.uid != uid
	online := h.isUserOnline(u)
	lastActive := lastActiveISO(u)
	songOut, coverOut := u.statusSong, u.statusCover
	visitsOut := visitsCount
	if masked {
		if !u.showOnline {
			online, lastActive = false, ""
		}
		if !u.showNowPlaying {
			songOut, coverOut = "", ""
		}
		if !u.showVisitors {
			visitsOut = 0
		}
	}
	privacy := map[string]any{
		"showOnline":     u.showOnline,
		"showNowPlaying": u.showNowPlaying,
		"showVisitors":   u.showVisitors,
	}

	out := map[string]any{
		"id":              uid,
		"username":        u.username,
		"nickname":        nickname,
		"avatar":          u.avatar,
		"bio":             u.bio,
		"profileTheme":    theme,
		"statusEmoji":     emoji,
		"statusText":      u.statusText,
		"statusCover":     coverOut,
		"statusSong":      songOut,
		"statusLyric":     u.statusLyric,
		"banner":          u.banner,
		"wallpaper":       u.wallpaper,
		"listenId":        listenID,
		"createdAt":       u.createdAtISO,
		"neteaseUid":      u.neteaseUID,
		"neteaseNickname": u.neteaseNick,
		"neteaseAvatar":   u.neteaseAvatar,
		"qqUin":           u.qqUIN,
		"qqNickname":      u.qqNickname,
		"qqAvatar":        u.qqAvatar,
		"stats": map[string]any{
			"favorites": favoritesCount,
			"playlists": playlistsCount,
		},
		"social": map[string]any{
			"friendsCount": friendsCount,
			"likes":        likesCount,
			"visits":       visitsOut,
		},
		"publicPlaylists": publicPlaylists,
		"friendStatus":    h.friendStatus(ctx, viewerUID, uid),
		"online":          online,
		"lastActiveAt":    lastActive,
		"privacy":         privacy,
		"historyPublic":   u.historyPublic,
		"isLiked":         isLiked,
	}
	if masked && u.showVisitors {
		visitors, err := h.visitorsFor(ctx, uid, 12)
		if err != nil {
			return nil, err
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
		out["visitors"] = list
	}
	// Only echo the ordering fields when they exist: the client distinguishes
	// "never set" from "cleared" (PHP unsets the keys on clear).
	if len(u.pinnedKeys) > 0 {
		out["favoritePinnedKeys"] = u.pinnedKeys
	}
	if len(u.customOrder) > 0 {
		out["favoriteCustomOrder"] = u.customOrder
	}
	return out, nil
}

// userSummariesWithStatus loads friend status in bulk for search results.
func (h *handler) summariesWithStatus(ctx context.Context, users []*userRow, viewerUID string) ([]any, error) {
	friends := map[string]bool{}
	outgoing := map[string]bool{}
	incoming := map[string]bool{}
	if viewerUID != "" && len(users) > 0 {
		// 只问这 20 个候选人的关系，不再把「我的全部好友/全部申请」拉一遍。
		ids := make([]any, 0, len(users))
		for _, u := range users {
			ids = append(ids, u.uid)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		queries := []struct {
			query string
			dest  map[string]bool
		}{
			{"SELECT friend_uid FROM friendships WHERE uid = ? AND friend_uid IN (" + placeholders + ")", friends},
			{"SELECT to_uid FROM friend_requests WHERE from_uid = ? AND to_uid IN (" + placeholders + ")", outgoing},
			{"SELECT from_uid FROM friend_requests WHERE to_uid = ? AND from_uid IN (" + placeholders + ")", incoming},
		}
		for _, q := range queries {
			args := append([]any{viewerUID}, ids...)
			rows, err := h.db.QueryContext(ctx, q.query, args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return nil, err
				}
				q.dest[id] = true
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
	}
	items := make([]any, 0, len(users))
	for _, u := range users {
		s := h.userSummary(u)
		status := "none"
		switch {
		case viewerUID == "":
			status = "none"
		case viewerUID == u.uid:
			status = "self"
		case friends[u.uid]:
			status = "friends"
		case outgoing[u.uid]:
			status = "pending_out"
		case incoming[u.uid]:
			status = "pending_in"
		}
		s["friendStatus"] = status
		items = append(items, s)
	}
	return items, nil
}

type visitorRow struct {
	visitorID     string
	visitorName   string
	visitorAvatar string
	time          string
}

func (h *handler) visitorsFor(ctx context.Context, uid string, limit int) ([]visitorRow, error) {
	rows, err := h.db.QueryContext(ctx,
		"SELECT visitor_id, visitor_name, visitor_avatar, time FROM visits WHERE uid = ? ORDER BY updated_at DESC LIMIT ?",
		uid, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []visitorRow
	for rows.Next() {
		var v visitorRow
		if err := rows.Scan(&v.visitorID, &v.visitorName, &v.visitorAvatar, &v.time); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func isoFromUnix(sec int64) string {
	return time.Unix(sec, 0).UTC().Format(isoOffsetLayout)
}
