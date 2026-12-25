package qq

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/httpx"
)

const (
	qrShowAPI         = "https://ssl.ptlogin2.qq.com/ptqrshow"
	qrCheckAPI        = "https://ssl.ptlogin2.qq.com/ptqrlogin"
	qqLoginJumpAPI    = "https://graph.qq.com/oauth2.0/login_jump"
	qqAuthorizeAPI    = "https://graph.qq.com/oauth2.0/authorize"
	qqConnectAppID    = "100497308"
	qqRedirectURI     = "https://y.qq.com/portal/wx_redirect.html?login_type=1&surl=https://y.qq.com/"
	wxQRConnect       = "https://open.weixin.qq.com/connect/qrconnect"
	wxQRCheckAPI      = "https://lp.open.weixin.qq.com/connect/l/qrconnect"
	wxRedirectURI     = "https://y.qq.com/portal/wx_redirect.html?login_type=2&surl=https://y.qq.com/"
	wxAppID           = "wx48db31d50e334801"
	qqDesktopUA       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	formContentType   = "application/x-www-form-urlencoded"
	qqLoginRequestFmt = "QQ 登录接口返回格式异常"
)

var qqMusicEndpoints = []string{
	"https://u.y.qq.com/cgi-bin/musicu.fcg",
	"https://szu.y.qq.com/cgi-bin/musicu.fcg",
	"https://shu.y.qq.com/cgi-bin/musicu.fcg",
}

// qqExcludedProfileCookieFields mirrors Songguo's outbound Cookie filter:
// profile text may contain Chinese/emoji and must never be sent in a raw
// Cookie header. They are still retained in the stored session.
var qqExcludedProfileCookieFields = map[string]bool{
	"nick":           true,
	"nickname":       true,
	"name":           true,
	"ptnick":         true,
	"qq_nickname":    true,
	"headpic":        true,
	"avatar":         true,
	"avatarurl":      true,
	"headimg":        true,
	"qqmusic_avatar": true,
	"head_url":       true,
}

/* ---------- cookie map (insertion ordered, PHP assoc array) ---------- */

type loginCookieMap struct {
	keys []string
	vals map[string]string
}

func newLoginCookieMap() *loginCookieMap {
	return &loginCookieMap{vals: make(map[string]string, 16)}
}

