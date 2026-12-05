package accounts

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
)

// 听歌成就（0.7.44 从 Node 版 social.js 整体搬过来）。
//
// App 的「听歌成就」区从 0.7.35 起就一直调 profile-stats / profile-stats-public，
// 但 Go 版账户服务当初只搬了 history 读写，没搬这两个口子，导致成就区一直报
// 「成就加载失败」。这里把徽章口径、Top 榜单和公开开关的语义按 Node 原样对齐：
//   - 数据全部来自本机 MySQL（history / history_totals / favorites / playlists /
//     friendships / visits / likes），不读 JSON 文件，因此在产线上天然是多端一致的；
//   - 对方关闭「公开听歌成就」时，listen 返回 null、徽章与榜单返回空数组，
//     只留 counts（和 Node 一致，好友仍能看到基础社交计数）。

type achievementBadge struct {
	ID    string
	Emoji string
	Name  string
	Desc  string
	Field string
	Value int
}

type badgeSpec struct {
	id     string
	emoji  string
	name   string
	desc   string
	target int
	field  string
}

var badgeSpecs = []badgeSpec{
	{id: "first", emoji: "🌱", name: "初听", desc: "播放第一首歌", target: 1, field: "playCount"},
	{id: "songs100", emoji: "📀", name: "百曲藏家", desc: "听过 100 首不同的歌", target: 100, field: "totalSongs"},
	{id: "songs500", emoji: "💿", name: "曲库猎人", desc: "听过 500 首不同的歌", target: 500, field: "totalSongs"},
	{id: "plays1000", emoji: "🎧", name: "千曲不倦", desc: "累计播放 1000 次", target: 1000, field: "playCount"},
	{id: "hours10", emoji: "⏱️", name: "十小时", desc: "累计收听 10 小时", target: 10 * 3600, field: "listenSec"},
	{id: "hours100", emoji: "🌙", name: "百小时", desc: "累计收听 100 小时", target: 100 * 3600, field: "listenSec"},
	{id: "fav50", emoji: "💜", name: "收藏家", desc: "收藏 50 首歌", target: 50, field: "favorites"},
	{id: "pl5", emoji: "🗂️", name: "歌单匠", desc: "创建 5 个歌单", target: 5, field: "playlists"},
	{id: "friends10", emoji: "🤝", name: "社交达人", desc: "拥有 10 位好友", target: 10, field: "friendsCount"},
	{id: "visitors100", emoji: "🔥", name: "人气主页", desc: "主页被访问 100 次", target: 100, field: "visits"},
	{id: "days30", emoji: "🎂", name: "满月", desc: "加入 Nova 满 30 天", target: 30, field: "days"},
}

func daysSince(iso string) int {
	iso = strings.TrimSpace(iso)
	if iso == "" {
		return 0
	}
	at, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return 0
	}
	days := int(time.Since(at).Hours() / 24)
	if days < 0 {
		return 0
	}
	return days
}

