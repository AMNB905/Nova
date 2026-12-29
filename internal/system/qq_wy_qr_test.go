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
	t            *testing.T
	checkCode    string
	loginData    string
	seen         map[string]bool
	musicAttempt int
}

func newAdminQQQRMock(t *testing.T) *adminQQQRMock {
	return &adminQQQRMock{t: t, checkCode: "66", seen: map[string]bool{}}
}

const (
	offlineQQLoginData       = `{"code":0,"req":{"code":0,"data":{"musicid":"00123456","musickey":"Q_H_L_offline-music-key","refresh_key":"offline-refresh-key","refreshToken":"offline-refresh-token","accessToken":"offline-access-token","openId":"offline-openid","unionId":"offline-unionid","nick":"测试用户","avatarUrl":"https://y.gtimg.cn/avatar.jpg","vip_type":"2","encryptUin":"offline-euin","expiredAt":"1893456000","musickeyCreateTime":"1766000000"}}}`
	offlineQQRedirect        = "https://y.qq.com/portal/wx_redirect.html?login_type=1&surl=https://y.qq.com/"
	offlineQQLoginJump       = "https://graph.qq.com/oauth2.0/login_jump"
	offlineWXRedirect        = "https://y.qq.com/portal/wx_redirect.html?login_type=2&surl=https://y.qq.com/"
	offlineQQExpectedGTK     = "1254008257"
	offlineQQExpectedQRToken = "1574240054"
)

