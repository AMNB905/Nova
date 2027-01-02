package sy

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWYRankGroup(t *testing.T) {
	cases := []struct {
		id, name string
		group    int
	}{
		{"19723756", "飙升榜", 0},
		{"3778678", "热歌榜", 0},
		{"1978921795", "网易云电音榜", 1},
		{"1978921795", "网易云音乐中文说唱榜", 1},
		{"60198", "美国Billboard榜", 2},
		{"180106", "UK排行榜周榜", 2},
		{"60131", "日本Oricon周榜", 2},
		{"999999", "某品牌联名榜", 3},
	}
	for _, tc := range cases {
		group, _ := wyRankGroup(tc.id, tc.name)
		if group != tc.group {
			t.Errorf("wyRankGroup(%q,%q)=%d, want %d", tc.id, tc.name, group, tc.group)
		}
	}
}

func TestRankHelpers(t *testing.T) {
	if got := rankCleanText("<p>每日更新&nbsp;热歌</p>  "); got != "每日更新 热歌" {
		t.Fatalf("rankCleanText=%q", got)
	}
	if got := rankHTTPS("//y.qq.com/a.jpg"); got != "https://y.qq.com/a.jpg" {
		t.Fatalf("rankHTTPS=%q", got)
	}
	if got := rankHTTPS("http://y.qq.com/a.jpg"); got != "https://y.qq.com/a.jpg" {
		t.Fatalf("rankHTTPS=%q", got)
	}
	if got := rankClamp(rankQueryInt(httptest.NewRequest("GET", "/?limit=300", nil), "limit", 50), 1, 200); got != 200 {
		t.Fatalf("clamp limit=%d", got)
	}
	if got := rankClamp(rankQueryInt(httptest.NewRequest("GET", "/", nil), "limit", 50), 1, 200); got != 50 {
		t.Fatalf("default limit=%d", got)
	}
}

func TestRankSongJSONFlattensFields(t *testing.T) {
	qq := qqRankSong{
		qqToplistSong: qqToplistSong{ID: "mid", Name: "歌名", Artist: "歌手", TopRank: 2},
		Rank:          2,
		RankDelta:     3,
	}
	raw, _ := json.Marshal(qq)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["id"] != "mid" || m["name"] != "歌名" || m["artist"] != "歌手" {
		t.Fatalf("qq rank song embed not flattened: %s", raw)
	}
	if int(m["rank"].(float64)) != 2 || int(m["rankDelta"].(float64)) != 3 {
		t.Fatalf("qq rank fields missing: %s", raw)
	}

	ne := neRankSong{neSong: neSong{ID: 123, Name: "云歌", Artist: "云歌手"}, Rank: 1}
	raw, _ = json.Marshal(ne)
	if !strings.Contains(string(raw), `"id":123`) || !strings.Contains(string(raw), `"rank":1`) {
		t.Fatalf("ne rank song embed not flattened: %s", raw)
	}
}
