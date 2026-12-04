package qq

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/httpx"
)

const (
	qrShowAPI     = "https://ssl.ptlogin2.qq.com/ptqrshow"
	qrCheckAPI    = "https://ssl.ptlogin2.qq.com/ptqrlogin"
	wxQRConnect   = "https://open.weixin.qq.com/connect/qrconnect"
	wxQRCheckAPI  = "https://lp.open.weixin.qq.com/connect/l/qrconnect"
	wxRedirectURI = "https://y.qq.com/portal/wx_redirect.html?login_type=2&surl=https://y.qq.com/"
	wxAppID       = "wx48db31d50e334801"
	qrShowUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36"
	qrChromeUA    = "Mozilla/5.0 Chrome/119"
)

/* ---------- cookie map (insertion ordered, PHP assoc array) ---------- */

type loginCookieMap struct {
	keys []string
	vals map[string]string
}

func newLoginCookieMap() *loginCookieMap {
	return &loginCookieMap{vals: make(map[string]string, 16)}
}

func (m *loginCookieMap) set(k, v string) {
	if m == nil {
		return
	}
	if m.vals == nil {
		m.vals = make(map[string]string, 16)
	}
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
}

func (m *loginCookieMap) get(k string) string {
	if m == nil {
		return ""
	}
	return m.vals[k]
}

// emptyField mirrors PHP empty() for the string values stored here.
func (m *loginCookieMap) emptyField(k string) bool {
	if m == nil {
		return true
	}
	v, ok := m.vals[k]
	return !ok || v == "" || v == "0"
}

func (m *loginCookieMap) clone() *loginCookieMap {
	out := newLoginCookieMap()
	if m == nil {
		return out
	}
	for _, k := range m.keys {
		out.set(k, m.vals[k])
	}
	return out
}

func (m *loginCookieMap) obj() *OObj {
	o := newOObj()
	if m == nil {
		return o
	}
	for _, k := range m.keys {
		o.set(k, m.vals[k])
	}
	return o
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func normalizeLoginType(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	if t == "wx" || t == "wechat" || t == "weixin" {
		return "wx"
	}
	return "qq"
}

// hash33 mirrors QQLogin::hash33.
func hash33(s string) int64 {
	var h int64
	for i := 0; i < len(s); i++ {
		h = (h*33 + int64(s[i])) & 0x7fffffff
	}
	return h
}

// parseSetCookies extracts Set-Cookie name/value pairs in header order.
func parseSetCookies(h http.Header) *loginCookieMap {
	cookies := newLoginCookieMap()
	for _, line := range h.Values("Set-Cookie") {
		if i := strings.IndexByte(line, ';'); i >= 0 {
			line = line[:i]
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:eq])
		if name == "" || strings.ContainsAny(name, " \t") {
			continue
		}
		cookies.set(name, strings.TrimSpace(line[eq+1:]))
	}
	return cookies
}

// joinCookieMap mirrors QQLogin::joinCookieMap (ksort + "; " join).
func joinCookieMap(cookies *loginCookieMap) string {
	if cookies == nil {
		return ""
	}
	sorted := append([]string(nil), cookies.keys...)
	sort.Strings(sorted)
	parts := make([]string, 0, len(sorted))
	for _, k := range sorted {
		if strings.TrimSpace(k) == "" {
			continue
		}
		parts = append(parts, k+"="+cookies.vals[k])
	}
	return strings.Join(parts, "; ")
}

// normalizeMusicCookies mirrors QQLogin::normalizeMusicCookies.
func normalizeMusicCookies(cookies *loginCookieMap) *loginCookieMap {
	result := cookies.clone()
	if result.emptyField("uin") {
		result.set("uin", firstNonEmptyStr(
			result.get("ptui_loginuin"), result.get("luin"), result.get("pt2gguin"),
			result.get("superuin"), result.get("p_uin"), result.get("musicid"),
			result.get("userid"), result.get("wxuin"),
		))
	}
	if result.emptyField("qqmusic_key") {
		result.set("qqmusic_key", firstNonEmptyStr(
			result.get("p_skey"), result.get("skey"), result.get("musickey"),
		))
	}
	if result.emptyField("qm_keyst") {
		result.set("qm_keyst", result.get("qqmusic_key"))
	}
	return result
}

