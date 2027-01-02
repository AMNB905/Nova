package accounts

import "testing"

func TestSummarizeSongMemory(t *testing.T) {
	rows := []songMemoryRow{
		{DayKey: "2026-10-18", Hour: 2, Title: "金秋的深夜", Artist: "测试歌手", Album: "专辑", CoverURL: "c",
			DurationMs: 180000, LastPlayedAt: 1000000, PlayCount: 1, FirstPlayedAt: 999000},
		{DayKey: "2026-10-18", Hour: 2, DurationMs: 180000, LastPlayedAt: 1100000, PlayCount: 2, FirstPlayedAt: 0},
		{DayKey: "2026-12-27", Hour: 5, DurationMs: 240000, LastPlayedAt: 2000000, PlayCount: 1, FirstPlayedAt: 0},
		{DayKey: "2026-12-29", Hour: 5, DurationMs: 300000, LastPlayedAt: 3000000, PlayCount: 4, FirstPlayedAt: 0},
		{DayKey: "2026-12-29", Hour: 6, DurationMs: 120000, LastPlayedAt: 3100000, PlayCount: 1, FirstPlayedAt: 0},
		{DayKey: "2027-01-02", Hour: 5, DurationMs: 60000, LastPlayedAt: 4000000, PlayCount: 1, FirstPlayedAt: 0},
	}
	got := summarizeSongMemory(rows, songMemoryHistory{})
	if got.Title != "金秋的深夜" || got.Artist != "测试歌手" || got.CoverURL != "c" {
		t.Fatalf("元信息取错: %+v", got)
	}
	if got.FirstPlayedAt != 999000 {
		t.Fatalf("首次播放应取最小 firstPlayedAt，实际 %d", got.FirstPlayedAt)
	}
	if got.LastPlayedAt != 4000000 || got.PlayCount != 10 || got.TotalListenMs != 1080000 {
		t.Fatalf("累计统计错误: %+v", got)
	}
	if got.PlayDays != 4 {
		t.Fatalf("播放天数 = %d，期望 4", got.PlayDays)
	}
	if got.LongestStreakDays != 1 {
		t.Fatalf("最长连续天数 = %d，期望 1（这些日期互不连续）", got.LongestStreakDays)
	}
	if got.BestDay != "2026-12-29" || got.BestDayPlays != 5 || got.BestDayListenMs != 420000 {
		t.Fatalf("播放最多的一天错误: %+v", got)
	}
	if got.FavoriteHourStart != 4 {
		// 5 点 7 次、6 点 1 次；窗口 4-7 覆盖 5/6 点且得分最高，最早命中
		t.Fatalf("常听时段起点 = %d，期望 4", got.FavoriteHourStart)
	}
}

func TestSummarizeSongMemoryLegacyFallback(t *testing.T) {
	rows := []songMemoryRow{
		{DayKey: "2026-12-01", Hour: 23, Title: "老歌", DurationMs: 60000, LastPlayedAt: 5000},
		{DayKey: "2026-12-02", Hour: 0, DurationMs: 300000, LastPlayedAt: 9000},
	}
	got := summarizeSongMemory(rows, songMemoryHistory{PlayCount: 7, ListenSec: 10})
	if got.PlayCount != 7 {
		t.Fatalf("旧桶没有 play_count 时应回退 history 次数，实际 %d", got.PlayCount)
	}
	if got.FirstPlayedAt != 5000 {
		t.Fatalf("旧桶首次播放应回退最早桶 lastPlayedAt，实际 %d", got.FirstPlayedAt)
	}
	if got.BestDay != "2026-12-02" || got.BestDayPlays != 0 || got.BestDayListenMs != 300000 {
		t.Fatalf("旧桶应按当天时长选最多的一天: %+v", got)
	}
	empty := summarizeSongMemory(nil, songMemoryHistory{PlayCount: 3, ListenSec: 42, LastAt: 123, Name: "歌", Artist: "手"})
	if empty.PlayCount != 3 || empty.TotalListenMs != 42000 || empty.LastPlayedAt != 123 || empty.Title != "歌" {
		t.Fatalf("无桶时应回退 history 元信息: %+v", empty)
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