func (m *loginCookieMap) set(k, v string) {
	if m == nil || k == "" {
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

// qqGtkHash mirrors Songguo's qqGtkHash for web OAuth/legacy music endpoints.
func qqGtkHash(skey string) int64 {
	var h int32 = 5381
	for _, r := range skey {
		h += (h << 5) + int32(r)
	}
	return int64(h & 0x7fffffff)
}

func randomUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		n := time.Now().UnixNano()
		return fmt.Sprintf("%08x-0000-4000-8000-%012x", uint32(n>>32), uint64(n)&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

/* ---------- Set-Cookie parsing ---------- */

func validCookieToken(name string) bool {
	if name == "" {
		return false
	}
	const extra = "!#$%&'*+-.^_`|~"
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte(extra, c) >= 0 {
			continue
		}
		return false
	}
	return true
}

// splitFoldedSetCookies safely splits comma-folded Set-Cookie values without
// breaking commas inside quoted values or Expires dates.
func splitFoldedSetCookies(raw string) []string {
	var segments []string
	start := 0
	inQuotes := false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '"' {
			inQuotes = !inQuotes
			continue
		}
		if inQuotes || raw[i] != ',' {
			continue
		}
		rest := raw[i+1:]
		limit := len(rest)
		if j := strings.IndexByte(rest, ';'); j >= 0 && j < limit {
			limit = j
		}
		if j := strings.IndexByte(rest, ','); j >= 0 && j < limit {
			limit = j
		}
		nextEq := strings.IndexByte(rest, '=')
		if nextEq >= 1 && nextEq < limit && validCookieToken(strings.TrimSpace(rest[:nextEq])) {
			segments = append(segments, raw[start:i])
			start = i + 1
		}
	}
	segments = append(segments, raw[start:])
	return segments
}

func leadingCookiePair(entry string) string {
	inQuotes := false
	for i := 0; i < len(entry); i++ {
		switch entry[i] {
		case '"':
			inQuotes = !inQuotes
		case ';':
			if !inQuotes {
				return entry[:i]
			}
		}
	}
	return entry
}

func parseCookiePair(segment string) (name, value string, ok bool) {
	eq := strings.IndexByte(segment, '=')
	if eq <= 0 {
		return "", "", false
	}
	name = strings.TrimSpace(segment[:eq])
	if !validCookieToken(name) {
		return "", "", false
	}
	rawVal := strings.TrimSpace(segment[eq+1:])
	if len(rawVal) >= 2 && rawVal[0] == '"' && rawVal[len(rawVal)-1] == '"' {
		rawVal = rawVal[1 : len(rawVal)-1]
	}
	return name, rawVal, true
}

// parseSetCookieValues mirrors Songguo parseResponseCookies: it tolerates
// domains that strict cookie jars reject and folded comma-delimited headers.
func parseSetCookieValues(values []string) *loginCookieMap {
	out := newLoginCookieMap()
	keep := func(name, value string) {
		if name == "" {
			return
		}
		if value != "" || strings.TrimSpace(out.get(name)) == "" {
			out.set(name, value)
		}
	}
	for _, raw := range values {
		for _, entry := range splitFoldedSetCookies(raw) {
			if name, value, ok := parseCookiePair(leadingCookiePair(entry)); ok {
				keep(name, value)
			}
		}
	}
	return out
}

// parseSetCookies extracts Set-Cookie name/value pairs in header order.
func parseSetCookies(h http.Header) *loginCookieMap {
	return parseSetCookieValues(h.Values("Set-Cookie"))
}

func mergeResponseCookies(target *loginCookieMap, h http.Header) {
	parsed := parseSetCookies(h)
	for _, k := range parsed.keys {
		v := parsed.get(k)
		if v != "" || strings.TrimSpace(target.get(k)) == "" {
			target.set(k, v)
		}
	}
}

func cookieStorageValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == ';':
			b.WriteString("%3B")
		case c < 0x20 || c == 0x7f:
			// Never persist header/control injection characters.
		default:
			b.WriteByte(c)
		}
	}
	return strings.TrimSpace(b.String())
}

// joinCookieMap mirrors Songguo joinCookies: filter blanks and sort by key.
func joinCookieMap(cookies *loginCookieMap) string {
	if cookies == nil {
		return ""
	}
	keys := append([]string(nil), cookies.keys...)
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		v := cookieStorageValue(cookies.get(k))
		if k == "" || v == "" || !validCookieToken(k) {
			continue
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, "; ")
}

func isCookieOctet(c byte) bool {
	return c >= 0x21 && c <= 0x7e && c != '"' && c != ',' && c != ';' && c != '\\'
}

func encodeQQCookieValue(value string) string {
	all := true
	for i := 0; i < len(value); i++ {
		if !isCookieOctet(value[i]) {
			all = false
			break
		}
	}
	if all {
		return value
	}
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if isCookieOctet(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// qqRequestCookie mirrors Songguo qqRequestCookie: drop non-ASCII profile
// fields and percent-encode any remaining non-octet bytes.
func qqRequestCookie(cookies *loginCookieMap) string {
	if cookies == nil {
		return ""
	}
	keys := append([]string(nil), cookies.keys...)
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := strings.TrimSpace(cookies.get(k))
		if v == "" || !validCookieToken(k) {
			continue
		}
		lower := strings.ToLower(k)
		if qqExcludedProfileCookieFields[lower] || strings.HasPrefix(lower, "ptnick_") {
			continue
		}
		parts = append(parts, k+"="+encodeQQCookieValue(v))
	}
	return strings.Join(parts, "; ")
}

// ---------- QQ QR login helpers ----------

func normalizeQQNumericUin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimLeft(trimmed, "oO")
	if trimmed == "" {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return ""
		}
	}
	trimmed = strings.TrimLeft(trimmed, "0")
	if trimmed == "" {
		return ""
	}
	return trimmed
}

func primitiveText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), true
	case json.Number:
		return strings.TrimSpace(string(x)), true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	default:
		return "", false
	}
}