/* ---------- QQ QR login ---------- */

func (s *server) createQRLogin(ctx context.Context) (*OObj, error) {
	t := strconv.FormatFloat(float64(time.Now().UnixNano())/1e9, 'f', 17, 64)
	params := urlEnc(
		"appid", "716027609", "e", "2", "l", "M", "s", "3", "d", "72",
		"v", "4", "t", t, "daid", "383", "pt_3rd_aid", "100497308",
	)
	target := qrShowAPI + "?" + params
	resp, err := s.do(ctx, "GET", target, nil,
		map[string]string{"User-Agent": qrShowUA}, false, 25*time.Second, true)
	if err != nil {
		return nil, errParse("qq qr show http status 0")
	}
	if resp.Status != 200 {
		return nil, errParse(fmt.Sprintf("qq qr show http status %d", resp.Status))
	}
	qrsig := strings.TrimSpace(parseSetCookies(resp.Header).get("qrsig"))
	if qrsig == "" {
		return nil, errParse("qq qr show missing qrsig")
	}
	key := urlEnc("qrsig", qrsig)
	return objOf(
		"source", "qq",
		"key", key,
		"image_url", "data:image/png;base64,"+base64.StdEncoding.EncodeToString(resp.Body),
		"expires_at", time.Now().Unix()+120,
		"extra", objOf("qrsig", qrsig),
	), nil
}

// parseQQQRCheck mirrors QQLogin::parseQQQRCheck.
func parseQQQRCheck(raw string) (code, message, redirect string) {
	ms := reQuotedSingle.FindAllStringSubmatch(raw, -1)
	if len(ms) >= 5 {
		return ms[0][1], ms[4][1], ms[2][1]
	}
	return "", raw, ""
}

var reQuotedSingle = regexp.MustCompile(`'([^']*)'`)

func mapQQQRStatus(code string) string {
	switch code {
	case "0":
		return "success"
	case "65":
		return "expired"
	case "66":
		return "waiting"
	case "67":
		return "scanned"
	}
	return "failed"
}

func mapWXQRStatus(code string) string {
	switch code {
	case "405":
		return "success"
	case "402":
		return "expired"
	case "404":
		return "scanned"
	case "408":
		return "waiting"
	}
	return "failed"
}

func wxQRMessage(code, raw string) string {
	switch code {
	case "405":
		return "登录成功"
	case "402":
		return "二维码已过期"
	case "404":
		return "已扫码，请在微信中确认"
	case "408":
		return "等待扫码中"
	}
	return strings.TrimSpace(raw)
}

func (s *server) checkQRLogin(ctx context.Context, key string) (*OObj, error) {
	values, err := url.ParseQuery(key)
	if err != nil {
		values = url.Values{}
	}
	qrsig := strings.TrimSpace(values.Get("qrsig"))
	if qrsig == "" {
		return nil, errParse("qq qr login key missing qrsig")
	}
	params := urlEnc(
		"u1", "https://graph.qq.com/oauth2.0/login_jump",
		"ptqrtoken", itoa64(hash33(qrsig)),
		"ptredirect", "100", "h", "1", "t", "1", "g", "1",
		"from_ui", "1", "ptlang", "2052",
		"action", "0-0-"+strconv.FormatInt(time.Now().UnixMilli(), 10),
		"js_ver", "21072115", "js_type", "1", "login_sig", "",
		"pt_uistyle", "40", "aid", "716027609", "daid", "383",
		"pt_3rd_aid", "100497308", "has_onekey", "1", "pttype", "1",
		"service", "ptqrlogin", "nodirect", "0",
	)
	target := qrCheckAPI + "?" + params
	resp, _ := s.do(ctx, "GET", target, nil, map[string]string{
		"User-Agent": qrShowUA,
		"Referer":    "https://xui.ptlogin2.qq.com/",
		"Cookie":     "qrsig=" + qrsig,
	}, false, 25*time.Second, true)

	var header http.Header
	body := ""
	if resp != nil {
		header = resp.Header
		body = string(resp.Body)
	}

	code, message, redirectURL := parseQQQRCheck(body)
	status := mapQQQRStatus(code)
	extra := objOf("code", code)
	result := objOf(
		"source", "qq",
		"key", key,
		"status", status,
		"message", message,
		"extra", extra,
	)
	if status != "success" {
		return result, nil
	}

	cookies := parseSetCookies(header)
	if redirectURL != "" {
		redirectCookies, err := s.fetchRedirectCookies(ctx, redirectURL, cookies)
		if err != nil {
			extra.set("redirect_error", err.Error())
		} else {
			for _, k := range redirectCookies.keys {
				cookies.set(k, redirectCookies.vals[k])
			}
		}
	}
	musicCookies := normalizeMusicCookies(cookies)
	result.set("cookies", musicCookies.obj())
	result.set("cookie", joinCookieMap(musicCookies))
	return result, nil
}

