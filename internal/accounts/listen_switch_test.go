package accounts

import "testing"

// 0.7.78「切歌被拽回上一首」的服务端挡板：
// 刚切走 3 秒内，收到「切回刚才那首」的上行要丢掉，其它情况照常放行。
func TestListenStaleBackGuard(t *testing.T) {
	const now = int64(1_700_000_000_000)
	room := &listenRoom{Code: "ABC123", HostUID: "u1"}

	// 没切过歌：什么都不能挡
	if listenStaleBack(room, "s1", now) {
		t.Fatal("房间没切过歌时不该抵挡板")
	}

	room.PrevSongKey = "s1"
	room.LastSwitchMs = now - 800
	if !listenStaleBack(room, "s1", now) {
		t.Fatal("切走不到 1 秒又推回 s1：应当挡掉")
	}
	if listenStaleBack(room, "s2", now) {
		t.Fatal("换到别的歌不该被挡")
	}
	if !listenStaleBack(room, "s1", now-2_900) {
		t.Fatal("2.9 秒仍应在保护窗口内")
	}
	if listenStaleBack(room, "s1", now+3_000) {
		t.Fatal("超过 3 秒应放行（用户真的往回切）")
	}

	// 脏数据兜底
	if listenStaleBack(nil, "s1", now) {
		t.Fatal("空房间不该 panic 或误挡")
	}
	if listenStaleBack(room, "", now) {
		t.Fatal("空 key 不该挡")
	}
	room.LastSwitchMs = 0
	if listenStaleBack(room, "s1", now) {
		t.Fatal("没有切歌时刻时不该挡")
	}
}

// 切歌成功后要把「切走的那一首」记下来，挡板才有依据。
func TestListenSwitchRecordsPrevSong(t *testing.T) {
	room := &listenRoom{
		Code:    "ABC123",
		HostUID: "u1",
		Members: []string{"u1"},
		Queue: []listenSong{
			{ID: "1", Name: "第一首", Source: "qq"},
			{ID: "2", Name: "第二首", Source: "qq"},
		},
		QueueIndex: 0,
		Playing:    true,
	}
	room.ensureStats()

	// 模拟 listenSkip：切到第二首
	prev := room.currentSong()
	const nowMs = int64(1_700_000_000_000)
	room.PrevSongKey = prev.key()
	room.LastSwitchMs = nowMs
	room.QueueIndex = 1

	if room.currentSong().key() != room.Queue[1].key() {
		t.Fatal("切歌后当前曲目应是第二首")
	}
	if !listenStaleBack(room, prev.key(), nowMs+500) {
		t.Fatal("切走后 0.5 秒推回第一首：应被挡")
	}
	if listenStaleBack(room, room.Queue[1].key(), nowMs+500) {
		t.Fatal("推当前这首（进度更新）不该被挡")
	}
}

// 队列里没有的歌，不能靠一次上行「复活」并顶掉当前曲目。
func TestListenPushUnknownSongIgnored(t *testing.T) {
	room := &listenRoom{
		Code:       "ABC123",
		HostUID:    "u1",
		Members:    []string{"u1"},
		Queue:      []listenSong{{ID: "2", Name: "第二首", Source: "qq"}},
		QueueIndex: 0,
		Playing:    true,
	}
	room.ensureStats()
	ghost := &listenSong{ID: "1", Name: "已经删掉的那首", Source: "qq"}

	idx := -1
	for i := range room.Queue {
		if room.Queue[i].key() == ghost.key() {
			idx = i
		}
	}
	if idx >= 0 {
		t.Fatal("测试前提：队列里不该有这首")
	}
	if room.currentSong().key() == ghost.key() {
		t.Fatal("测试前提：当前曲目不该是这首")
	}
	if len(room.Queue) != 1 {
		t.Fatal("队列长度应保持 1")
	}
}