// qqLoginDataCookies mirrors Songguo qqLoginDataCookies: retain every
// primitive field and map provider-specific aliases to canonical cookies.
func qqLoginDataCookies(data *OObj, loginType string) *loginCookieMap {
	out := newLoginCookieMap()
	if data != nil {
		for _, k := range data.keys {
			if text, ok := primitiveText(data.get(k)); ok && text != "" {
				out.set(k, text)
			}
		}
	}
	value := func(keys ...string) string {
		if data == nil {
			return ""
		}
		for _, k := range keys {
			if text, ok := primitiveText(data.get(k)); ok && text != "" {
				return text
			}
		}
		return ""
	}
	if id := value("musicid", "musicId", "str_musicid", "strMusicid", "userid", "user_id", "uin"); id != "" {
		out.set("musicid", id)
		out.set("str_musicid", id)
		out.set("uin", id)
		out.set("qqmusic_uin", id)
	}
	if key := value("musickey", "music_key", "qqmusic_key", "qm_keyst", "strMusicKey", "str_music_key"); key != "" {
		out.set("musickey", key)
		out.set("qqmusic_key", key)
		out.set("qm_keyst", key)
	}
	if rk := value("refresh_key", "refreshKey"); rk != "" {
		out.set("refresh_key", rk)
	}
	if rt := value("refresh_token", "refreshToken"); rt != "" {
		out.set("refresh_token", rt)
		if loginType == "1" {
			out.set("psrf_qqrefresh_token", rt)
		}
	}
	if at := value("access_token", "accessToken", "wxaccess_token"); at != "" {
		out.set("access_token", at)
		if loginType == "1" {
			out.set("psrf_qqaccess_token", at)
		} else {
			out.set("wxaccess_token", at)
		}
	}
	if oid := value("openid", "openId", "wxopenid", "strOpenid"); oid != "" {
		out.set("openid", oid)
		if loginType == "1" {
			out.set("psrf_qqopenid", oid)
		} else {
			out.set("wxopenid", oid)
		}
	}
	if uid := value("unionid", "unionId", "wxunionid", "strUnionid"); uid != "" {
		out.set("unionid", uid)
		if loginType == "1" {
			out.set("psrf_qqunionid", uid)
		} else {
			out.set("wxunionid", uid)
		}
	}
	if nick := value("nickname", "nick", "name"); nick != "" {
		out.set("nickname", nick)
	}
	if avatar := value("avatar", "avatarUrl", "headpic", "head_url"); avatar != "" {
		out.set("qqmusic_avatar", avatar)
	}
	if vip := value("vipType", "vip_type", "viptype"); vip != "" {
		out.set("vipType", vip)
	}
	if euin := value("encryptUin", "encrypt_uin", "encryptuin"); euin != "" {
		out.set("encryptUin", euin)
		out.set("euin", euin)
	}
	if exp := value("expired_at", "expiredAt"); exp != "" {
		out.set("psrf_access_token_expiresAt", exp)
	}
	if created := value("musickeyCreateTime", "musicKeyCreateTime"); created != "" {
		out.set("psrf_musickey_createtime", created)
	}
	rawMusicKey := value("musickey", "music_key", "qqmusic_key", "qm_keyst", "strMusicKey", "str_music_key")
	explicitTmeType := value("tmeLoginType")
	resolvedTmeType := "2"
	switch {
	case strings.HasPrefix(strings.ToUpper(rawMusicKey), "W_X"):
		resolvedTmeType = "1"
	case strings.HasPrefix(strings.ToUpper(rawMusicKey), "Q_H_L_"):
		resolvedTmeType = "2"
	case explicitTmeType == "1" || explicitTmeType == "2":
		resolvedTmeType = explicitTmeType
	case loginType == "2":
		resolvedTmeType = "1"
	}
	out.set("tmeLoginType", resolvedTmeType)
	out.set("login_type", loginType)
	return out
}