/* ---------- WeChat QR login ---------- */

func (s *server) createWXQRLogin(ctx context.Context) (*OObj, error) {
	state := "music-lib-" + strconv.FormatInt(time.Now().Unix(), 10)
	params := urlEnc(
		"appid", wxAppID,
		"redirect_uri", wxRedirectURI,
		"response_type", "code",
		"scope", "snsapi_login",
		"state", state,
		"href", "https://y.qq.com/mediastyle/music_v17/src/css/popup_wechat.css#wechat_redirect",
	)
	loginURL := wxQRConnect + "?" + params

	body, err := s.get(ctx, loginURL, map[string]string{
		"User-Agent": qrChromeUA,
		"Referer":    "https://y.qq.com/",
	})
	if err != nil {
		return nil, err
	}
	uuid := parseWXQRUUID(string(body))
	if uuid == "" {
		return nil, errParse("qq wx qr connect missing uuid")
	}
	key := urlEnc("type", "wx", "uuid", uuid, "state", state)
	return objOf(
		"source", "qq",
		"key", key,
		"url", loginURL,
		"image_url", "https://open.weixin.qq.com/connect/qrcode/"+rawURLEncode(uuid),
		"expires_at", time.Now().Unix()+300,
		"extra", objOf("login_type", "wx", "uuid", uuid),
	), nil
}

var (
	reWXQRUUIDPatterns = []*regexp.Regexp{
		regexp.MustCompile(`connect/l/qrconnect\\?uuid=([A-Za-z0-9_-]+)`),
		regexp.MustCompile(`window\.QRLogin\.uuid\s*=\s*"([^"]+)"`),
		regexp.MustCompile(`/connect/qrcode/([A-Za-z0-9_-]+)`),
	}
	reWXErrCode = regexp.MustCompile(`wx_errcode\s*=\s*'?([0-9]+)'?`)
	reWXCode    = regexp.MustCompile(`wx_code\s*=\s*["']([^"']*)["']`)
)

func parseWXQRUUID(raw string) string {
	for _, p := range reWXQRUUIDPatterns {
		if m := p.FindStringSubmatch(raw); m != nil {
			if v := strings.TrimSpace(m[1]); v != "" {
				return v
			}
		}
	}
	return ""
}

func parseWXQRCheck(raw string) (code, wxCode string) {
	if m := reWXErrCode.FindStringSubmatch(raw); m != nil {
		code = strings.TrimSpace(m[1])
	}
	if m := reWXCode.FindStringSubmatch(raw); m != nil {
		wxCode = strings.TrimSpace(m[1])
	}
	return code, wxCode
}

func (s *server) checkWXQRLogin(ctx context.Context, key string) (*OObj, error) {
	values, err := url.ParseQuery(key)
	if err != nil {
		values = url.Values{}
	}
	uuid := strings.TrimSpace(values.Get("uuid"))
	state := strings.TrimSpace(values.Get("state"))
	if uuid == "" {
		return nil, errParse("qq wx qr login key missing uuid")
	}
	if state == "" {
		state = "STATE"
	}

	params := urlEnc("uuid", uuid, "_", strconv.FormatInt(time.Now().UnixMilli(), 10))
	body, err := s.get(ctx, wxQRCheckAPI+"?"+params, map[string]string{
		"User-Agent": qrChromeUA,
		"Referer":    wxQRConnect,
	})
	if err != nil {
		return nil, err
	}

	code, wxCode := parseWXQRCheck(string(body))
	status := mapWXQRStatus(code)
	extra := objOf("code", code, "login_type", "wx")
	result := objOf(
		"source", "qq",
		"key", key,
		"status", status,
		"message", wxQRMessage(code, string(body)),
		"extra", extra,
	)
	if status != "success" {
		return result, nil
	}
	if wxCode == "" {
		result.set("status", "failed")
		result.set("message", "wechat auth code missing")
		return result, nil
	}

	cookies, endpoint, err := s.fetchWXLoginCookies(ctx, wxCode)
	if err != nil {
		result.set("status", "failed")
		result.set("message", err.Error())
		return result, nil
	}
	extra.set("endpoint", endpoint)
	extra.set("state", state)
	musicCookies := normalizeMusicCookies(cookies)
	result.set("cookies", musicCookies.obj())
	result.set("cookie", joinCookieMap(musicCookies))
	return result, nil
}

