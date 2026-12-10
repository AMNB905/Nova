package accounts

import (
	"testing"
	"time"
)

// 0.7.77 一起听统计口径：心跳累加时长、切歌累加次数与排行、在线判定、中文时长文案。
func TestListenStatsAccumulate(t *testing.T) {
	room := &listenRoom{Code: "ABC123", HostUID: "u1", Members: []string{"u1", "u2"}}
	room.ensureStats()

	room.addListenSeconds("u1", 8)
	room.addListenSeconds("u1", 7)
	room.addListenSeconds("u2", 3)
	// 单次上报最多按 15 秒算，防止挂机刷时长
	room.addListenSeconds("u2", 999)
	// 负数/零不上账
	room.addListenSeconds("u2", 0)
	room.addListenSeconds("u2", -5)

	if got, want := room.MemberSeconds["u1"], int64(15); got != want {
		t.Fatalf("u1 秒数 = %d，期望 %d", got, want)
	}
	if got, want := room.MemberSeconds["u2"], int64(18); got != want {
		t.Fatalf("u2 秒数 = %d，期望 %d", got, want)
	}
	if got, want := room.TotalDuration, int64(33); got != want {
		t.Fatalf("房间累计时长 = %d，期望 %d", got, want)
	}
}

func TestListenStatsCountPlayAndRank(t *testing.T) {
	room := &listenRoom{Code: "ABC123", HostUID: "u1"}
	room.ensureStats()
	a := &listenSong{ID: "1", Name: "晴天", Artist: "周杰伦", Source: "qq"}
	b := &listenSong{ID: "2", Name: "稻香", Artist: "周杰伦", Source: "qq"}

	room.countPlay(a, "u1")
	room.countPlay(a, "u2")
	room.countPlay(b, "u1")

	if got, want := room.TotalCount, 3; got != want {
		t.Fatalf("切歌次数 = %d，期望 %d", got, want)
	}
	if got, want := room.MemberCount["u1"], 2; got != want {
		t.Fatalf("u1 切歌次数 = %d，期望 %d", got, want)
	}
	stats := listenStatsView(room)
	rank, _ := stats["rank"].([]map[string]any)
	if len(rank) != 2 {
		t.Fatalf("排行条数 = %d，期望 2", len(rank))
	}
	if rank[0]["id"] != "1" || intVal(rank[0]["playCount"]) != 2 {
		t.Fatalf("排行第一应为 id=1 且 2 次，实际 %v", rank[0])
	}
	if rank[0]["title"] != "晴天 - 周杰伦" {
		t.Fatalf("排行标题 = %v", rank[0]["title"])
	}
	if stats["totalDurationText"] != "0秒" {
		t.Fatalf("无收听时长时应显示 0秒，实际 %v", stats["totalDurationText"])
	}
}

func TestListenOnlineAndDurationText(t *testing.T) {
	if !listenOnline(time.Now().UnixMilli()) {
		t.Fatal("刚活跃的成员应判为在线")
	}
	if listenOnline(0) {
		t.Fatal("从未活跃的成员不该判为在线")
	}
	if listenOnline(time.Now().UnixMilli() - 31_000) {
		t.Fatal("超过 30 秒没心跳应判为离线")
	}
	if got := listenDurationText(0); got != "0秒" {
		t.Fatalf("0 秒文案 = %s", got)
	}
	if got := listenDurationText(45); got != "45秒" {
		t.Fatalf("45 秒文案 = %s", got)
	}
	if got := listenDurationText(125); got != "2分5秒" {
		t.Fatalf("125 秒文案 = %s", got)
	}
	if got := listenDurationText(3725); got != "1小时2分" {
		t.Fatalf("3725 秒文案 = %s", got)
	}
}

// TestListenMarkSeen 只在心跳/拉状态时刷新活跃时刻。
func TestListenMarkSeen(t *testing.T) {
	room := &listenRoom{Code: "ABC123"}
	room.markSeen("u1")
	if !listenOnline(room.MemberSeen["u1"]) {
		t.Fatal("markSeen 后应判为在线")
	}
	room.markSeen("")
	if _, ok := room.MemberSeen[""]; ok {
		t.Fatal("空 uid 不该写进在线表")
	}
}
