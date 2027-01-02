package accounts

import "testing"

func TestSummarizeSongMemory(t *testing.T) {
	base := songMemoryEpochMs
	rows := []songMemoryRow{
		{DayKey: "2027-01-02", Hour: 2, Title: "金秋的深夜", Artist: "测试歌手", Album: "专辑", CoverURL: "c",
			DurationMs: 180000, LastPlayedAt: base + 1000000, PlayCount: 1, FirstPlayedAt: base + 10000},
		{DayKey: "2027-01-02", Hour: 2, DurationMs: 180000, LastPlayedAt: base + 1100000, PlayCount: 2, FirstPlayedAt: base + 20000},
		{DayKey: "2027-01-04", Hour: 5, DurationMs: 240000, LastPlayedAt: base + 2000000, PlayCount: 1, FirstPlayedAt: base + 100000},
		{DayKey: "2027-01-06", Hour: 5, DurationMs: 300000, LastPlayedAt: base + 3000000, PlayCount: 4, FirstPlayedAt: base + 200000},
		{DayKey: "2027-01-06", Hour: 6, DurationMs: 120000, LastPlayedAt: base + 3100000, PlayCount: 1, FirstPlayedAt: base + 210000},
		{DayKey: "2027-01-07", Hour: 5, DurationMs: 60000, LastPlayedAt: base + 4000000, PlayCount: 1, FirstPlayedAt: base + 300000},
	}
	got := summarizeSongMemory(rows)
	if got.Title != "金秋的深夜" || got.Artist != "测试歌手" || got.CoverURL != "c" {
		t.Fatalf("元信息取错: %+v", got)
	}
	if got.FirstPlayedAt != base+10000 {
		t.Fatalf("首次播放应取最小 firstPlayedAt，实际 %d", got.FirstPlayedAt)
	}
	if got.LastPlayedAt != base+4000000 || got.PlayCount != 10 || got.TotalListenMs != 1080000 {
		t.Fatalf("累计统计错误: %+v", got)
	}
	if got.PlayDays != 4 {
		t.Fatalf("播放天数 = %d，期望 4", got.PlayDays)
	}
	if got.LongestStreakDays != 2 {
		t.Fatalf("最长连续天数 = %d，期望 2", got.LongestStreakDays)
	}
	if got.BestDay != "2027-01-06" || got.BestDayPlays != 5 || got.BestDayListenMs != 420000 {
		t.Fatalf("播放最多的一天错误: %+v", got)
	}
	if got.FavoriteHourStart != 4 {
		// 5 点 6 次、6 点 1 次；窗口 4-7 覆盖 5/6 点且得分最高，最早命中
		t.Fatalf("常听时段起点 = %d，期望 4", got.FavoriteHourStart)
	}
}

func TestSummarizeSongMemoryIgnoresLegacyRows(t *testing.T) {
	base := songMemoryEpochMs
	rows := []songMemoryRow{
		// 旧版只记了时长，没有播放次数和首次播放时刻：不能拿来凑数。
		{DayKey: "2027-01-02", Hour: 23, Title: "老歌", DurationMs: 60000, LastPlayedAt: base + 5000},
		{DayKey: "2027-01-03", Hour: 0, Title: "老歌", DurationMs: 300000, LastPlayedAt: base + 9000},
		// 就算带次数，但首次播放早于上线日，也不算回忆坐标的数据。
		{DayKey: "2026-12-31", Hour: 20, Title: "老歌", DurationMs: 400000, LastPlayedAt: base + 9000, PlayCount: 8, FirstPlayedAt: base - 1},
	}
	got := summarizeSongMemory(rows)
	if got.PlayCount != 0 || got.TotalListenMs != 0 || got.FirstPlayedAt != 0 || got.BestDay != "" {
		t.Fatalf("旧数据应被忽略，实际: %+v", got)
	}
}

func TestNormalizeListeningStatPlayFields(t *testing.T) {
	item, ok := normalizeListeningStat(map[string]any{
		"dayKey": "2027-01-02", "hour": float64(5), "songKey": "qq:a",
		"playCount": float64(2), "firstPlayedAt": float64(1798868292000), "lastPlayedAt": float64(1798868293000),
	})
	if !ok || item.PlayCount != 2 || item.FirstPlayedAt != 1798868292000 || item.DurationMs != 0 {
		t.Fatalf("只带播放次数的桶应被接受: %+v ok=%v", item, ok)
	}
	capped, ok := normalizeListeningStat(map[string]any{
		"dayKey": "2027-01-02", "hour": 1, "songKey": "qq:a", "playCount": float64(listeningStatsPlayCap + 50),
	})
	if !ok || capped.PlayCount != listeningStatsPlayCap {
		t.Fatalf("播放次数上限未生效: %+v", capped)
	}
	if _, ok := normalizeListeningStat(map[string]any{
		"dayKey": "2027-01-02", "hour": 1, "songKey": "qq:a", "durationMs": 0, "playCount": 0,
	}); ok {
		t.Fatal("时长和次数都为 0 的桶应被拒绝")
	}
}