// wxLoginDataCookies mirrors QQLogin::wxLoginDataCookies.
func wxLoginDataCookies(data *OObj) *loginCookieMap {
	result := newLoginCookieMap()
	value := func(keys ...string) string {
		for _, k := range keys {
			v := data.get(k)
			if v == nil {
				continue
			}
			switch x := v.(type) {
			case string:
				if t := strings.TrimSpace(x); t != "" {
					return t
				}
			case json.Number:
				if i, err := strconv.ParseInt(string(x), 10, 64); err == nil {
					if i > 0 {
						return strconv.FormatInt(i, 10)
					}
					continue
				}
				if f, err := strconv.ParseFloat(string(x), 64); err == nil && f > 0 {
					return strconv.FormatInt(int64(f), 10)
				}
			}
		}
		return ""
	}
	if id := value("musicid", "musicId", "userid", "user_id", "uin"); id != "" {
		result.set("musicid", id)
	}
	if k := value("musickey", "music_key", "qqmusic_key", "qm_keyst", "strMusicKey"); k != "" {
		result.set("musickey", k)
		result.set("qqmusic_key", k)
		result.set("qm_keyst", k)
	}
	if rk := value("refresh_key", "refreshKey"); rk != "" {
		result.set("refresh_key", rk)
	}
	if rt := value("refresh_token", "refreshToken"); rt != "" {
		result.set("refresh_token", rt)
	}
	if oid := value("openid", "openId", "wxopenid", "strOpenid"); oid != "" {
		result.set("openid", oid)
		result.set("wxopenid", oid)
	}
	if uid := value("unionid", "unionId", "wxunionid", "strUnionid"); uid != "" {
		result.set("unionid", uid)
		result.set("wxunionid", uid)
	}
	if at := value("access_token", "accessToken", "wxaccess_token"); at != "" {
		result.set("wxaccess_token", at)
	}
	return result
}

// fetchWXLoginCookies mirrors QQLogin::fetchWXLoginCookies; it returns the
// cookie map plus the endpoint label kept in extra.
func (s *server) fetchWXLoginCookies(ctx context.Context, wxCode string) (*loginCookieMap, string, error) {
	payload := jsonBody(objOf(
		"comm", objOf(
			"tmeAppID", "qqmusic",
			"tmeLoginType", "1",
			"g_tk", 5381,
			"platform", "yqq",
			"ct", 24,
			"cv", 0,
		),
		"req", objOf(
			"module", "music.login.LoginServer",
			"method", "Login",
			"param", objOf("strAppid", wxAppID, "code", wxCode),
		),
	))
	headers := map[string]string{
		"User-Agent":   qrChromeUA,
		"Referer":      wxRedirectURI,
		"Origin":       "https://y.qq.com",
		"Accept":       "*/*",
		"Content-Type": "application/x-www-form-urlencoded",
		"Cookie":       "login_type=2",
	}
	endpoints := []string{
		"https://u.y.qq.com/cgi-bin/musicu.fcg",
		"https://szu.y.qq.com/cgi-bin/musicu.fcg",
		"https://shu.y.qq.com/cgi-bin/musicu.fcg",
	}
	var lastErr error
	for _, apiURL := range endpoints {
		resp, err := s.do(ctx, "POST", apiURL, payload, headers, false, 25*time.Second, true)
		if err != nil {
			lastErr = errParse("qq wx login http status 0")
			continue
		}
		if resp.Status != 200 {
			lastErr = errParse(fmt.Sprintf("qq wx login http status %d", resp.Status))
			continue
		}
		parsed, ok := decodeObj(resp.Body)
		if !ok {
			lastErr = errParse("qq wx login json parse error")
			continue
		}
		req := jobj(parsed.get("req"))
		if jint(jissetDefault(parsed.get("code"), -1)) != 0 || jint(jissetDefault(req.get("code"), -1)) != 0 {
			msg := firstNonEmptyStr(
				jstr(req.get("message")), jstr(req.get("msg")),
				jstr(parsed.get("message")), jstr(parsed.get("msg")),
			)
			lastErr = errParse("qq wx login api error: " + msg)
			continue
		}
		cookies := parseSetCookies(resp.Header)
		dataCookies := wxLoginDataCookies(jobj(req.get("data")))
		for _, k := range dataCookies.keys {
			if cookies.emptyField(k) {
				cookies.set(k, dataCookies.get(k))
			}
		}
		return cookies, apiURL, nil
	}
	if lastErr == nil {
		lastErr = errParse("qq wx login failed")
	}
	return nil, "", lastErr
}