func qqMockResponse(req *http.Request, status int, header http.Header, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func (m *adminQQQRMock) RoundTrip(req *http.Request) (*http.Response, error) {
	header := http.Header{}
	hostPath := req.URL.Hostname() + req.URL.Path
	switch hostPath {
	case "ssl.ptlogin2.qq.com/ptqrshow":
		m.seen["show"] = true
		if !strings.Contains(req.Header.Get("User-Agent"), "Chrome/120.0.0.0") || req.Header.Get("Referer") != "https://y.qq.com/" {
			m.t.Fatalf("qr show headers mismatch: UA=%q Referer=%q", req.Header.Get("User-Agent"), req.Header.Get("Referer"))
		}
		q := req.URL.Query()
		if q.Get("appid") != "716027609" || q.Get("pt_3rd_aid") != "100497308" || q.Get("daid") != "383" {
			m.t.Fatalf("qr show query mismatch: %s", req.URL.RawQuery)
		}
		header.Add("Set-Cookie", "qrsig=offline-qrsig; Path=/")
		return qqMockResponse(req, http.StatusOK, header, "\x89PNG\r\n\x1a\n"), nil

	case "ssl.ptlogin2.qq.com/ptqrlogin":
		m.seen["poll"] = true
		if !strings.Contains(req.Header.Get("Cookie"), "qrsig=offline-qrsig") {
			m.t.Fatalf("poll missing qrsig cookie: %q", req.Header.Get("Cookie"))
		}
		q := req.URL.Query()
		if q.Get("ptqrtoken") != offlineQQExpectedQRToken || q.Get("u1") != offlineQQLoginJump ||
			q.Get("ptredirect") != "0" || q.Get("service") != "ptqrlogin" || q.Get("pt_3rd_aid") != "100497308" {
			m.t.Fatalf("poll query mismatch: %s", req.URL.RawQuery)
		}
		if m.checkCode != "0" {
			body := fmt.Sprintf("ptuiCB('%s','0','','0','offline state','offline');", m.checkCode)
			return qqMockResponse(req, http.StatusOK, header, body), nil
		}
		header.Add("Set-Cookie", "uin=o00123456; Path=/")
		header.Add("Set-Cookie", "ptui_loginuin=o00123456; Path=/")
		body := "ptuiCB('0','0','https://ssl.ptlogin2.graph.qq.com/check_sig?uin=o00123456&amp;ptsigx=offline-sig&amp;r=0','0','登录成功！','');"
		return qqMockResponse(req, http.StatusOK, header, body), nil

	case "ssl.ptlogin2.graph.qq.com/check_sig":
		m.seen["check_sig"] = true
		if req.Method != http.MethodGet || req.URL.Query().Get("uin") != "o00123456" ||
			req.URL.Query().Get("ptsigx") != "offline-sig" || req.URL.Query().Get("r") != "0" {
			m.t.Fatalf("check_sig request mismatch: %s", req.URL.String())
		}
		if req.Header.Get("Referer") != "https://xui.ptlogin2.qq.com/" {
			m.t.Fatalf("check_sig referer mismatch: %q", req.Header.Get("Referer"))
		}
		cookieHeader := req.Header.Get("Cookie")
		for _, want := range []string{"qrsig=offline-qrsig", "uin=o00123456", "ptui_loginuin=o00123456"} {
			if !strings.Contains(cookieHeader, want) {
				m.t.Fatalf("check_sig cookie missing %q: %q", want, cookieHeader)
			}
		}
		// Folded Set-Cookie with an Expires comma and a second cookie on the same line.
		header.Add("Set-Cookie", "p_skey=offline-pskey; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT, skey=@offline-skey; Path=/; Domain=qq.com")
		header.Set("Location", offlineQQLoginJump)
		return qqMockResponse(req, http.StatusFound, header, ""), nil

	case "graph.qq.com/oauth2.0/authorize":
		m.seen["authorize"] = true
		rawBody, _ := io.ReadAll(req.Body)
		form, err := url.ParseQuery(string(rawBody))
		if err != nil || req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			m.t.Fatalf("authorize request invalid: method=%s ct=%q err=%v body=%s", req.Method, req.Header.Get("Content-Type"), err, rawBody)
		}
		checks := map[string]string{
			"response_type": "code",
			"client_id":     "100497308",
			"redirect_uri":  offlineQQRedirect,
			"scope":         "get_user_info,get_app_friends",
			"state":         "state",
			"from_ptlogin":  "1",
			"src":           "1",
			"update_auth":   "1",
			"openapi":       "1010_1030",
			"g_tk":          offlineQQExpectedGTK,
		}
		for key, want := range checks {
			if got := form.Get(key); got != want {
				m.t.Fatalf("authorize form %s=%q want %q", key, got, want)
			}
		}
		if form.Get("auth_time") == "" || form.Get("ui") == "" {
			m.t.Fatalf("authorize form missing auth_time/ui: %s", rawBody)
		}
		cookieHeader := req.Header.Get("Cookie")
		for _, want := range []string{"p_skey=offline-pskey", "skey=@offline-skey", "uin=o00123456"} {
			if !strings.Contains(cookieHeader, want) {
				m.t.Fatalf("authorize cookie missing %q: %q", want, cookieHeader)
			}
		}
		header.Add("Set-Cookie", "qq_oauth_cookie=offline-oauth-cookie; Path=/")
		header.Set("Location", "https://y.qq.com/portal/wx_redirect.html?login_type=1&code=offline-oauth-code&state=state")
		return qqMockResponse(req, http.StatusFound, header, ""), nil
	}

	if req.URL.Path == "/cgi-bin/musicu.fcg" &&
		(req.URL.Hostname() == "u.y.qq.com" || req.URL.Hostname() == "szu.y.qq.com" || req.URL.Hostname() == "shu.y.qq.com") {
		m.seen["music"] = true
		m.musicAttempt++
		if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			m.t.Fatalf("music login request invalid: method=%s ct=%q", req.Method, req.Header.Get("Content-Type"))
		}
		if req.Header.Get("Referer") != offlineQQRedirect || req.Header.Get("Origin") != "https://y.qq.com" {
			m.t.Fatalf("music login headers mismatch: Referer=%q Origin=%q", req.Header.Get("Referer"), req.Header.Get("Origin"))
		}
		cookieHeader := req.Header.Get("Cookie")
		for _, want := range []string{"login_type=1", "tmeLoginType=2", "p_skey=offline-pskey", "qq_oauth_cookie=offline-oauth-cookie"} {
			if !strings.Contains(cookieHeader, want) {
				m.t.Fatalf("music login cookie missing %q: %q", want, cookieHeader)
			}
		}
		var payload struct {
			Comm struct {
				TmeAppID     string `json:"tmeAppID"`
				TmeLoginType int    `json:"tmeLoginType"`
				Gtk          int64  `json:"g_tk"`
				Platform     string `json:"platform"`
				Ct           int    `json:"ct"`
				Cv           int    `json:"cv"`
			} `json:"comm"`
			Req struct {
				Module string `json:"module"`
				Method string `json:"method"`
				Param  struct {
					Code string `json:"code"`
				} `json:"param"`
			} `json:"req"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			m.t.Fatalf("music login payload decode: %v", err)
		}
		if payload.Comm.TmeAppID != "qqmusic" || payload.Comm.TmeLoginType != 2 || payload.Comm.Gtk != 1254008257 ||
			payload.Comm.Platform != "yqq" || payload.Comm.Ct != 24 || payload.Comm.Cv != 0 ||
			payload.Req.Module != "QQConnectLogin.LoginServer" || payload.Req.Method != "QQLogin" ||
			payload.Req.Param.Code != "offline-oauth-code" {
			m.t.Fatalf("music login payload mismatch: %+v", payload)
		}
		header.Add("Set-Cookie", "response_cookie=offline-response-cookie; Path=/; HttpOnly")
		body := m.loginData
		if body == "" {
			body = offlineQQLoginData
		}
		return qqMockResponse(req, http.StatusOK, header, body), nil
	}
	m.t.Fatalf("unexpected QQ QR request: %s %s", req.Method, req.URL)
	return nil, nil
}

func TestAdminQQQRLoginSavesGlobalCookie(t *testing.T) {
	mock := newAdminQQQRMock(t)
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

	mock.checkCode = "0"
	rec = qrAPIRequest(t, s, "qq_qr_check", "ticket="+url.QueryEscape(created.Ticket), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"uin":"123456"`) {
		t.Fatalf("qq_qr_check success status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{"offline-music-key", "offline-pskey", "offline-refresh-token"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("qq_qr_check leaked raw cookie %q in admin response", secret)
		}
	}
	for _, step := range []string{"show", "poll", "check_sig", "authorize", "music"} {
		if !mock.seen[step] {
			t.Fatalf("QQ QR flow skipped step %s", step)
		}
	}
	got := s.d.Cookies.Get(ctx, cookie.QQ)
	if got == oldCookie {
		t.Fatal("QQ cookie not replaced after QR success")
	}
	for _, want := range []string{
		"uin=123456", "musicid=123456", "qqmusic_uin=123456", "str_musicid=00123456",
		"musickey=Q_H_L_offline-music-key", "qqmusic_key=Q_H_L_offline-music-key", "qm_keyst=Q_H_L_offline-music-key",
		"refresh_key=offline-refresh-key", "refresh_token=offline-refresh-token", "psrf_qqrefresh_token=offline-refresh-token",
		"access_token=offline-access-token", "psrf_qqaccess_token=offline-access-token",
		"openid=offline-openid", "psrf_qqopenid=offline-openid",
		"unionid=offline-unionid", "psrf_qqunionid=offline-unionid",
		"nickname=测试用户", "qqmusic_avatar=https://y.gtimg.cn/avatar.jpg",
		"vipType=2", "encryptUin=offline-euin", "euin=offline-euin",
		"psrf_access_token_expiresAt=1893456000", "psrf_musickey_createtime=1766000000",
		"tmeLoginType=2", "login_type=1",
		"p_skey=offline-pskey", "skey=@offline-skey",
		"response_cookie=offline-response-cookie", "qq_oauth_cookie=offline-oauth-cookie",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("saved QQ cookie missing %q: %s", want, got)
		}
	}
}

