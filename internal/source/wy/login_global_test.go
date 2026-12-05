package wy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

type qrOfflineTransport struct {
	t     *testing.T
	calls int
}

func (x *qrOfflineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	x.calls++
	header := http.Header{}
	body := ""
	switch req.URL.Hostname() + req.URL.Path {
	case "music.163.com/weapi/login/qrcode/client/login":
		header.Add("Set-Cookie", "MUSIC_U=offline-personal; Path=/; HttpOnly")
		body = `{"code":803,"message":"offline success"}`
	case "music.163.com/weapi/w/nuser/account/get":
		body = `{"code":200,"profile":{"userId":"43","nickname":"offline"}}`
	default:
		x.t.Fatalf("unexpected mocked QR request: %s", req.URL)
	}
	return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestDeviceQRSuccessReturnsCookieWithoutWritingGlobals(t *testing.T) {
	cfg := config.Default()
	cfg.Security.LegacyGraceUnix = time.Now().Add(time.Minute).Unix()
	kv := cache.NewMemory()
	defer kv.Close()
	store := cookie.New(kv, t.TempDir())
	if _, err := store.SaveDetailed(context.Background(), cookie.WYQR, "MUSIC_U=offline-server"); err != nil {
		t.Fatal(err)
	}
	up := upstream.New(cfg.Upstream)
	mock := &qrOfflineTransport{t: t}
	up.HTTPClient().Transport = mock
	rt := &router{d: &deps.Deps{Cfg: cfg, Cookies: store, KV: kv, Up: up, Guard: security.NewGuard(cfg.Security, kv)}}
	rec := httptest.NewRecorder()
	rt.loginQRStatus(rec, httptest.NewRequest(http.MethodGet, "/wy/api/login/qr/status?key=offline", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"saved":false`) || !strings.Contains(rec.Body.String(), `"cookie":"MUSIC_U=offline-personal"`) {
		t.Fatalf("QR result: %d %s", rec.Code, rec.Body)
	}
	if got := store.Get(context.Background(), cookie.WYQR); got != "MUSIC_U=offline-server" {
		t.Fatal("personal QR login replaced global credential")
	}
	if mock.calls != 2 {
		t.Fatalf("mock QR request count: %d", mock.calls)
	}
}
