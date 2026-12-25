package qq

import (
	"strings"
	"testing"
)

func TestQQCookieParsingMatchesSongguo(t *testing.T) {
	got := parseSetCookieValues([]string{
		"qm_keyst=Q_H_L_tokenA; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT, musicid=987654321; Path=/",
		"alpha=1, beta=2, gamma=three",
		`quoted="hello, world"; Path=/`,
		"bad name=ignored; Path=/, good=ok; Path=/",
		"blank=; Path=/, keep=yes; Path=/, keep=; Path=/",
	})
	checks := map[string]string{
		"qm_keyst": "Q_H_L_tokenA",
		"musicid":  "987654321",
		"alpha":    "1",
		"beta":     "2",
		"gamma":    "three",
		"quoted":   "hello, world",
		"good":     "ok",
		"blank":    "",
		"keep":     "yes",
	}
	for key, want := range checks {
		if gotValue := got.get(key); gotValue != want {
			t.Fatalf("cookie %s=%q want %q (all=%v)", key, gotValue, want, got.vals)
		}
	}
	if _, exists := got.vals["bad name"]; exists {
		t.Fatalf("invalid cookie token was accepted: %v", got.vals)
	}
}

func TestQQLoginDataCookiesMapsCanonicalAliasesAndLoginTypes(t *testing.T) {
	data := objOf(
		"musicId", "o00123",
		"music_key", "W_X_wxKey",
		"refreshKey", "rk",
		"refreshToken", "rt",
		"accessToken", "at",
		"openId", "oid",
		"unionId", "uid",
		"nick", "小明",
		"headpic", "https://img.example/avatar.jpg",
		"vipType", "2",
		"encrypt_uin", "eu",
		"expired_at", "1766000000",
		"musickeyCreateTime", "1766000001",
	)
	out := qqLoginDataCookies(data, "1")
	want := map[string]string{
		"musicId":                     "o00123",
		"musicid":                     "o00123",
		"str_musicid":                 "o00123",
		"uin":                         "o00123",
		"qqmusic_uin":                 "o00123",
		"music_key":                   "W_X_wxKey",
		"musickey":                    "W_X_wxKey",
		"qqmusic_key":                 "W_X_wxKey",
		"qm_keyst":                    "W_X_wxKey",
		"refresh_key":                 "rk",
		"refreshKey":                  "rk",
		"refresh_token":               "rt",
		"psrf_qqrefresh_token":        "rt",
		"access_token":                "at",
		"psrf_qqaccess_token":         "at",
		"openid":                      "oid",
		"psrf_qqopenid":               "oid",
		"unionid":                     "uid",
		"psrf_qqunionid":              "uid",
		"nickname":                    "小明",
		"qqmusic_avatar":              "https://img.example/avatar.jpg",
		"vipType":                     "2",
		"encryptUin":                  "eu",
		"euin":                        "eu",
		"psrf_access_token_expiresAt": "1766000000",
		"psrf_musickey_createtime":    "1766000001",
		"tmeLoginType":                "1",
		"login_type":                  "1",
	}
	for key, wantValue := range want {
		if got := out.get(key); got != wantValue {
			t.Fatalf("qqLoginDataCookies(%s)=%q want %q", key, got, wantValue)
		}
	}
	if strings.Contains(strings.Join(out.keys, ","), "wxaccess_token") {
		t.Fatalf("QQ login should not set wx-only aliases: %v", out.vals)
	}

	// WeChat login keeps wx-specific aliases and does not add psrf_qq aliases.
	wx := qqLoginDataCookies(objOf(
		"uin", "777",
		"qqmusic_key", "Q_H_L_wxToken",
		"refresh_token", "r2",
		"access_token", "a2",
		"openid", "o2",
		"unionid", "u2",
		"tmeLoginType", "1",
	), "2")
	for key, wantValue := range map[string]string{
		"uin":            "777",
		"musicid":        "777",
		"qqmusic_uin":    "777",
		"qm_keyst":       "Q_H_L_wxToken",
		"refresh_token":  "r2",
		"access_token":   "a2",
		"wxaccess_token": "a2",
		"openid":         "o2",
		"wxopenid":       "o2",
		"unionid":        "u2",
		"wxunionid":      "u2",
		"tmeLoginType":   "2", // Q_H_L_ prefix wins and means QQ login type 2.
		"login_type":     "2",
	} {
		if got := wx.get(key); got != wantValue {
			t.Fatalf("wx qqLoginDataCookies(%s)=%q want %q", key, got, wantValue)
		}
	}
	for _, key := range []string{"psrf_qqrefresh_token", "psrf_qqaccess_token", "psrf_qqopenid", "psrf_qqunionid"} {
		if wx.get(key) != "" {
			t.Fatalf("WeChat login unexpectedly set %s=%q", key, wx.get(key))
		}
	}
}

