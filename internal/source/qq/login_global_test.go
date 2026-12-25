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
	paths []string
}

func (x *qrOfflineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	x.calls++
	x.paths = append(x.paths, req.URL.Hostname()+req.URL.Path)
	header := http.Header{}
	status := http.StatusOK
	body := ""
	switch req.URL.Hostname() + req.URL.Path {
	case "ssl.ptlogin2.qq.com/ptqrlogin":
		header.Add("Set-Cookie", "uin=o0042; Path=/")
		body = "ptuiCB('0','0','https://ssl.ptlogin2.graph.qq.com/check_sig?uin=o0042&amp;ptsigx=offline-sig','0','OK','offline');"
	case "ssl.ptlogin2.graph.qq.com/check_sig":
		status = http.StatusFound
		header.Add("Set-Cookie", "p_skey=offline-pskey; Path=/")
		header.Set("Location", qqLoginJumpAPI)
	case "graph.qq.com/oauth2.0/authorize":
		status = http.StatusFound
		header.Set("Location", "https://y.qq.com/portal/wx_redirect.html?login_type=1&code=offline-code&state=state")
	case "u.y.qq.com/cgi-bin/musicu.fcg":
		body = `{"code":0,"req":{"code":0,"data":{"musicid":"42","musickey":"offline-personal"}}}`
	default:
		x.t.Fatalf("unexpected mocked QR request: %s", req.URL)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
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
	if mock.calls != 4 {
		t.Fatalf("mock QR request count: %d paths=%v", mock.calls, mock.paths)
	}
}
