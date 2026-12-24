package netease

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestRadioResultUnmarshalArrayAndObject(t *testing.T) {
	const flat = `{"code":200,"popAdjust":false,"tag":"","extTransMap":{},"data":[
		{"id":101,"name":"晴天","artists":[{"name":"周杰伦"}],"album":{"name":"叶惠美","picUrl":"http://p1.music.126.net/a.jpg"},"duration":269000},
		{"id":102,"name":"七里香","artists":[{"name":"周杰伦"},{"name":"方文山"}],"album":{"name":"七里香","picUrl":"http://p1.music.126.net/b.jpg"},"duration":299000}
	]}`
	var flatRes RadioResult
	if err := json.Unmarshal([]byte(flat), &flatRes); err != nil {
		t.Fatalf("flat unmarshal: %v", err)
	}
	if flatRes.Code != 200 || len(flatRes.Songs) != 2 {
		t.Fatalf("flat: code=%d songs=%d", flatRes.Code, len(flatRes.Songs))
	}
	if flatRes.Songs[0].ID != 101 || flatRes.Songs[0].Name != "晴天" {
		t.Fatalf("flat song[0] = %+v", flatRes.Songs[0])
	}
	item := radioFeedItem(flatRes.Songs[1])
	if item.ID != "102" || item.Artist != "周杰伦、方文山" || item.DurationMS != 299000 || item.Cover == "" {
		t.Fatalf("radioFeedItem = %+v", item)
	}

	const nested = `{"code":200,"data":{"popAdjust":true,"tag":"治愈","data":[{"id":201,"name":"稻香","album":{"name":"魔杰座"}}]}}`
	var nestedRes RadioResult
	if err := json.Unmarshal([]byte(nested), &nestedRes); err != nil {
		t.Fatalf("nested unmarshal: %v", err)
	}
	if len(nestedRes.Songs) != 1 || nestedRes.Songs[0].ID != 201 || !nestedRes.PopAdjust || nestedRes.Tag != "治愈" {
		t.Fatalf("nested = %+v", nestedRes)
	}
}

func TestRadioFeedLoopsDedupesAndSkipsPlayed(t *testing.T) {
	calls := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PathRadioGet {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		calls++
		// 每批 2 首；第 2 次重复了 11，第 3 次给出 13/14。
		bodies := map[int]string{
			1: `{"code":200,"data":[{"id":11,"name":"已听过"},{"id":12,"name":"新歌二"}]}`,
			2: `{"code":200,"data":[{"id":11,"name":"已听过"},{"id":13,"name":"新歌三"}]}`,
			3: `{"code":200,"data":[{"id":13,"name":"新歌三"},{"id":14,"name":"新歌四"},{"id":15,"name":"坏数据"}]}`,
		}
		body := bodies[calls]
		if body == "" {
			body = `{"code":200,"data":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	exclude := map[int64]struct{}{11: {}}
	items, err := c.RadioFeed(context.Background(), 3, exclude)
	if err != nil {
		t.Fatalf("RadioFeed: %v", err)
	}
	got := make([]string, 0, len(items))
	for _, it := range items {
		got = append(got, it.ID)
	}
	want := []string{"12", "13", "14"}
	if len(got) != len(want) {
		t.Fatalf("items = %v, want %v (calls=%d)", got, want, calls)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("items = %v, want %v", got, want)
		}
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}

func TestRadioFeedReturnsPartialAndErrors(t *testing.T) {
	// 首批成功给 1 首，第二批 500：保留已有结果
	first := true
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			_, _ = w.Write([]byte(`{"code":200,"data":[{"id":1,"name":"歌一"}]}`))
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	items, err := c.RadioFeed(context.Background(), 4, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("partial: items=%v err=%v", items, err)
	}

	// 首批就失败：返回错误
	c2 := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	if _, err := c2.RadioFeed(context.Background(), 3, nil); err == nil {
		t.Fatalf("expected error when upstream fails on first call")
	}
}