// normalizeQQQRCookies mirrors Songguo normalizeQqQrCookies. It never promotes
// generic QQ web cookies (p_skey/skey) to a QQ Music playback ticket.
func normalizeQQQRCookies(values *loginCookieMap) *loginCookieMap {
	out := values.clone()
	if values == nil {
		return out
	}
	uin := ""
	for _, k := range []string{
		"musicid", "str_musicid", "uin", "qqmusic_uin", "ptui_loginuin", "luin",
		"pt2gguin", "superuin", "p_uin", "userid", "wxuin",
	} {
		if normalized := normalizeQQNumericUin(values.get(k)); normalized != "" {
			uin = normalized
			break
		}
	}
	if uin == "" {
		for _, k := range []string{
			"uin", "ptui_loginuin", "luin", "pt2gguin", "superuin", "p_uin",
			"musicid", "str_musicid", "qqmusic_uin", "userid", "wxuin",
		} {
			if v := strings.TrimSpace(values.get(k)); v != "" {
				uin = v
				break
			}
		}
	}
	if uin != "" {
		out.set("uin", uin)
		canonicalNumeric := normalizeQQNumericUin(uin) != ""
		if canonicalNumeric || normalizeQQNumericUin(out.get("musicid")) == "" {
			out.set("musicid", uin)
		}
		if canonicalNumeric || normalizeQQNumericUin(out.get("qqmusic_uin")) == "" {
			out.set("qqmusic_uin", uin)
		}
	}
	musicKey := ""
	for _, k := range []string{"qm_keyst", "qqmusic_key", "musickey", "music_key", "strMusicKey", "str_music_key"} {
		if v := strings.TrimSpace(values.get(k)); v != "" {
			musicKey = v
			break
		}
	}
	if musicKey != "" {
		out.set("musickey", musicKey)
		out.set("qqmusic_key", musicKey)
		out.set("qm_keyst", musicKey)
	}
	return out
}

func buildQQConnectLoginPayload(gTk int64, code string) []byte {
	payload := objOf(
		"comm", objOf(
			"tmeAppID", "qqmusic",
			"tmeLoginType", 2,
			"g_tk", gTk,
			"platform", "yqq",
			"ct", 24,
			"cv", 0,
		),
		"req", objOf(
			"module", "QQConnectLogin.LoginServer",
			"method", "QQLogin",
			"param", objOf("code", code),
		),
	)
	return jsonBody(payload)
}

func parseQQQRAuthorization(callbackURL string) (string, string, error) {
	raw := strings.ReplaceAll(strings.TrimSpace(callbackURL), "&amp;", "&")
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") ||
		!strings.EqualFold(parsed.Host, "ssl.ptlogin2.graph.qq.com") || parsed.Path != "/check_sig" {
		return "", "", fmt.Errorf("QQ 授权完成，但 check_sig 回调地址无效，请刷新二维码重试")
	}
	uin := strings.TrimSpace(parsed.Query().Get("uin"))
	ptsigx := strings.TrimSpace(parsed.Query().Get("ptsigx"))
	if uin == "" || ptsigx == "" {
		return "", "", fmt.Errorf("QQ 授权完成，但登录回调缺少 uin 或 ptsigx，请刷新二维码重试")
	}
	return uin, ptsigx, nil
}

func parseQqOAuthCode(baseURL, location string) string {
	base, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	loc, err := url.Parse(strings.TrimSpace(location))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(base.ResolveReference(loc).Query().Get("code"))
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
		map[string]string{"User-Agent": qqDesktopUA, "Referer": "https://y.qq.com/"}, true, 25*time.Second, true)
	if err != nil {
		return nil, errParse("qq qr show http status 0")
	}
	if resp.Status != 200 {
		return nil, errParse(fmt.Sprintf("qq qr show http status %d", resp.Status))
	}
	if len(resp.Body) == 0 {
		return nil, errParse("qq qr image empty")
	}
	qrCookies := parseSetCookies(resp.Header)
	qrsig := strings.TrimSpace(qrCookies.get("qrsig"))
	if qrsig == "" {
		return nil, errParse("qq qr show missing qrsig")
	}
	pairs := []string{"qrsig", qrsig}
	for _, k := range qrCookies.keys {
		if k == "qrsig" {
			continue
		}
		if v := strings.TrimSpace(qrCookies.get(k)); v != "" {
			pairs = append(pairs, k, v)
		}
	}
	key := urlEnc(pairs...)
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
	if len(ms) < 5 {
		return "", "QQ 登录状态返回格式异常", ""
	}
	code = ms[0][1]
	message = ms[4][1]
	if strings.TrimSpace(message) == "" {
		message = "QQ 登录失败（" + code + "）"
	}
	return code, message, ms[2][1]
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

