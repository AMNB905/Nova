package qq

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
	if req.URL.Hostname() != "ssl.ptlogin2.qq.com" || req.URL.Path != "/ptqrlogin" {
		x.t.Fatalf("unexpected mocked QR request: %s", req.URL)
	}
	header := http.Header{}
	header.Add("Set-Cookie", "uin=43; Path=/")
	header.Add("Set-Cookie", "qqmusic_key=offline-personal; HttpOnly")
	return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader("ptuiCB('0','0','','0','OK','offline');")), Request: req}, nil
}

func TestDeviceQRSuccessReturnsCookieWithoutWritingGlobals(t *testing.T) {
	cfg := config.Default()
	cfg.Security.LegacyGraceUnix = time.Now().Add(time.Minute).Unix()
	kv := cache.NewMemory()
	defer kv.Close()
	store := cookie.New(kv, t.TempDir())
	if _, err := store.SaveDetailed(context.Background(), cookie.QQ, "uin=42; qqmusic_key=offline-server"); err != nil {
		t.Fatal(err)
	}
	up := upstream.New(cfg.Upstream)
	mock := &qrOfflineTransport{t: t}
	up.HTTPClient().Transport = mock
	s := &server{d: &deps.Deps{Cfg: cfg, Cookies: store, KV: kv, Up: up, Guard: security.NewGuard(cfg.Security, kv)}}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/qq/api/login/check?key=qrsig%3Doffline", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), "offline-personal") {
		t.Fatalf("QR result: %d %s", rec.Code, rec.Body)
	}
	if got := store.Get(context.Background(), cookie.QQ); got != "uin=42; qqmusic_key=offline-server" {
		t.Fatal("personal QR login replaced global credential")
	}
	if mock.calls != 1 {
		t.Fatalf("mock QR request count: %d", mock.calls)
	}
}
