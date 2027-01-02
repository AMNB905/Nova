package accounts

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// 回忆坐标（0.9.28）：只统计 2027-01-02 上线之后真实记录过播放次数与首次播放时刻的桶，
// 不拿旧版听歌时长或 history 次数做近似，避免展示「假数据」。
// 红心时间、全站对比、个人曲库排名也全部基于上线后的真实记录。

// songMemoryEpochMs 是回忆坐标的起点：2027-01-02 00:00:00（北京时间）。
var songMemoryEpochMs = time.Date(2027, time.January, 2, 0, 0, 0, 0, time.FixedZone("CST", 8*60*60)).UnixMilli()

type songMemoryRow struct {
	DayKey        string
	Hour          int
	Title         string
	Artist        string
	Album         string
	CoverURL      string
	DurationMs    int64
	LastPlayedAt  int64
	PlayCount     int
	FirstPlayedAt int64
}

type songMemorySummary struct {
	Title             string
	Artist            string
	Album             string
	CoverURL          string
	FirstPlayedAt     int64
	LastPlayedAt      int64
	PlayCount         int
	TotalListenMs     int64
	PlayDays          int
	LongestStreakDays int
	BestDay           string
	BestDayPlays      int
	BestDayListenMs   int64
	FavoriteHourStart int
}

func splitSongMemoryKey(songKey string) (string, string) {
	if sep := strings.IndexByte(songKey, ':'); sep > 0 {
		return songKey[:sep], songKey[sep+1:]
	}
	return "qq", songKey
}

// summarizeSongMemory 只汇总真实记录过播放次数与首次播放时刻、且不早于上线日的桶；
// 没有任何新记录时返回空摘要，不拿旧版时长或 history 全量数据做近似。
func summarizeSongMemory(rows []songMemoryRow) songMemorySummary {
	var out songMemorySummary
	type dayAgg struct {
		plays int
		ms    int64
	}
	days := map[string]*dayAgg{}
	var hourPlays [24]int
	minFirst := int64(0)
	maxLast := int64(0)
	metaChosenAt := int64(-1)

	for _, row := range rows {
		if row.PlayCount <= 0 || row.FirstPlayedAt < songMemoryEpochMs {
			continue
		}
		if row.Title != "" || row.Artist != "" || row.CoverURL != "" {
			if row.LastPlayedAt >= metaChosenAt {
				metaChosenAt = row.LastPlayedAt
				out.Title = row.Title
				out.Artist = row.Artist
				out.Album = row.Album
				out.CoverURL = row.CoverURL
			}
		}
		out.TotalListenMs += row.DurationMs
		out.PlayCount += row.PlayCount
		if row.LastPlayedAt > maxLast {
			maxLast = row.LastPlayedAt
		}
		if minFirst == 0 || row.FirstPlayedAt < minFirst {
			minFirst = row.FirstPlayedAt
		}
		if days[row.DayKey] == nil {
			days[row.DayKey] = &dayAgg{}
		}
		days[row.DayKey].plays += row.PlayCount
		days[row.DayKey].ms += row.DurationMs
		if row.Hour >= 0 && row.Hour < 24 {
			hourPlays[row.Hour] += row.PlayCount
		}
	}
	if out.PlayCount <= 0 {
		return songMemorySummary{}
	}
	out.PlayDays = len(days)
	out.FirstPlayedAt = minFirst
	out.LastPlayedAt = maxLast

	// 播放最多的一天：按次数，次数相同则按当天收听时长，再相同取更早一天。
	keys := make([]string, 0, len(days))
	for day := range days {
		keys = append(keys, day)
	}
	sort.Strings(keys)
	for _, day := range keys {
		agg := days[day]
		better := out.BestDay == ""
		if !better {
			better = agg.plays > out.BestDayPlays ||
				(agg.plays == out.BestDayPlays && agg.ms > out.BestDayListenMs)
		}
		if better {
			out.BestDay = day
			out.BestDayPlays = agg.plays
			out.BestDayListenMs = agg.ms
		}
	}

	// 最长连续天数：按 dayKey 去重排序后数连续日期。
	streak := 0
	var prev time.Time
	for i, day := range keys {
		cur, err := time.Parse("2006-01-02", day)
		if err != nil {
			continue
		}
		if i > 0 && int(cur.Sub(prev).Hours()/24) == 1 {
			streak++
		} else {
			streak = 1
		}
		prev = cur
		if streak > out.LongestStreakDays {
			out.LongestStreakDays = streak
		}
	}

	// 常听时间：连续 3 个小时窗口内播放次数最集中的时段，0..21 点起算。
	bestStart, bestScore := 0, -1
	for start := 0; start <= 21; start++ {
		plays := 0
		for h := start; h < start+3; h++ {
			plays += hourPlays[h]
		}
		if plays > bestScore {
			bestScore = plays
			bestStart = start
		}
	}
	out.FavoriteHourStart = bestStart
	return out
}