func wxQRMessage(code string) string {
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
	if strings.TrimSpace(code) != "" {
		return "微信登录状态异常（" + strings.TrimSpace(code) + "）"
	}
	return "微信登录状态异常"
}

func setQQCookieHeader(headers map[string]string, cookies *loginCookieMap) {
	if value := qqRequestCookie(cookies); value != "" {
		headers["Cookie"] = value
	} else {
		delete(headers, "Cookie")
	}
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
	cookies := newLoginCookieMap()
	cookies.set("qrsig", qrsig)
	for k, vals := range values {
		if k == "qrsig" || len(vals) == 0 {
			continue
		}
		if v := strings.TrimSpace(vals[0]); v != "" {
			cookies.set(k, v)
		}
	}
	params := urlEnc(
		"u1", qqLoginJumpAPI,
		"ptqrtoken", itoa64(hash33(qrsig)),
		"ptredirect", "0", "h", "1", "t", "1", "g", "1",
		"from_ui", "1", "ptlang", "2052",
		"action", "0-0-"+strconv.FormatInt(time.Now().UnixMilli(), 10),
		"js_ver", "21072115", "js_type", "1", "login_sig", "",
		"pt_uistyle", "40", "aid", "716027609", "daid", "383",
		"pt_3rd_aid", "100497308", "has_onekey", "1", "pttype", "1",
		"service", "ptqrlogin", "nodirect", "0",
	)
	target := qrCheckAPI + "?" + params
	headers := map[string]string{
		"User-Agent": qqDesktopUA,
		"Referer":    "https://xui.ptlogin2.qq.com/",
	}
	setQQCookieHeader(headers, cookies)
	resp, err := s.do(ctx, "GET", target, nil, headers, true, 25*time.Second, true)
	if err != nil {
		return nil, fmt.Errorf("QQ 扫码状态查询网络异常：%v", err)
	}

	code, message, redirectURL := parseQQQRCheck(string(resp.Body))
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

	mergeResponseCookies(cookies, resp.Header)
	musicCookies, endpoint, err := s.completeQQConnectLogin(ctx, redirectURL, cookies)
	if err != nil {
		result.set("status", "failed")
		result.set("message", err.Error())
		extra.set("error", err.Error())
		return result, nil
	}
	extra.set("endpoint", endpoint)
	result.set("cookies", musicCookies.obj())
	result.set("cookie", joinCookieMap(musicCookies))
	return result, nil
}

// completeQQConnectLogin aligns with Songguo:
// QQ QR poll -> check_sig (p_skey) -> graph OAuth authorize (code) ->
// QQConnectLogin.LoginServer.QQLogin (QQ Music playback ticket).
func (s *server) completeQQConnectLogin(ctx context.Context, callbackURL string, cookies *loginCookieMap) (*loginCookieMap, string, error) {
	_, _, err := parseQQQRAuthorization(callbackURL)
	if err != nil {
		return nil, "", err
	}
	checkSigURL := strings.ReplaceAll(strings.TrimSpace(callbackURL), "&amp;", "&")
	headers := map[string]string{
		"User-Agent": qqDesktopUA,
		"Referer":    "https://xui.ptlogin2.qq.com/",
	}
	setQQCookieHeader(headers, cookies)
	resp, err := s.do(ctx, "GET", checkSigURL, nil, headers, true, 25*time.Second, true)
	if err != nil {
		return nil, "", fmt.Errorf("QQ check_sig 失败（网络异常：%v）", err)
	}
	mergeResponseCookies(cookies, resp.Header)
	if resp.Status < 200 || resp.Status > 399 {
		return nil, "", fmt.Errorf("QQ check_sig 失败（HTTP %d）", resp.Status)
	}
	pSkey := strings.TrimSpace(cookies.get("p_skey"))
	if pSkey == "" {
		return nil, "", fmt.Errorf("QQ 授权完成，但 check_sig 未返回 p_skey，请刷新二维码重试")
	}

	authBody := []byte(urlEnc(
		"response_type", "code",
		"client_id", qqConnectAppID,
		"redirect_uri", qqRedirectURI,
		"scope", "get_user_info,get_app_friends",
		"state", "state",
		"switch", "",
		"from_ptlogin", "1",
		"src", "1",
		"update_auth", "1",
		"openapi", "1010_1030",
		"g_tk", strconv.FormatInt(qqGtkHash(pSkey), 10),
		"auth_time", strconv.FormatInt(time.Now().UnixMilli(), 10),
		"ui", randomUUIDv4(),
	))
	authHeaders := map[string]string{
		"User-Agent":   qqDesktopUA,
		"Referer":      qqLoginJumpAPI,
		"Origin":       "https://graph.qq.com",
		"Accept":       "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Content-Type": formContentType,
	}
	setQQCookieHeader(authHeaders, cookies)
	resp, err = s.do(ctx, "POST", qqAuthorizeAPI, authBody, authHeaders, true, 25*time.Second, true)
	if err != nil {
		return nil, "", fmt.Errorf("QQ OAuth 授权失败（网络异常：%v）", err)
	}
	mergeResponseCookies(cookies, resp.Header)
	location := strings.TrimSpace(resp.Header.Get("Location"))
	if resp.Status < 300 || resp.Status >= 400 || location == "" {
		return nil, "", fmt.Errorf("QQ OAuth 授权未返回跳转地址（HTTP %d）", resp.Status)
	}
	oauthCode := parseQqOAuthCode(qqAuthorizeAPI, location)
	if oauthCode == "" {
		return nil, "", fmt.Errorf("QQ OAuth 授权完成，但未返回 code")
	}

	payload := buildQQConnectLoginPayload(qqGtkHash(pSkey), oauthCode)
	cookies.set("login_type", "1")
	cookies.set("tmeLoginType", "2")
	lastErr := "QQ 音乐播放票据交换失败"
	for _, endpoint := range qqMusicEndpoints {
		attemptCookies := cookies.clone()
		merged, err := s.exchangeQQMusicLogin(ctx, endpoint, payload, attemptCookies)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		return normalizeQQQRCookies(merged), endpoint, nil
	}
	return nil, "", fmt.Errorf("%s", lastErr)
}