func TestAdminQQQRFailsWithoutMusicTicketAndKeepsOldCookie(t *testing.T) {
	mock := newAdminQQQRMock(t)
	mock.checkCode = "0"
	mock.loginData = `{"code":0,"req":{"code":0,"data":{"musicid":"123456"}}}`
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
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = qrAPIRequest(t, s, "qq_qr_check", "ticket="+url.QueryEscape(created.Ticket), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"failed"`) ||
		!strings.Contains(rec.Body.String(), "未返回播放票据") {
		t.Fatalf("qq_qr_check missing ticket status=%d body=%s", rec.Code, rec.Body.String())
	}
	if mock.musicAttempt != 3 {
		t.Fatalf("expected all 3 QQ music endpoints to be tried, got %d", mock.musicAttempt)
	}
	if got := s.d.Cookies.Get(ctx, cookie.QQ); got != oldCookie {
		t.Fatalf("failed QR login changed QQ cookie: %q", got)
	}
}

type adminQQWXQRMock struct {
	t          *testing.T
	checkBody  string
	loginData  string
	seen       map[string]bool
	musicCalls int
}

func newAdminQQWXQRMock(t *testing.T) *adminQQWXQRMock {
	return &adminQQWXQRMock{t: t, seen: map[string]bool{}}
}

func (m *adminQQWXQRMock) RoundTrip(req *http.Request) (*http.Response, error) {
	header := http.Header{}
	body := ""
	switch req.URL.Hostname() + req.URL.Path {
	case "open.weixin.qq.com/connect/qrconnect":
		m.seen["create"] = true
		if !strings.Contains(req.Header.Get("User-Agent"), "Chrome/120.0.0.0") || req.Header.Get("Referer") != "https://y.qq.com/" {
			m.t.Fatalf("wx create headers mismatch: UA=%q Referer=%q", req.Header.Get("User-Agent"), req.Header.Get("Referer"))
		}
		q := req.URL.Query()
		if q.Get("appid") != "wx48db31d50e334801" || q.Get("scope") != "snsapi_login" ||
			!strings.HasPrefix(q.Get("state"), "songguo-") || q.Get("redirect_uri") != offlineWXRedirect {
			m.t.Fatalf("wx create query mismatch: %s", req.URL.RawQuery)
		}
		body = `window.QRLogin.uuid = "offline-wxuuid";`
	case "lp.open.weixin.qq.com/connect/l/qrconnect":
		m.seen["check"] = true
		if !strings.Contains(req.Header.Get("User-Agent"), "Chrome/120.0.0.0") ||
			req.Header.Get("Referer") != "https://open.weixin.qq.com/connect/qrconnect" ||
			req.URL.Query().Get("uuid") != "offline-wxuuid" || req.URL.Query().Get("_") == "" {
			m.t.Fatalf("wx check request mismatch: url=%s ua=%q referer=%q", req.URL, req.Header.Get("User-Agent"), req.Header.Get("Referer"))
		}
		body = m.checkBody
	default:
		if req.URL.Path != "/cgi-bin/musicu.fcg" ||
			(req.URL.Hostname() != "u.y.qq.com" && req.URL.Hostname() != "szu.y.qq.com" && req.URL.Hostname() != "shu.y.qq.com") {
			m.t.Fatalf("unexpected QQ WeChat QR request: %s", req.URL)
		}
		m.seen["music"] = true
		m.musicCalls++
		if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			req.Header.Get("Referer") != offlineWXRedirect || req.Header.Get("Origin") != "https://y.qq.com" ||
			req.Header.Get("Cookie") != "login_type=2" {
			m.t.Fatalf("wx music login headers mismatch: method=%s ct=%q referer=%q origin=%q cookie=%q",
				req.Method, req.Header.Get("Content-Type"), req.Header.Get("Referer"), req.Header.Get("Origin"), req.Header.Get("Cookie"))
		}
		var payload struct {
			Comm struct {
				TmeAppID     string `json:"tmeAppID"`
				TmeLoginType int    `json:"tmeLoginType"`
				Gtk          int64  `json:"g_tk"`
				Platform     string `json:"platform"`
				Ct           int    `json:"ct"`
				Cv           int    `json:"cv"`
			} `json:"comm"`
			Req struct {
				Module string `json:"module"`
				Method string `json:"method"`
				Param  struct {
					StrAppid string `json:"strAppid"`
					Code     string `json:"code"`
				} `json:"param"`
			} `json:"req"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			m.t.Fatalf("wx music login payload decode: %v", err)
		}
		if payload.Comm.TmeAppID != "qqmusic" || payload.Comm.TmeLoginType != 1 || payload.Comm.Gtk != 5381 ||
			payload.Comm.Platform != "yqq" || payload.Comm.Ct != 24 || payload.Comm.Cv != 0 ||
			payload.Req.Module != "music.login.LoginServer" || payload.Req.Method != "Login" ||
			payload.Req.Param.StrAppid != "wx48db31d50e334801" || payload.Req.Param.Code != "offline-wxcode" {
			m.t.Fatalf("wx music login payload mismatch: %+v", payload)
		}
		header.Add("Set-Cookie", "wx_response_ticket=offline-wx-set; Path=/")
		body = m.loginData
		if body == "" {
			body = `{"code":0,"req":{"code":0,"data":{"musicid":"777001","musickey":"W_X_offline-wx-key","refresh_token":"wx-refresh","access_token":"wx-access","openid":"wx-openid","unionid":"wx-unionid","nickname":"微信测试"}}}`
		}
	}
	return qqMockResponse(req, http.StatusOK, header, body), nil
}