// buildStats 汇总一个人的成就数据（本人 / 他人共用）。
func (h *handler) buildStats(ctx context.Context, u *userRow) (map[string]any, error) {
	uid := u.uid
	totalSongs, playCount, listenSec, err := h.historyTotals(ctx, uid)
	if err != nil {
		return nil, err
	}
	favorites, err := h.countQuery(ctx, "SELECT COUNT(*) FROM favorites WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	playlists, err := h.countQuery(ctx, "SELECT COUNT(*) FROM playlists WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	friendsCount, err := h.countQuery(ctx, "SELECT COUNT(*) FROM friendships WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	visits, err := h.countQuery(ctx, "SELECT COUNT(*) FROM visits WHERE uid = ?", uid)
	if err != nil {
		return nil, err
	}
	likes, err := h.countQuery(ctx, "SELECT COUNT(*) FROM likes WHERE target_uid = ?", uid)
	if err != nil {
		return nil, err
	}

	days := daysSince(u.createdAtISO)
	counts := map[string]any{
		"playCount":    playCount,
		"listenSec":    listenSec,
		"totalSongs":   totalSongs,
		"favorites":    favorites,
		"playlists":    playlists,
		"friendsCount": friendsCount,
		"visits":       visits,
		"likes":        likes,
		"days":         days,
	}
	number := func(key string) int {
		switch key {
		case "playCount":
			return int(playCount)
		case "listenSec":
			return int(listenSec)
		case "totalSongs":
			return totalSongs
		case "favorites":
			return favorites
		case "playlists":
			return playlists
		case "friendsCount":
			return friendsCount
		case "visits":
			return visits
		case "likes":
			return likes
		case "days":
			return days
		}
		return 0
	}

	badges := make([]any, 0, len(badgeSpecs))
	unlocked := 0
	for _, b := range badgeSpecs {
		value := number(b.field)
		unlockedThis := value >= b.target
		if unlockedThis {
			unlocked++
		}
		progress := 1.0
		if b.target > 0 {
			progress = float64(value) / float64(b.target)
			if progress > 1 {
				progress = 1
			}
		}
		badges = append(badges, map[string]any{
			"id":       b.id,
			"emoji":    b.emoji,
			"name":     b.name,
			"desc":     b.desc,
			"target":   b.target,
			"value":    value,
			"unlocked": unlockedThis,
			"progress": progress,
		})
	}

	// Top 单曲：播放次数前 6（history 的 count 是权威累计）。
	topSongs := make([]any, 0, 6)
	rows, err := h.db.QueryContext(ctx,
		"SELECT "+historyEntryColumns+" FROM history WHERE uid = ? ORDER BY play_count DESC, source ASC, song_id ASC LIMIT 6", uid)
	if err != nil {
		return nil, err
	}
	entries, err := scanHistoryRows(rows)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		topSongs = append(topSongs, map[string]any{
			"source": e.source, "id": e.id, "name": e.name, "artist": e.artist,
			"album": e.album, "cover": e.cover, "duration": e.duration, "count": e.playCount,
		})
	}

	// Top 歌手：按累计收听时长排，其次播放次数（与 Node 的排序口径一致）。
	type artistAgg struct {
		artist    string
		count     int64
		listenSec int64
	}
	agg := map[string]*artistAgg{}
	arows, err := h.db.QueryContext(ctx,
		"SELECT artist, COALESCE(SUM(play_count),0), COALESCE(SUM(listen_sec),0) FROM history WHERE uid = ? GROUP BY artist", uid)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		var artist string
		var c, sec int64
		if err := arows.Scan(&artist, &c, &sec); err != nil {
			arows.Close()
			return nil, err
		}
		artist = strings.TrimSpace(artist)
		if artist == "" {
			continue
		}
		cur := agg[artist]
		if cur == nil {
			cur = &artistAgg{artist: artist}
			agg[artist] = cur
		}
		cur.count += c
		cur.listenSec += sec
	}
	if err := arows.Err(); err != nil {
		arows.Close()
		return nil, err
	}
	arows.Close()
	artists := make([]*artistAgg, 0, len(agg))
	for _, a := range agg {
		artists = append(artists, a)
	}
	sort.SliceStable(artists, func(i, j int) bool {
		if artists[i].listenSec != artists[j].listenSec {
			return artists[i].listenSec > artists[j].listenSec
		}
		return artists[i].count > artists[j].count
	})
	if len(artists) > 6 {
		artists = artists[:6]
	}
	topArtists := make([]any, 0, len(artists))
	for _, a := range artists {
		topArtists = append(topArtists, map[string]any{
			"artist": a.artist, "count": a.count, "listenSec": a.listenSec,
		})
	}

	return map[string]any{
		"listen": map[string]any{
			"playCount":  playCount,
			"listenSec":  listenSec,
			"totalSongs": totalSongs,
		},
		"counts":        counts,
		"badges":        badges,
		"unlockedCount": unlocked,
		"topSongs":      topSongs,
		"topArtists":    topArtists,
		"historyPublic": u.historyPublic,
	}, nil
}

// handleProfileStats 我的听歌成就（本人）。
func (h *handler) handleProfileStats(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	stats, err := h.buildStats(r.Context(), u)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	h.ok(w, r, stats)
}

// handleProfileStatsPublic 他人听歌成就（按对方 historyPublic 放行）。
func (h *handler) handleProfileStatsPublic(w http.ResponseWriter, r *http.Request) {
	username := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("username")))
	if username == "" {
		h.fail(w, r, http.StatusBadRequest, "Username required")
		return
	}
	user, err := h.userByUsername(r.Context(), username)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if user == nil {
		h.fail(w, r, http.StatusNotFound, "User not found")
		return
	}
	stats, err := h.buildStats(r.Context(), user)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	if !user.historyPublic {
		h.ok(w, r, map[string]any{
			"historyPublic": false,
			"badges":        []any{},
			"topSongs":      []any{},
			"topArtists":    []any{},
			"listen":        nil,
			"counts":        stats["counts"],
		})
		return
	}
	h.ok(w, r, stats)
}
