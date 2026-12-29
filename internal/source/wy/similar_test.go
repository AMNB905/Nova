package wy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

// discoverTestRouter 构造一个最小 router；upstream 由 NETEASE_UPSTREAM 指向 httptest。
func discoverTestRouter(t *testing.T, upstreamBase string) *router {
	t.Helper()
	t.Setenv("NETEASE_UPSTREAM", upstreamBase)
	cfg := config.Default()
	cfg.Security.LegacyGraceUnix = time.Now().Add(time.Minute).Unix()
	kv := cache.NewMemory()
	t.Cleanup(func() { _ = kv.Close() })
	return &router{d: &deps.Deps{
		Cfg:     cfg,
		Cookies: cookie.New(kv, t.TempDir()),
		KV:      kv,
		Up:      upstream.New(cfg.Upstream),
		Guard:   security.NewGuard(cfg.Security, kv),
	}}
}

func TestSimilarMapsNeteaseFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/discovery/simiSong" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("songid"); got != "347230" {
			t.Errorf("songid = %q", got)
		}
		_, _ = w.Write([]byte(`{"code":200,"songs":[
			{"id":32701152,"name":"灰色轨迹","artists":[{"name":"Beyond"}],"album":{"id":1,"name":"金碟","picUrl":"http://p3.music.126.net/a.jpg"},"duration":324986,
			 "hMusic":{"size":100,"bitrate":320000},"privilege":{"maxbr":999000}},
			{"id":2,"name":"B","artists":[{"name":"X"}],"album":{},"duration":1000},
			{"id":3,"name":"C","artists":[{"name":"X"}],"album":{},"duration":1000},
			{"id":4,"name":"D","artists":[{"name":"X"}],"album":{},"duration":1000},
			{"id":5,"name":"E","artists":[{"name":"X"}],"album":{},"duration":1000}
		]}`))
	}))
	defer srv.Close()

	rt := discoverTestRouter(t, srv.URL)
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230&limit=3", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int        `json:"code"`
		Data similarOut `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Code != 0 || len(env.Data.Songs) != 3 {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	song := env.Data.Songs[0]
	if song.ID != "32701152" || song.Name != "灰色轨迹" || song.ArtistNames != "Beyond" {
		t.Fatalf("identity not mapped: %+v", song)
	}
	if song.Duration != 324986 {
		t.Fatalf("duration should stay in ms, got %d", song.Duration)
	}
	if song.CoverImgURL != "https://p3.music.126.net/a.jpg?param=1500y1500" {
		t.Fatalf("cover should be forced to https, got %q", song.CoverImgURL)
	}
	if song.Quality != "exhigh" {
		t.Fatalf("quality should come from music meta first, got %q", song.Quality)
	}
}

func TestSimilarUpstreamFailureIs502(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	rt := discoverTestRouter(t, srv.URL)
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSimilarRejectsNonNumericID(t *testing.T) {
	rt := discoverTestRouter(t, "http://127.0.0.1:1")
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=0039MnYb0qxYhV", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRecommendDailyMapsSongsToTrackOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/discovery/recommend/songs" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"fromCache":false,"dailySongs":[
			{"id":186016,"name":"晴天","ar":[{"name":"周杰伦"}],"al":{"id":7,"name":"叶惠美","picUrl":"http://p1.music.126.net/b.jpg"},"duration":269000,"privilege":{"maxbr":999000}}
		]}}`))
	}))
	defer srv.Close()

	rt := discoverTestRouter(t, srv.URL)
	rec := httptest.NewRecorder()
	rt.recommendDaily(rec, httptest.NewRequest(http.MethodGet, "/wy/api/recommend/daily", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data dailyOut `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Data.Total != 1 || len(env.Data.Songs) != 1 {
		t.Fatalf("unexpected data: %+v", env.Data)
	}
	s := env.Data.Songs[0]
	if s.ID != "186016" || s.Artist != "周杰伦" || s.Duration != 269 {
		t.Fatalf("track mapping wrong: %+v", s)
	}
	if s.Cover != "https://p1.music.126.net/b.jpg?param=1500y1500" {
		t.Fatalf("cover not https: %q", s.Cover)
	}
}

func TestLyricFullUsesWeapiWhenWordRequested(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/weapi/song/lyric/v1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("params") == "" {
			t.Errorf("missing weapi params")
		}
		_, _ = w.Write([]byte(`{"code":200,"lrc":{"lyric":"[00:00.000]hi"},"yrc":{"lyric":"[0,1000](0,100)hi"}}`))
	}))
	defer srv.Close()

	rt := discoverTestRouter(t, srv.URL)
	rec := httptest.NewRecorder()
	rt.lyricFull(rec, httptest.NewRequest(http.MethodGet, "/wy/api/lyric/full?id=1973665667&word=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data lyricFullOut `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if !env.Data.HasWord || env.Data.YRC == "" {
		t.Fatalf("word lyric missing: %+v", env.Data)
	}
	if env.Data.LRC == "" {
		t.Fatalf("lrc missing: %+v", env.Data)
	}
}

func TestDetailRejectsBadIDs(t *testing.T) {
	rt := discoverTestRouter(t, "http://127.0.0.1:1")
	rec := httptest.NewRecorder()
	rt.songDetails(rec, httptest.NewRequest(http.MethodGet, "/wy/api/detail?ids=abc", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}