func parseQQLoginResponse(body []byte) (*OObj, error) {
	v, err := parseJSON(body)
	if err != nil {
		return nil, fmt.Errorf("%s", qqLoginRequestFmt)
	}
	root := jobj(v)
	if root == nil {
		return nil, fmt.Errorf("%s", qqLoginRequestFmt)
	}
	req := jobj(root.get("req"))
	if jint(root.get("code")) != 0 || jint(req.get("code")) != 0 {
		msg := firstNonEmptyStr(
			jstr(req.get("message")), jstr(req.get("msg")),
			jstr(root.get("message")), jstr(root.get("msg")),
		)
		if msg == "" {
			msg = "接口拒绝登录"
		}
		return nil, fmt.Errorf("%s", msg)
	}
	data := jobj(req.get("data"))
	if data == nil {
		data = newOObj()
	}
	return data, nil
}

func (s *server) exchangeQQMusicLogin(ctx context.Context, endpoint string, payload []byte, cookies *loginCookieMap) (*loginCookieMap, error) {
	headers := map[string]string{
		"User-Agent":   qqDesktopUA,
		"Referer":      qqRedirectURI,
		"Origin":       "https://y.qq.com",
		"Accept":       "application/json, text/plain, */*",
		"Content-Type": formContentType,
	}
	setQQCookieHeader(headers, cookies)
	resp, err := s.do(ctx, "POST", endpoint, payload, headers, true, 25*time.Second, false)
	if err != nil {
		return nil, fmt.Errorf("HTTP 请求失败: %v", err)
	}
	if resp.Status != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.Status)
	}
	mergeResponseCookies(cookies, resp.Header)
	data, err := parseQQLoginResponse(resp.Body)
	if err != nil {
		return nil, err
	}
	dataCookies := qqLoginDataCookies(data, "1")
	for _, k := range dataCookies.keys {
		cookies.set(k, dataCookies.get(k))
	}
	normalized := normalizeQQQRCookies(cookies)
	uin := firstNonEmptyStr(normalized.get("uin"), normalized.get("musicid"), normalized.get("qqmusic_uin"))
	musicKey := firstNonEmptyStr(normalized.get("qm_keyst"), normalized.get("qqmusic_key"), normalized.get("musickey"), normalized.get("music_key"))
	if uin == "" || musicKey == "" {
		return nil, fmt.Errorf("QQ 登录接口未返回播放票据")
	}
	return cookies, nil
}