func TestNormalizeQQQRCookiesDoesNotPromoteWebCookiesOrKeepZeroUin(t *testing.T) {
	cookies := newLoginCookieMap()
	cookies.set("uin", "o00123")
	cookies.set("musicid", "0")
	cookies.set("qqmusic_uin", "0")
	cookies.set("p_skey", "offline-pskey")
	cookies.set("skey", "@offline-skey")
	out := normalizeQQQRCookies(cookies)
	for key, want := range map[string]string{
		"uin":         "123",
		"musicid":     "123",
		"qqmusic_uin": "123",
		"p_skey":      "offline-pskey",
		"skey":        "@offline-skey",
	} {
		if got := out.get(key); got != want {
			t.Fatalf("normalized %s=%q want %q", key, got, want)
		}
	}
	// Songguo priority: the first valid numeric id in musicid/str_musicid/uin...
	prioritized := newLoginCookieMap()
	prioritized.set("uin", "o00123")
	prioritized.set("musicid", "999")
	if got := normalizeQQQRCookies(prioritized).get("uin"); got != "999" {
		t.Fatalf("musicid priority mismatch: uin=%q want 999", got)
	}
	for _, key := range []string{"qm_keyst", "qqmusic_key", "musickey"} {
		if out.get(key) != "" {
			t.Fatalf("web cookie promoted into playback ticket %s=%q", key, out.get(key))
		}
	}

	cookies2 := newLoginCookieMap()
	cookies2.set("uin", "0042")
	cookies2.set("p_skey", "only-web")
	cookies2.set("qqmusic_key", "real_key")
	out2 := normalizeQQQRCookies(cookies2)
	for _, key := range []string{"musickey", "qqmusic_key", "qm_keyst"} {
		if out2.get(key) != "real_key" {
			t.Fatalf("normalized %s=%q want real_key", key, out2.get(key))
		}
	}
	if normalizeQQNumericUin("o000") != "" || normalizeQQNumericUin("abc") != "" || normalizeQQNumericUin("O0098") != "98" {
		t.Fatal("numeric uin normalization mismatch")
	}
}

func TestQQJoinAndRequestCookieSupportsUnicodeStorageButFiltersProfileOnRequest(t *testing.T) {
	cookies := newLoginCookieMap()
	cookies.set("uin", "o00123")
	cookies.set("qm_keyst", "Q_H_L+abc/=")
	cookies.set("nickname", "小明;测试")
	cookies.set("ptnick_x", "张三")
	cookies.set("qqmusic_avatar", "https://img.example/头像.jpg")
	cookies.set("head_url", "https://img.example/head.jpg")
	cookies.set("qrsig", "a b")
	cookies.set("empty", "")

	joined := joinCookieMap(cookies)
	if strings.Contains(joined, "empty=") || strings.Contains(joined, "小明;测试") {
		t.Fatalf("stored cookie should filter blanks and encode semicolons: %s", joined)
	}
	if !strings.Contains(joined, "nickname=小明%3B测试") {
		t.Fatalf("stored cookie lost/encoded unicode nickname incorrectly: %s", joined)
	}
	reqCookie := qqRequestCookie(cookies)
	for _, unwanted := range []string{"nickname", "ptnick", "qqmusic_avatar", "head_url", "小明", "张三", "头像"} {
		if strings.Contains(reqCookie, unwanted) {
			t.Fatalf("outbound cookie leaked profile field %q: %s", unwanted, reqCookie)
		}
	}
	wantParts := []string{"qm_keyst=Q_H_L+abc/=", "qrsig=a%20b", "uin=o00123"}
	if reqCookie != strings.Join(wantParts, "; ") {
		t.Fatalf("outbound cookie=%q want %q", reqCookie, strings.Join(wantParts, "; "))
	}
}

func TestQQOAuthHelpers(t *testing.T) {
	if got := qqGtkHash("offline-pskey"); got != 1254008257 {
		t.Fatalf("qqGtkHash=%d want 1254008257", got)
	}
	if got := hash33("offline-qrsig"); got != 1574240054 {
		t.Fatalf("hash33=%d want 1574240054", got)
	}
	if got := parseQqOAuthCode(qqAuthorizeAPI, "/portal/wx_redirect.html?login_type=1&code=rel%2Bcode&state=s"); got != "rel+code" {
		t.Fatalf("parseQqOAuthCode relative=%q", got)
	}
	if got := parseQqOAuthCode(qqAuthorizeAPI, "https://y.qq.com/portal/wx_redirect.html?code=offline-oauth-code"); got != "offline-oauth-code" {
		t.Fatalf("parseQqOAuthCode absolute=%q", got)
	}
	uin, ptsigx, err := parseQQQRAuthorization("https://ssl.ptlogin2.graph.qq.com/check_sig?uin=o00123&amp;ptsigx=offline-sig")
	if err != nil || uin != "o00123" || ptsigx != "offline-sig" {
		t.Fatalf("parseQQQRAuthorization valid: uin=%q ptsigx=%q err=%v", uin, ptsigx, err)
	}
	if _, _, err := parseQQQRAuthorization("https://evil.example/check_sig?uin=1&ptsigx=2"); err == nil {
		t.Fatal("invalid check_sig host accepted")
	}
	if _, _, err := parseQQQRAuthorization("https://ssl.ptlogin2.graph.qq.com/check_sig?uin=1"); err == nil {
		t.Fatal("missing ptsigx accepted")
	}
}

func TestParseQQLoginResponse(t *testing.T) {
	data, err := parseQQLoginResponse([]byte(`{"code":0,"req":{"code":0,"data":{"musickey":"k"}}}`))
	if err != nil || data == nil || data.get("musickey") != "k" {
		t.Fatalf("valid response parse: data=%v err=%v", data, err)
	}
	_, err = parseQQLoginResponse([]byte(`{"code":0,"req":{"code":-1,"message":"票据无效","data":{}}}`))
	if err == nil || !strings.Contains(err.Error(), "票据无效") {
		t.Fatalf("req error message not preserved: %v", err)
	}
	_, err = parseQQLoginResponse([]byte(`{"code":1001,"msg":"root fail","req":{"code":0,"data":{}}}`))
	if err == nil || !strings.Contains(err.Error(), "root fail") {
		t.Fatalf("root error message not preserved: %v", err)
	}
	_, err = parseQQLoginResponse([]byte(`{"code":0,"req":{"code":-1,"data":{}}}`))
	if err == nil || err.Error() != "接口拒绝登录" {
		t.Fatalf("default error message mismatch: %v", err)
	}
	if _, err := parseQQLoginResponse([]byte(`not-json`)); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}