func (h *handler) handleSongMemory(w http.ResponseWriter, r *http.Request) {
	u := h.requireUser(w, r)
	if u == nil {
		return
	}
	songKey := strings.TrimSpace(r.URL.Query().Get("songKey"))
	if songKey == "" {
		if body, ok := h.readBody(w, r); ok {
			songKey = strings.TrimSpace(str(body, "songKey"))
		}
	}
	if songKey == "" {
		h.fail(w, r, http.StatusBadRequest, "songKey required")
		return
	}
	if len([]rune(songKey)) > 255 {
		songKey = string([]rune(songKey)[:255])
	}
	source, songID := splitSongMemoryKey(songKey)
	ctx := r.Context()

	rows, err := h.db.QueryContext(ctx,
		`SELECT day_key, hour, title, artist, album, cover_url, duration_ms, last_played_at, play_count, first_played_at
		   FROM listen_stats
		  WHERE uid = ? AND song_key = ? AND play_count > 0 AND first_played_at >= ?
		  ORDER BY day_key, hour`, u.uid, songKey, songMemoryEpochMs)
	if err != nil {
		h.failInternal(w, r, err)
		return
	}
	items := make([]songMemoryRow, 0)
	for rows.Next() {
		var row songMemoryRow
		if err := rows.Scan(&row.DayKey, &row.Hour, &row.Title, &row.Artist, &row.Album,
			&row.CoverURL, &row.DurationMs, &row.LastPlayedAt, &row.PlayCount, &row.FirstPlayedAt); err != nil {
			rows.Close()
			h.failInternal(w, r, err)
			return
		}
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		h.failInternal(w, r, err)
		return
	}
	rows.Close()

	summary := summarizeSongMemory(items)
	hasMemory := summary.PlayCount > 0
	liked, likedAt := h.songFavoriteMemory(ctx, u.uid, source, songID)
	beatPercent := 0
	playRank, totalSongs := 0, 0
	if hasMemory {
		beatPercent = h.songBeatPercent(ctx, u.uid, songKey, summary.PlayCount)
		playRank, totalSongs = h.songPlayRank(ctx, u.uid, summary.PlayCount)
	}

	h.ok(w, r, map[string]any{
		"songKey":           songKey,
		"hasMemory":         hasMemory,
		"title":             summary.Title,
		"artist":            summary.Artist,
		"album":             summary.Album,
		"coverUrl":          summary.CoverURL,
		"firstPlayedAt":     summary.FirstPlayedAt,
		"lastPlayedAt":      summary.LastPlayedAt,
		"playCount":         summary.PlayCount,
		"totalListenMs":     summary.TotalListenMs,
		"playDays":          summary.PlayDays,
		"longestStreakDays": summary.LongestStreakDays,
		"bestDay":           summary.BestDay,
		"bestDayPlays":      summary.BestDayPlays,
		"bestDayListenMs":   summary.BestDayListenMs,
		"favoriteHourStart": summary.FavoriteHourStart,
		"liked":             liked,
		"likedAt":           likedAt,
		"beatPercent":       beatPercent,
		"playRank":          playRank,
		"totalSongs":        totalSongs,
	})
}

func (h *handler) songFavoriteMemory(ctx context.Context, uid, source, songID string) (bool, int64) {
	var raw string
	if err := h.db.QueryRowContext(ctx,
		`SELECT song FROM favorites WHERE uid = ? AND source = ? AND song_id = ? LIMIT 1`,
		uid, source, songID).Scan(&raw); err != nil {
		return false, 0
	}
	var song map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&song); err != nil {
		return true, 0
	}
	addedAt := jsonInt64(song["addedAt"])
	if addedAt < songMemoryEpochMs {
		// 上线前的收藏仍然算已点亮红心，但红心时间从今天之后重新记录，不展示旧日期。
		addedAt = 0
	}
	return true, addedAt
}

// songBeatPercent 基于上线后所有用户的真实播放次数，计算当前用户在全站听友中的超越比例。
// 没有可比对象时返回 0 让客户端隐藏。
func (h *handler) songBeatPercent(ctx context.Context, uid, songKey string, playCount int) int {
	if playCount <= 0 {
		return 0
	}
	var total, less int
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN plays < ? THEN 1 ELSE 0 END), 0)
		   FROM (
		       SELECT uid, SUM(play_count) AS plays
		         FROM listen_stats
		        WHERE song_key = ? AND play_count > 0 AND first_played_at >= ? AND uid <> ?
		        GROUP BY uid
		   ) t`,
		playCount, songKey, songMemoryEpochMs, uid).Scan(&total, &less); err != nil || total <= 0 || less <= 0 {
		return 0
	}
	percent := int(math.Round(float64(less) * 100 / float64(total)))
	if percent >= 100 {
		percent = 99
	}
	if percent < 1 {
		percent = 1
	}
	return percent
}

// songPlayRank 基于上线后的真实记录，计算这首歌在当前用户曲库里的播放次数排名。
func (h *handler) songPlayRank(ctx context.Context, uid string, playCount int) (int, int) {
	var totalSongs, greater int
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN plays > ? THEN 1 ELSE 0 END), 0)
		   FROM (
		       SELECT song_key, SUM(play_count) AS plays
		         FROM listen_stats
		        WHERE uid = ? AND play_count > 0 AND first_played_at >= ?
		        GROUP BY song_key
		   ) t`,
		playCount, uid, songMemoryEpochMs).Scan(&totalSongs, &greater); err != nil || totalSongs <= 0 {
		return 0, 0
	}
	return greater + 1, totalSongs
}