/* ---------- WeChat QR login ---------- */

func (s *server) createWXQRLogin(ctx context.Context) (*OObj, error) {
	state := "songguo-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	params := urlEnc(
		"appid", wxAppID,
		"redirect_uri", wxRedirectURI,
		"response_type", "code",
		"scope", "snsapi_login",
		"state", state,
		"href", "https://y.qq.com/mediastyle/music_v17/src/css/popup_wechat.css#wechat_redirect",
	)
	loginURL := wxQRConnect + "?" + params

	resp, err := s.do(ctx, "GET", loginURL, nil, map[string]string{
		"User-Agent": qqDesktopUA,
		"Referer":    "https://y.qq.com/",
	}, true, 25*time.Second, false)
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, errParse(fmt.Sprintf("微信二维码创建失败（HTTP %d）", resp.Status))
	}
	uuid := parseWXQRUUID(string(resp.Body))
	if uuid == "" {
		return nil, errParse("微信登录页没有返回二维码标识")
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
	resp, err := s.do(ctx, "GET", wxQRCheckAPI+"?"+params, nil, map[string]string{
		"User-Agent": qqDesktopUA,
		"Referer":    wxQRConnect,
	}, true, 25*time.Second, false)
	if err != nil {
		return nil, err
	}
	body := string(resp.Body)

	code, wxCode := parseWXQRCheck(body)
	status := mapWXQRStatus(code)
	extra := objOf("code", code, "login_type", "wx")
	result := objOf(
		"source", "qq",
		"key", key,
		"status", status,
		"message", wxQRMessage(code),
		"extra", extra,
	)
	if status != "success" {
		return result, nil
	}
	if wxCode == "" {
		result.set("status", "failed")
		result.set("message", "微信授权成功，但未返回授权码")
		return result, nil
	}

	musicCookies, endpoint, err := s.loginQQWithWechat(ctx, wxCode)
	if err != nil {
		result.set("status", "failed")
		result.set("message", err.Error())
		extra.set("error", err.Error())
		return result, nil
	}
	extra.set("endpoint", endpoint)
	extra.set("state", state)
	result.set("cookies", musicCookies.obj())
	result.set("cookie", joinCookieMap(musicCookies))
	return result, nil
}

func (s *server) loginQQWithWechat(ctx context.Context, wxCode string) (*loginCookieMap, string, error) {
	payload := jsonBody(objOf(
		"comm", objOf(
			"tmeAppID", "qqmusic",
			"tmeLoginType", 1,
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
		"User-Agent":   qqDesktopUA,
		"Referer":      wxRedirectURI,
		"Origin":       "https://y.qq.com",
		"Accept":       "*/*",
		"Content-Type": formContentType,
		"Cookie":       "login_type=2",
	}
	var lastErr error
	for _, endpoint := range qqMusicEndpoints {
		resp, err := s.do(ctx, "POST", endpoint, payload, headers, true, 25*time.Second, false)
		if err != nil {
			lastErr = fmt.Errorf("HTTP 请求失败: %v", err)
			continue
		}
		if resp.Status != 200 {
			lastErr = fmt.Errorf("HTTP %d", resp.Status)
			continue
		}
		cookies := parseSetCookies(resp.Header)
		data, err := parseQQLoginResponse(resp.Body)
		if err != nil {
			lastErr = err
			continue
		}
		dataCookies := qqLoginDataCookies(data, "2")
		for _, k := range dataCookies.keys {
			cookies.set(k, dataCookies.get(k))
		}
		normalized := normalizeQQQRCookies(cookies)
		uin := firstNonEmptyStr(normalized.get("uin"), normalized.get("musicid"), normalized.get("qqmusic_uin"))
		musicKey := firstNonEmptyStr(normalized.get("qm_keyst"), normalized.get("qqmusic_key"), normalized.get("musickey"), normalized.get("music_key"))
		if uin == "" || musicKey == "" {
			lastErr = fmt.Errorf("QQ 微信登录未返回播放票据")
			continue
		}
		return cookies, endpoint, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("QQ 音乐微信授权失败")
	}
	return nil, "", lastErr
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
	// Personal QR login returns its credential to the caller. Promoting it to
	// a process-wide credential is an explicit administrator operation.
	httpx.OK0(w, result)
}
