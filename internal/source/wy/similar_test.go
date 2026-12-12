package wy

import (
	"context"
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

func similarTestRouter(t *testing.T, neteaseBase string) *router {
	t.Helper()
	cfg := config.Default()
	cfg.Security.LegacyGraceUnix = time.Now().Add(time.Minute).Unix()
	cfg.Rev.Netease = neteaseBase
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

func TestSimilarMapsNeteaseServiceFields(t *testing.T) {
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/similar/songs" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("songid"); got != "347230" {
			t.Errorf("songid = %q", got)
		}
		if got := r.URL.Query().Get("limit"); got != "5" {
			t.Errorf("limit = %q", got)
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"songid":347230,"total":1,"songs":[
			{"id":32701152,"name":"灰色轨迹","singers":"Beyond","album":"金碟","cover":"http://p3.music.126.net/a.jpg","duration":324986,"qualities":["standard","exhigh","lossless"]}
		]}}`))
	}))
	defer upstreamSrv.Close()

	rt := similarTestRouter(t, upstreamSrv.URL)
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230&limit=5", nil))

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
	if env.Code != 0 || len(env.Data.Songs) != 1 {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	song := env.Data.Songs[0]
	if song.ID != "32701152" || song.Name != "灰色轨迹" || song.ArtistNames != "Beyond" {
		t.Fatalf("identity not mapped: %+v", song)
	}
	if song.Duration != 324986 {
		t.Fatalf("duration should stay in ms, got %d", song.Duration)
	}
	if song.CoverImgURL != "https://p3.music.126.net/a.jpg" {
		t.Fatalf("cover should be forced to https, got %q", song.CoverImgURL)
	}
	if song.Quality != "lossless" {
		t.Fatalf("quality should be the last tier, got %q", song.Quality)
	}
}

func TestSimilarWithoutConfiguredServiceIs503(t *testing.T) {
	t.Setenv("REV_NETEASE_BASE", "")
	rt := similarTestRouter(t, "")
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSimilarUpstreamFailureIs502(t *testing.T) {
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstreamSrv.Close()

	rt := similarTestRouter(t, upstreamSrv.URL)
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSimilarUpstreamBusinessErrorIs502(t *testing.T) {
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":400,"msg":"参数错误"}`))
	}))
	defer upstreamSrv.Close()

	rt := similarTestRouter(t, upstreamSrv.URL)
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSimilarRequiresSongID(t *testing.T) {
	rt := similarTestRouter(t, "http://127.0.0.1:1")
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

// 真实服务联调：需要 netease-api 在本机跑，且设 REV_LIVE=1。
func TestSimilarLiveService(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	base := neteaseRevBase("")
	if base == "" {
		t.Skip("REV_NETEASE_BASE 未设置，跳过真实服务联调")
	}
	rt := similarTestRouter(t, base)
	rec := httptest.NewRecorder()
	rt.similar(rec, httptest.NewRequest(http.MethodGet, "/wy/api/similar?id=347230&limit=3", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data similarOut `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if len(env.Data.Songs) == 0 {
		t.Fatalf("live service returned no similar songs")
	}
	_ = context.Background()
}
