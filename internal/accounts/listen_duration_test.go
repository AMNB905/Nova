package accounts

import "testing"

// 房间曲目元数据经常是 0（搜索接口没给时长）：播放器拿到真实长度后要能补上，
// 否则一起听页进度条和歌词对齐都会把 0 当总时长。
func TestApplyListenDurationFillsOnlyZero(t *testing.T) {
	room := &listenRoom{
		Queue: []listenSong{
			{ID: "1", Name: "第一首", Source: "qq"},
			{ID: "2", Name: "第二首", Source: "qq"},
		},
		QueueIndex: 0,
	}

	applyListenDuration(room, 201_000)
	if got := room.Queue[0].Duration; got != 201 {
		t.Fatalf("duration = %d; want 201", got)
	}
	if got := room.Queue[1].Duration; got != 0 {
		t.Fatalf("别的曲目不该被改: %d", got)
	}

	// 已有非 0 值时不能覆盖（可能是完整长度，不能被预览片段改掉）
	applyListenDuration(room, 30_000)
	if got := room.Queue[0].Duration; got != 201 {
		t.Fatalf("已有值被覆盖: %d", got)
	}

	// 切到第二首后补第二首
	room.QueueIndex = 1
	applyListenDuration(room, 180_000)
	if got := room.Queue[1].Duration; got != 180 {
		t.Fatalf("second duration = %d; want 180", got)
	}

	// 脏数据 / 空值兜底
	applyListenDuration(nil, 120_000)
	applyListenDuration(&listenRoom{}, 120_000)
	applyListenDuration(room, 0)
	applyListenDuration(room, 999)
	if got := room.Queue[1].Duration; got != 180 {
		t.Fatalf("非法时长不该改值: %d", got)
	}
}
