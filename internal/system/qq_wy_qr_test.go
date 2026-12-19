package system

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

func newQRAdminTestServer(t *testing.T, transport http.RoundTripper) *srv {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.System.AdminPassword = "offline-admin-password"
	store := cookie.New(nil, filepath.Join(cfg.DataDir, "cookies"))
	up := upstream.New(cfg.Upstream)
	up.HTTPClient().Transport = transport
	return &srv{d: &deps.Deps{Cfg: cfg, Cookies: store, Up: up}}
}

func qrAPIRequest(t *testing.T, s *srv, action, query string, auth bool) *httptest.ResponseRecorder {
	t.Helper()
	target := "/System/api.php?action=" + url.QueryEscape(action)
	if query != "" {
		target += "&" + query
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if auth {
		req.Header.Set("X-Token", s.sessionToken())
	}
	rec := httptest.NewRecorder()
	s.apiHandler(rec, req)
	return rec
}

func TestQQAndWYQRActionsRequireAdminAndTicket(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.System.AdminPassword = "offline-admin-password"
	s := &srv{d: &deps.Deps{Cfg: cfg, Cookies: cookie.New(nil, filepath.Join(cfg.DataDir, "cookies"))}}
	for _, action := range []string{"qq_qr_create", "qq_qr_check", "wy_qr_create", "wy_qr_check"} {
		if rec := qrAPIRequest(t, s, action, "", false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without admin: status=%d body=%s", action, rec.Code, rec.Body.String())
		}
	}
	for _, action := range []string{"qq_qr_check", "wy_qr_check"} {
		if rec := qrAPIRequest(t, s, action, "", true); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s missing ticket: status=%d body=%s", action, rec.Code, rec.Body.String())
		}
	}
	if rec := qrAPIRequest(t, s, "wy_qr_check", "ticket=offline&target=bad", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("wy_qr_check bad target: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := qrAPIRequest(t, s, "qq_qr_create", "type=bad", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("qq_qr_create bad type: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := qrAPIRequest(t, s, "qq_qr_check", "type=bad&ticket=offline", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("qq_qr_check bad type: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

type adminQQQRMock struct {
	t         *testing.T
	checkBody string
}

func qqQRCheckRaw(code string) string {
	return fmt.Sprintf("ptuiCB('%s','0','','0','offline state','offline');", code)
}

func (m *adminQQQRMock) RoundTrip(req *http.Request) (*http.Response, error) {
	header := http.Header{}
	body := ""
	switch req.URL.Hostname() + req.URL.Path {
	case "ssl.ptlogin2.qq.com/ptqrshow":
		header.Add("Set-Cookie", "qrsig=offline-qrsig; Path=/")
		body = "\x89PNG\r\n\x1a\n"
	case "ssl.ptlogin2.qq.com/ptqrlogin":
		if m.checkBody == qqQRCheckRaw("0") {
			header.Add("Set-Cookie", "uin=o123456; Path=/")
			header.Add("Set-Cookie", "p_skey=offline-qq-key; Path=/")
		}
		body = m.checkBody
	default:
		m.t.Fatalf("unexpected QQ QR request: %s", req.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestAdminQQQRLoginSavesGlobalCookie(t *testing.T) {
	mock := &adminQQQRMock{t: t, checkBody: qqQRCheckRaw("66")}
	s := newQRAdminTestServer(t, mock)
	ctx := context.Background()
	const oldCookie = "uin=42; qqmusic_key=offline-old"
	if _, err := s.d.Cookies.SaveDetailed(ctx, cookie.QQ, oldCookie); err != nil {
		t.Fatal(err)
	}

	rec := qrAPIRequest(t, s, "qq_qr_create", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("qq_qr_create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Code      int    `json:"code"`
		Ticket    string `json:"ticket"`
		ExpiresAt int64  `json:"expiresAt"`
		Image     string `json:"image"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Code != 0 || created.Ticket != "qrsig=offline-qrsig" || created.ExpiresAt <= 0 || !strings.HasPrefix(created.Image, "data:image/png;base64,") {
		t.Fatalf("qq_qr_create payload=%+v", created)
	}

	rec = qrAPIRequest(t, s, "qq_qr_check", "ticket="+url.QueryEscape(created.Ticket), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"waiting"`) {
		t.Fatalf("qq_qr_check waiting status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := s.d.Cookies.Get(ctx, cookie.QQ); got != oldCookie {
		t.Fatalf("waiting check changed QQ cookie: %q", got)
	}

	mock.checkBody = qqQRCheckRaw("0")
	rec = qrAPIRequest(t, s, "qq_qr_check", "ticket="+url.QueryEscape(created.Ticket), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"uin":"o123456"`) {
		t.Fatalf("qq_qr_check success status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "offline-qq-key") {
		t.Fatal("qq_qr_check leaked raw cookie in admin response")
	}
	got := s.d.Cookies.Get(ctx, cookie.QQ)
	if !strings.Contains(got, "offline-qq-key") || !strings.Contains(got, "o123456") || got == oldCookie {
		t.Fatalf("QQ cookie not replaced after QR success: %q", got)
	}
}

type adminQQWXQRMock struct {
	t         *testing.T
	checkBody string
}

func (m *adminQQWXQRMock) RoundTrip(req *http.Request) (*http.Response, error) {
	body := ""
	switch req.URL.Hostname() + req.URL.Path {
	case "open.weixin.qq.com/connect/qrconnect":
		body = `window.QRLogin.uuid = "offline-wxuuid";`
	case "lp.open.weixin.qq.com/connect/l/qrconnect":
		body = m.checkBody
	case "u.y.qq.com/cgi-bin/musicu.fcg":
		body = `{"code":0,"req":{"code":0,"data":{"musicid":"777001","musickey":"offline-wx-key"}}}`
	default:
		m.t.Fatalf("unexpected QQ WeChat QR request: %s", req.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestAdminQQWXQRLoginSavesGlobalCookie(t *testing.T) {
	mock := &adminQQWXQRMock{t: t, checkBody: `var wx_errcode=408;`}
	s := newQRAdminTestServer(t, mock)
	ctx := context.Background()
	const oldCookie = "uin=42; qqmusic_key=offline-old"
	if _, err := s.d.Cookies.SaveDetailed(ctx, cookie.QQ, oldCookie); err != nil {
		t.Fatal(err)
	}

	rec := qrAPIRequest(t, s, "qq_qr_create", "type=wx", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("qq_qr_create type=wx status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Code      int    `json:"code"`
		Type      string `json:"type"`
		Ticket    string `json:"ticket"`
		ExpiresAt int64  `json:"expiresAt"`
		Image     string `json:"image"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Code != 0 || created.Type != "wx" || created.ExpiresAt <= 0 ||
		!strings.Contains(created.Ticket, "type=wx") || !strings.Contains(created.Ticket, "uuid=offline-wxuuid") ||
		created.Image != "https://open.weixin.qq.com/connect/qrcode/offline-wxuuid" {
		t.Fatalf("qq_qr_create type=wx payload=%+v", created)
	}

	// Type omitted: a wx ticket is auto-detected from its key.
	rec = qrAPIRequest(t, s, "qq_qr_check", "ticket="+url.QueryEscape(created.Ticket), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"waiting"`) {
		t.Fatalf("qq_qr_check wx auto-detect waiting status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := s.d.Cookies.Get(ctx, cookie.QQ); got != oldCookie {
		t.Fatalf("waiting wx check changed QQ cookie: %q", got)
	}

	mock.checkBody = `var wx_errcode=404;`
	q := "type=wx&ticket=" + url.QueryEscape(created.Ticket)
	rec = qrAPIRequest(t, s, "qq_qr_check", q, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"scanned"`) || !strings.Contains(rec.Body.String(), "微信") {
		t.Fatalf("qq_qr_check wx scanned status=%d body=%s", rec.Code, rec.Body.String())
	}

	mock.checkBody = `var wx_errcode=405; var wx_code='offline-wxcode';`
	rec = qrAPIRequest(t, s, "qq_qr_check", q, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"uin":"777001"`) {
		t.Fatalf("qq_qr_check wx success status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "offline-wx-key") {
		t.Fatal("qq_qr_check wx leaked raw cookie in admin response")
	}
	got := s.d.Cookies.Get(ctx, cookie.QQ)
	if !strings.Contains(got, "offline-wx-key") || !strings.Contains(got, "777001") || got == oldCookie {
		t.Fatalf("QQ cookie not replaced after WeChat QR success: %q", got)
	}
}

type adminWYQRMock struct {
	t           *testing.T
	checkBody   string
	cookieValue string
}

func wyQRSuccessBody(cookieValue string) string {
	return fmt.Sprintf(`{"code":803,"message":"offline success","cookie":["%s"]}`, cookieValue)
}

func (m *adminWYQRMock) RoundTrip(req *http.Request) (*http.Response, error) {
	body := ""
	switch req.URL.Hostname() + req.URL.Path {
	case "music.163.com/weapi/login/qrcode/unikey":
		body = `{"code":200,"unikey":"offline-unikey"}`
	case "music.163.com/weapi/login/qrcode/client/login":
		body = m.checkBody
	case "music.163.com/weapi/w/nuser/account/get":
		body = `{"code":200,"profile":{"userId":"888","nickname":"网易测试","avatarUrl":"http://p1.music.126.net/avatar.jpg"}}`
	default:
		m.t.Fatalf("unexpected WY QR request: %s", req.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestAdminWYQRLoginSavesSelectedCookieSlot(t *testing.T) {
	mock := &adminWYQRMock{t: t, checkBody: `{"code":801,"message":"等待扫码"}`, cookieValue: "MUSIC_U=offline-wy"}
	s := newQRAdminTestServer(t, mock)
	ctx := context.Background()
	const oldWY = "MUSIC_U=offline-old-wy"
	const oldWYQR = "MUSIC_U=offline-old-wyqr"
	if _, err := s.d.Cookies.SaveDetailed(ctx, cookie.WY, oldWY); err != nil {
		t.Fatal(err)
	}
	if _, err := s.d.Cookies.SaveDetailed(ctx, cookie.WYQR, oldWYQR); err != nil {
		t.Fatal(err)
	}

	rec := qrAPIRequest(t, s, "wy_qr_create", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("wy_qr_create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Code    int    `json:"code"`
		Ticket  string `json:"ticket"`
		Content string `json:"content"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Code != 0 || created.Ticket != "offline-unikey" ||
		created.Content != "https://music.163.com/login?codekey=offline-unikey" ||
		!strings.HasPrefix(created.Image, "data:image/png;base64,") {
		t.Fatalf("wy_qr_create payload=%+v", created)
	}
	q := "ticket=" + url.QueryEscape(created.Ticket) + "&target=wy"
	rec = qrAPIRequest(t, s, "wy_qr_check", q, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"waiting"`) {
		t.Fatalf("wy_qr_check waiting status=%d body=%s", rec.Code, rec.Body.String())
	}
	if s.d.Cookies.Get(ctx, cookie.WY) != oldWY || s.d.Cookies.Get(ctx, cookie.WYQR) != oldWYQR {
		t.Fatal("waiting check changed WY cookies")
	}

	mock.checkBody = `{"code":800,"message":"二维码已过期"}`
	rec = qrAPIRequest(t, s, "wy_qr_check", q, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"expired"`) {
		t.Fatalf("wy_qr_check expired status=%d body=%s", rec.Code, rec.Body.String())
	}

	mock.checkBody = wyQRSuccessBody(mock.cookieValue)
	rec = qrAPIRequest(t, s, "wy_qr_check", q, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) ||
		!strings.Contains(rec.Body.String(), `"nickname":"网易测试"`) ||
		!strings.Contains(rec.Body.String(), `"avatarUrl":"https://p1.music.126.net/avatar.jpg"`) {
		t.Fatalf("wy_qr_check success(wy) status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "offline-wy") {
		t.Fatal("wy_qr_check leaked raw cookie in admin response")
	}
	if got := s.d.Cookies.Get(ctx, cookie.WY); !strings.Contains(got, "MUSIC_U=offline-wy") {
		t.Fatalf("WY cookie not replaced: %q", got)
	}
	if got := s.d.Cookies.Get(ctx, cookie.WYQR); got != oldWYQR {
		t.Fatalf("WYQR slot changed when target=wy: %q", got)
	}

	mock.cookieValue = "MUSIC_U=offline-wy-qr"
	mock.checkBody = wyQRSuccessBody(mock.cookieValue)
	qQR := "ticket=" + url.QueryEscape(created.Ticket) + "&target=wy_qr"
	rec = qrAPIRequest(t, s, "wy_qr_check", qQR, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("wy_qr_check success(wy_qr) status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := s.d.Cookies.Get(ctx, cookie.WYQR); !strings.Contains(got, "MUSIC_U=offline-wy-qr") {
		t.Fatalf("WYQR cookie not replaced: %q", got)
	}
	if got := s.d.Cookies.Get(ctx, cookie.WY); !strings.Contains(got, "MUSIC_U=offline-wy") || strings.Contains(got, "offline-wy-qr") {
		t.Fatalf("WY cookie changed when target=wy_qr: %q", got)
	}
}

func TestAdminPageIncludesQQAndWYQRControls(t *testing.T) {
	for _, id := range []string{
		`id="cQqQrStart"`, `id="cQqWxQrStart"`, `id="cQqQrImg"`, `id="cWyQrStart"`, `id="cWyQrImg"`,
		`"qq_qr_create"`, `"qq_qr_check"`, `"wy_qr_create"`, `"wy_qr_check"`,
	} {
		if !bytes.Contains(defaultAdminHTML, []byte(id)) {
			t.Fatalf("embedded admin page missing %s", id)
		}
	}
}
