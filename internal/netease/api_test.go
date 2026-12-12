package netease

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestQualitiesFallbackFromPrivilege(t *testing.T) {
	// 每日推荐把各档 music 置空，只剩 privilege.maxbr=999000。
	s := Song{ID: 1, Privilege: &Privilege{MaxBr: 999000}}
	got := strings.Join(s.Qualities(), ",")
	want := "standard,higher,exhigh,lossless"
	if got != want {
		t.Fatalf("qualities = %q, want %q", got, want)
	}
	if hires := (Song{Privilege: &Privilege{MaxBr: 1999000}}).Qualities(); len(hires) != 5 {
		t.Fatalf("hires qualities = %v", hires)
	}
	if none := (Song{}).Qualities(); len(none) != 0 {
		t.Fatalf("empty song should have no qualities, got %v", none)
	}
}

func TestQualitiesPreferMusicSize(t *testing.T) {
	s := Song{HMusic: &AudioMeta{Size: 10 << 20}, Privilege: &Privilege{MaxBr: 1999000}}
	if got := strings.Join(s.Qualities(), ","); got != "exhigh" {
		t.Fatalf("qualities = %q, want exhigh only", got)
	}
}

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(Config{BaseURL: srv.URL, Cookie: "MUSIC_U=x; __csrf=token", Timeout: 5 * time.Second})
}

func TestSimiSongsTruncatesToRequestedLimit(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/discovery/simiSong") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"code":200,"songs":[{"id":1},{"id":2},{"id":3},{"id":4},{"id":5}]}`))
	})
	res, err := c.SimiSongs(context.Background(), 347230, 3, 0)
	if err != nil {
		t.Fatalf("SimiSongs: %v", err)
	}
	if len(res.Songs) != 3 {
		t.Fatalf("got %d songs, want 3 (upstream ignores limit)", len(res.Songs))
	}
}

func TestLyricPlainUsesAPIPath(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/song/lyric") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"code":200,"lrc":{"version":1,"lyric":"[00:00.000] hi"},"tlyric":{"lyric":""}}`))
	})
	res, err := c.Lyric(context.Background(), 1, false)
	if err != nil {
		t.Fatalf("Lyric: %v", err)
	}
	if res.LyricText() != "[00:00.000] hi" {
		t.Fatalf("lrc = %q", res.LyricText())
	}
	if res.WordText() != "" {
		t.Fatalf("plain lyric must not carry yrc")
	}
}

func TestLyricWordUsesWeapi(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/weapi/song/lyric/v1") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.PostForm.Get("params") == "" || r.PostForm.Get("encSecKey") == "" {
			t.Errorf("weapi body missing params/encSecKey")
		}
		_, _ = w.Write([]byte(`{"code":200,"lrc":{"lyric":"[00:00.000] hi"},"yrc":{"lyric":"[100,200](0,100,0)hi"}}`))
	})
	res, err := c.Lyric(context.Background(), 1, true)
	if err != nil {
		t.Fatalf("Lyric word: %v", err)
	}
	if res.WordText() == "" {
		t.Fatal("word lyric missing yrc")
	}
}

func TestSearchSongsTypedNormalizes(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"result":{"songCount":42,"hasMore":true,"songs":[{"id":7,"name":"n","artists":[{"name":"a"}],"album":{"id":9,"name":"al"}}]}}`))
	})
	res, err := c.SearchSongsTyped(context.Background(), "x", 1, 0)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if res.Result.SongCount != 42 || len(res.Result.Songs) != 1 {
		t.Fatalf("unexpected result: %+v", res.Result)
	}
	if got := res.Result.Songs[0].SingerNames(); got != "a" {
		t.Fatalf("singers = %q", got)
	}
	if al := res.Result.Songs[0].AlbumOf(); al == nil || al.Name != "al" {
		t.Fatalf("album = %+v", al)
	}
}

// 保证 LyricResult 能被 JSON 编解码（HTTP 层 raw=1 会直接回传）。
func TestLyricResultJSONRoundTrip(t *testing.T) {
	in := LyricResult{Code: 200, LRC: &Lyric{Lyric: "x"}, YRC: &Lyric{Lyric: "y"}}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out LyricResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.LyricText() != "x" || out.WordText() != "y" {
		t.Fatalf("round trip mismatch: %+v", out)
	}
}

func TestSongDurationAndBitrateNormalization(t *testing.T) {
	list := Song{Duration: 324986, Dt: 0}
	if got := list.DurationMS(); got != 324986 {
		t.Fatalf("duration from list = %d", got)
	}
	detail := Song{Dt: 269000, HMusic: &AudioMeta{Size: 10792794}}
	if got := detail.DurationMS(); got != 269000 {
		t.Fatalf("duration from dt = %d", got)
	}
	want := int64(10792794 * 8 * 1000 / 269000)
	if got := detail.BitrateBPS(); got != want {
		t.Fatalf("bitrate = %d want %d", got, want)
	}
	withBR := Song{Dt: 1000, HMusic: &AudioMeta{Size: 100, Bitrate: 320000}}
	if got := withBR.BitrateBPS(); got != 320000 {
		t.Fatalf("bitrate should prefer upstream value, got %d", got)
	}
}