/* ---------- redirect cookie crawl ---------- */

var reAbsURL = regexp.MustCompile(`(?i)^https?://`)

func resolveLoginURL(base, loc string) string {
	if reAbsURL.MatchString(loc) {
		return loc
	}
	u, err := url.Parse(base)
	scheme := "https"
	host := ""
	path := "/"
	if err == nil {
		if u.Scheme != "" {
			scheme = u.Scheme
		}
		host = u.Host
		if u.Path != "" {
			path = u.Path
		}
	}
	if strings.HasPrefix(loc, "/") {
		return scheme + "://" + host + loc
	}
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		path = path[:i+1]
	} else {
		path = "/"
	}
	return scheme + "://" + host + path + loc
}

// fetchRedirectCookies mirrors QQLogin::fetchRedirectCookies (max 8 hops).
func (s *server) fetchRedirectCookies(ctx context.Context, redirectURL string, cookies *loginCookieMap) (*loginCookieMap, error) {
	collected := cookies.clone()
	currentURL := strings.TrimSpace(redirectURL)
	referer := "https://y.qq.com/"
	for i := 0; i < 8 && currentURL != ""; i++ {
		resp, err := s.do(ctx, "GET", currentURL, nil, map[string]string{
			"User-Agent": qrChromeUA,
			"Referer":    referer,
			"Cookie":     joinCookieMap(collected),
		}, false, 20*time.Second, true)
		if err != nil {
			break
		}
		setCookies := parseSetCookies(resp.Header)
		for _, k := range setCookies.keys {
			collected.set(k, setCookies.vals[k])
		}
		location := strings.TrimSpace(resp.Header.Get("Location"))
		if location == "" || resp.Status < 300 || resp.Status >= 400 {
			break
		}
		prevURL := currentURL
		currentURL = resolveLoginURL(prevURL, location)
		referer = prevURL
	}
	return collected, nil
}

/* ---------- handlers ---------- */

func (s *server) handleLoginQR(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var data *OObj
	var err error
	if normalizeLoginType(httpx.QDefault(r, "type", "qq")) == "wx" {
		data, err = s.createWXQRLogin(ctx)
	} else {
		data, err = s.createQRLogin(ctx)
	}
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	httpx.OK0(w, data)
}

func (s *server) handleLoginCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key := httpx.Q(r, "key")
	if key == "" {
		httpx.Fail(w, 400, "缺少 key")
		return
	}
	var result *OObj
	var err error
	if normalizeLoginType(httpx.QDefault(r, "type", "qq")) == "wx" {
		result, err = s.checkWXQRLogin(ctx, key)
	} else {
		result, err = s.checkQRLogin(ctx, key)
	}
	if err != nil {
		httpx.Fail(w, 500, err.Error())
		return
	}
	if jstr(result.get("status")) == "success" {
		cookieStr := jstr(result.get("cookie"))
		saved := false
		if s.d.Cookies != nil {
			_, saved = s.d.Cookies.Save(ctx, cookie.QQ, cookieStr)
		}
		if !saved {
			dir := filepath.Join(s.d.Cfg.DataDir, "qq")
			if err := os.MkdirAll(dir, 0o775); err == nil {
				_ = os.WriteFile(filepath.Join(dir, "cookies.txt"), []byte(cookieStr), 0o644)
			}
		}
	}
	httpx.OK0(w, result)
}
