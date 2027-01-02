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

// 回忆坐标（0.9.28）：把某首歌的首次播放、累计播放、最常播放的一天、
// 红心时间、常听时段、最长连续天数等整理成一条可云端恢复的记录。
// 明细来自 listen_stats（同步桶）+ favorites（红心时间）+ history（全站对比兜底）。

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

type songMemoryHistory struct {
	PlayCount int
	ListenSec int64
	LastAt    int64
	Name      string
	Artist    string
	Album     string
	Cover     string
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

func dayKeyEpochMs(dayKey string, hour int) int64 {
	if hour < 0 || hour > 23 {
		hour = 0
	}
	t, err := time.Parse("2006-01-02", strings.TrimSpace(dayKey))
	if err != nil {
		return 0
	}
	return t.Add(time.Duration(hour) * time.Hour).UnixMilli()
}

// summarizeSongMemory 汇总一个歌曲桶集合；legacy 没有 play_count/first_played_at 时
// 用 history 的次数兜底，并用最早桶的最后播放时刻近似首次播放时间。
func summarizeSongMemory(rows []songMemoryRow, fallback songMemoryHistory) songMemorySummary {
	var out songMemorySummary
	if len(rows) == 0 {
		out.PlayCount = fallback.PlayCount
		out.TotalListenMs = fallback.ListenSec * 1000
		out.LastPlayedAt = fallback.LastAt
		out.Title = fallback.Name
		out.Artist = fallback.Artist
		out.Album = fallback.Album
		out.CoverURL = fallback.Cover
		if out.PlayCount == 0 && out.TotalListenMs > 0 {
			out.PlayCount = 1
		}
		return out
	}

	type dayAgg struct {
		plays int
		ms    int64
	}
	days := map[string]*dayAgg{}
	var hourPlays [24]int
	var hourMs [24]int64
	var earliestDay string
	var earliestHour = 24
	var earliestLastAt int64
	minFirst := int64(0)
	maxLast := int64(0)
	metaChosenAt := int64(-1)

	for _, row := range rows {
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
		if row.FirstPlayedAt > 0 && (minFirst == 0 || row.FirstPlayedAt < minFirst) {
			minFirst = row.FirstPlayedAt
		}
		if row.DayKey < earliestDay || earliestDay == "" ||
			(row.DayKey == earliestDay && row.Hour < earliestHour) {
			earliestDay = row.DayKey
			earliestHour = row.Hour
			if row.LastPlayedAt > 0 || earliestLastAt == 0 {
				earliestLastAt = row.LastPlayedAt
			}
		}
		if row.DurationMs > 0 || row.PlayCount > 0 {
			if days[row.DayKey] == nil {
				days[row.DayKey] = &dayAgg{}
			}
			days[row.DayKey].plays += row.PlayCount
			days[row.DayKey].ms += row.DurationMs
		}
		if row.Hour >= 0 && row.Hour < 24 {
			hourPlays[row.Hour] += row.PlayCount
			hourMs[row.Hour] += row.DurationMs
		}
	}
	out.PlayDays = len(days)
	if minFirst > 0 {
		out.FirstPlayedAt = minFirst
	} else if earliestLastAt > 0 {
		out.FirstPlayedAt = earliestLastAt
	} else {
		out.FirstPlayedAt = dayKeyEpochMs(earliestDay, earliestHour)
	}
	if maxLast > 0 {
		out.LastPlayedAt = maxLast
	} else {
		out.LastPlayedAt = fallback.LastAt
	}
	if out.PlayCount == 0 {
		out.PlayCount = fallback.PlayCount
	}
	if out.TotalListenMs == 0 && fallback.ListenSec > 0 {
		out.TotalListenMs = fallback.ListenSec * 1000
	}
	if out.PlayCount == 0 && out.TotalListenMs > 0 {
		out.PlayCount = 1
	}

	// 播放最多的一天：有次数按次数，老数据没有次数时按当天时长。
	totalDayPlays := 0
	for _, agg := range days {
		totalDayPlays += agg.plays
	}
	for day, agg := range days {
		better := out.BestDay == ""
		if !better {
			if totalDayPlays > 0 {
				better = agg.plays > out.BestDayPlays ||
					(agg.plays == out.BestDayPlays && agg.ms > out.BestDayListenMs)
			} else {
				better = agg.ms > out.BestDayListenMs
			}
		}
		if better {
			out.BestDay = day
			out.BestDayPlays = agg.plays
			out.BestDayListenMs = agg.ms
		}
	}

	// 最长连续天数：按 dayKey 去重排序后数连续日期。
	if len(days) > 0 {
		keys := make([]string, 0, len(days))
		for day := range days {
			keys = append(keys, day)
		}
		sort.Strings(keys)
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
	}

	// 常听时间：连续 3 个小时窗口内最集中的时段，0..21 点起算。
	totalHourPlays := 0
	for _, n := range hourPlays {
		totalHourPlays += n
	}
	bestStart, bestScore := 0, int64(-1)
	bestPlays := -1
	for start := 0; start <= 21; start++ {
		var plays int
		var ms int64
		for h := start; h < start+3; h++ {
			plays += hourPlays[h]
			ms += hourMs[h]
		}
		score := ms
		if totalHourPlays > 0 {
			score = int64(plays)
		}
		if score > bestScore || (score == bestScore && plays > bestPlays) {
			bestScore = score
			bestPlays = plays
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
		   FROM listen_stats WHERE uid = ? AND song_key = ? ORDER BY day_key, hour`, u.uid, songKey)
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

	var fallback songMemoryHistory
	historyExists := false
	if err := h.db.QueryRowContext(ctx,
		`SELECT play_count, listen_sec, last_at, name, artist, album, cover
		   FROM history WHERE uid = ? AND source = ? AND song_id = ?`, u.uid, source, songID).
		Scan(&fallback.PlayCount, &fallback.ListenSec, &fallback.LastAt,
			&fallback.Name, &fallback.Artist, &fallback.Album, &fallback.Cover); err == nil {
		historyExists = true
	}

	summary := summarizeSongMemory(items, fallback)
	hasMemory := len(items) > 0 || historyExists
	liked, likedAt := h.songFavoriteMemory(ctx, u.uid, source, songID)
	beatPercent := 0
	playRank, totalSongs := 0, 0
	if hasMemory {
		beatPercent = h.songBeatPercent(ctx, u.uid, source, songID, summary.PlayCount)
		playRank, totalSongs = h.songPlayRank(ctx, u.uid, source, songID, &fallback, historyExists)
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
	if addedAt < 0 {
		addedAt = 0
	}
	return true, addedAt
}

// songBeatPercent 计算当前用户对这首歌的播放次数在全站听友中的超越比例。
// 只统计同样把这首歌听进历史的用户；没有可比对象时返回 0 让客户端隐藏。
func (h *handler) songBeatPercent(ctx context.Context, uid, source, songID string, playCount int) int {
	if playCount <= 0 {
		return 0
	}
	var total, less int
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN play_count < ? THEN 1 ELSE 0 END), 0)
		   FROM history WHERE source = ? AND song_id = ? AND uid <> ?`,
		playCount, source, songID, uid).Scan(&total, &less); err != nil || total <= 0 || less <= 0 {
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

func (h *handler) songPlayRank(ctx context.Context, uid, source, songID string, fallback *songMemoryHistory, historyExists bool) (int, int) {
	var totalSongs int
	if err := h.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM history WHERE uid = ?`, uid).Scan(&totalSongs); err != nil || totalSongs <= 0 {
		return 0, 0
	}
	if !historyExists {
		return 0, totalSongs
	}
	var rank int
	if err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*) + 1 FROM history WHERE uid = ? AND play_count > ?`,
		uid, fallback.PlayCount).Scan(&rank); err != nil {
		return 0, totalSongs
	}
	return rank, totalSongs
}