func TestAdminQQWXQRLoginSavesGlobalCookie(t *testing.T) {
	mock := newAdminQQWXQRMock(t)
	mock.checkBody = `var wx_errcode=408;`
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
		!strings.Contains(created.Ticket, "state=songguo-") ||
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

	mock.checkBody = `var wx_errcode=402;`
	q := "type=wx&ticket=" + url.QueryEscape(created.Ticket)
	rec = qrAPIRequest(t, s, "qq_qr_check", q, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"expired"`) {
		t.Fatalf("qq_qr_check wx expired status=%d body=%s", rec.Code, rec.Body.String())
	}

	mock.checkBody = `var wx_errcode=404;`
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
	for _, step := range []string{"create", "check", "music"} {
		if !mock.seen[step] {
			t.Fatalf("WeChat QR flow skipped step %s", step)
		}
	}
	got := s.d.Cookies.Get(ctx, cookie.QQ)
	if got == oldCookie || strings.Contains(got, "offline-old") {
		t.Fatalf("QQ cookie not replaced after WeChat QR success: %q", got)
	}
	for _, want := range []string{
		"uin=777001", "musicid=777001", "qqmusic_uin=777001",
		"musickey=W_X_offline-wx-key", "qqmusic_key=W_X_offline-wx-key", "qm_keyst=W_X_offline-wx-key",
		"refresh_token=wx-refresh", "access_token=wx-access", "wxaccess_token=wx-access",
		"openid=wx-openid", "wxopenid=wx-openid", "unionid=wx-unionid", "wxunionid=wx-unionid",
		"nickname=微信测试", "tmeLoginType=1", "login_type=2", "wx_response_ticket=offline-wx-set",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("saved WeChat QQ cookie missing %q: %s", want, got)
		}
	}
	for _, unwanted := range []string{"psrf_qqrefresh_token", "psrf_qqaccess_token", "psrf_qqopenid", "psrf_qqunionid", "login_type=1"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("WeChat QQ cookie unexpectedly contains %q: %s", unwanted, got)
		}
	}
}

func TestAdminQQWXQRFailsWithoutMusicTicketAndKeepsOldCookie(t *testing.T) {
	mock := newAdminQQWXQRMock(t)
	mock.checkBody = `var wx_errcode=405; var wx_code='offline-wxcode';`
	mock.loginData = `{"code":0,"req":{"code":0,"data":{"musicid":"777001"}}}`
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
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = qrAPIRequest(t, s, "qq_qr_check", "type=wx&ticket="+url.QueryEscape(created.Ticket), true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"failed"`) ||
		!strings.Contains(rec.Body.String(), "未返回播放票据") {
		t.Fatalf("wx qr missing ticket status=%d body=%s", rec.Code, rec.Body.String())
	}
	if mock.musicCalls != 3 {
		t.Fatalf("expected all 3 WeChat QQ music endpoints to be tried, got %d", mock.musicCalls)
	}
	if got := s.d.Cookies.Get(ctx, cookie.QQ); got != oldCookie {
		t.Fatalf("failed WeChat QR login changed QQ cookie: %q", got)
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
		body = `{"code":200,"profile":{"userId":"888","nickname":"网易测试","avatarUrl":"https://p1.music.126.net/avatar.jpg"}}`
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
		!strings.Contains(rec.Body.String(), `"avatarUrl":"https://p1.music.126.net/avatar.jpg?param=1500y1500"`) {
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
