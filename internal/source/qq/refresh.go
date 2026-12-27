package qq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/deps"
)

const (
	qqRefreshThreshold    = int64(12 * 60 * 60)
	qqRefreshRetrySeconds = int64(5 * 60)
	qqDefaultKeyExpiresIn = int64(259200)
)

var qqRefreshEndpoints = []string{
	"https://u.y.qq.com/cgi-bin/musicu.fcg",
	"https://u6.y.qq.com/cgi-bin/musicu.fcg",
	"https://shu.y.qq.com/cgi-bin/musicu.fcg",
}

// CookieRefreshState is the durable retry bookkeeping for QQ cookie renewal.
// It contains no cookie plaintext.
type CookieRefreshState struct {
	LastAttemptAt int64  `json:"last_attempt_at,omitempty"`
	LastSuccessAt int64  `json:"last_success_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	LastErrorAt   int64  `json:"last_error_at,omitempty"`
	RefreshCount  int    `json:"refresh_count,omitempty"`
}

// CookieRefreshStatus is the admin/monitoring view of the QQ cookie lifetime.
type CookieRefreshStatus struct {
	HasCookie            bool   `json:"has_cookie"`
	HasMusickey          bool   `json:"has_musickey"`
	HasRefreshToken      bool   `json:"has_refresh_token"`
	Uin                  string `json:"uin,omitempty"`
	MusickeyCreatedAt    int64  `json:"musickey_created_at"`
	KeyExpiresIn         int64  `json:"key_expires_in"`
	MusickeyExpiresAt    int64  `json:"musickey_expires_at"`
	RemainingSeconds     int64  `json:"remaining_seconds"`
	Expired              bool   `json:"expired"`
	NeedRefresh          bool   `json:"need_refresh"`
	AccessTokenExpiresAt int64  `json:"access_token_expires_at,omitempty"`
	LastAttemptAt        int64  `json:"last_attempt_at,omitempty"`
	LastSuccessAt        int64  `json:"last_success_at,omitempty"`
	LastError            string `json:"last_error,omitempty"`
	LastErrorAt          int64  `json:"last_error_at,omitempty"`
	RefreshCount         int    `json:"refresh_count"`
}

// CookieRefreshResult is returned by a manual or automatic renewal attempt.
type CookieRefreshResult struct {
	Refreshed    bool                `json:"refreshed"`
	Forced       bool                `json:"forced,omitempty"`
	Reason       string              `json:"reason,omitempty"`
	Error        string              `json:"error,omitempty"`
	RetryAfter   int64               `json:"retry_after,omitempty"`
	ExpiresAt    int64               `json:"expires_at,omitempty"`
	KeyExpiresIn int64               `json:"key_expires_in,omitempty"`
	Status       CookieRefreshStatus `json:"status"`
}

type refreshedCookieMeta struct {
	Cookie             string
	Musickey           string
	MusickeyCreateTime int64
	KeyExpiresIn       int64
	ExpiresAt          int64
	OpenID             string
}

var qqRefreshMu sync.Mutex

func qqStatePath(d *deps.Deps) string {
	dataDir := ""
	if d != nil && d.Cfg != nil {
		dataDir = strings.TrimSpace(d.Cfg.DataDir)
	}
	if dataDir == "" {
		dataDir = "data"
	}
	return filepath.Join(dataDir, "cookies", "qq_refresh_state.json")
}

func loadQQRefreshState(d *deps.Deps) CookieRefreshState {
	var st CookieRefreshState
	raw, err := os.ReadFile(qqStatePath(d))
	if err != nil || len(raw) > 64<<10 {
		return st
	}
	if json.Unmarshal(raw, &st) != nil {
		return CookieRefreshState{}
	}
	return st
}

func saveQQRefreshState(d *deps.Deps, st CookieRefreshState) {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = cookie.AtomicWriteFile(qqStatePath(d), raw)
}

func parseQQCookieString(raw string) *loginCookieMap {
	out := newLoginCookieMap()
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		idx := strings.IndexByte(part, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(part[:idx])
		if k == "" || strings.HasPrefix(strings.ToUpper(k), "<!--") {
			continue
		}
		out.set(k, strings.TrimSpace(part[idx+1:]))
	}
	return out
}

func firstQQCookieMapValue(m *loginCookieMap, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if v := strings.TrimSpace(m.get(k)); v != "" {
			return v
		}
	}
	return ""
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func qqCookieStatus(cookieStr string, st CookieRefreshState) CookieRefreshStatus {
	now := time.Now().Unix()
	m := parseQQCookieString(cookieStr)
	created := parseInt64Str(firstQQCookieMapValue(m, "musickeyCreateTime", "psrf_musickey_createtime"))
	if created <= 0 {
		created = parseInt64Str(firstQQCookieMapValue(m, "musickeyCreateTime", "psrf_musickey_createtime"))
	}
	valid := parseInt64Str(firstQQCookieMapValue(m, "keyExpiresIn"))
	if valid <= 0 {
		valid = qqDefaultKeyExpiresIn
	}
	if created <= 0 {
		// Missing creation time: treat the ticket as already due so it is
		// refreshed proactively instead of silently expiring.
		created = now - valid
	}
	keyExpireAt := created + valid
	remaining := keyExpireAt - now
	if remaining < 0 {
		remaining = 0
	}
	return CookieRefreshStatus{
		HasCookie:            strings.TrimSpace(cookieStr) != "",
		HasMusickey:          firstQQCookieMapValue(m, "qqmusic_key", "qm_keyst", "musickey") != "",
		HasRefreshToken:      firstQQCookieMapValue(m, "refresh_token", "psrf_qqrefresh_token") != "",
		Uin:                  firstQQCookieMapValue(m, "uin", "musicid", "str_musicid"),
		MusickeyCreatedAt:    created,
		KeyExpiresIn:         valid,
		MusickeyExpiresAt:    keyExpireAt,
		RemainingSeconds:     remaining,
		Expired:              keyExpireAt-now <= 0,
		NeedRefresh:          keyExpireAt-now <= qqRefreshThreshold,
		AccessTokenExpiresAt: parseInt64Str(firstQQCookieMapValue(m, "expired_at")),
		LastAttemptAt:        st.LastAttemptAt,
		LastSuccessAt:        st.LastSuccessAt,
		LastError:            st.LastError,
		LastErrorAt:          st.LastErrorAt,
		RefreshCount:         st.RefreshCount,
	}
}

func parseInt64Str(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		return int64(f)
	}
	return 0
}

func anyText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return strings.TrimSpace(string(x))
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func anyInt64(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
		return parseInt64Str(string(x))
	case string:
		return parseInt64Str(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func decodeJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, io.ErrUnexpectedEOF
	}
	return root, nil
}

func refreshQQCookie(ctx context.Context, d *deps.Deps, cookieStr string) (*refreshedCookieMeta, error) {
	if d == nil || d.Up == nil {
		return nil, errors.New("QQ 上游客户端未配置")
	}
	m := parseQQCookieString(cookieStr)
	rt := firstQQCookieMapValue(m, "refresh_token", "psrf_qqrefresh_token")
	if rt == "" {
		return nil, errors.New("cookie 缺少 refresh_token，无法自动续期")
	}
	uin := digitsOnly(firstQQCookieMapValue(m, "uin", "musicid", "str_musicid", "qqmusic_uin"))
	openid := firstQQCookieMapValue(m, "openid", "psrf_qqopenid")
	accessToken := firstQQCookieMapValue(m, "access_token", "psrf_qqaccess_token")

	payload, err := json.Marshal(map[string]any{
		"comm": map[string]any{
			"ct": 24, "cv": 0, "uin": "0", "format": "json",
			"platform": "yqq.json", "needNewCode": 1,
		},
		"req": map[string]any{
			"module": "music.login.LoginServer",
			"method": "Login",
			"param": map[string]any{
				"strAppid": "100497308",
				"p":        "", "h": "", "t": "", "sig": "", "captcha": "",
				"openid":        openid,
				"refresh_token": rt,
				"access_token":  accessToken,
				"tmeLoginType":  2,
				"uin":           uin,
				"loginType":     2,
				"type":          "2",
				"verifyType":    0,
			},
		},
	})
	if err != nil {
		return nil, err
	}

	s := &server{d: d}
	headers := map[string]string{
		"User-Agent":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36",
		"Referer":      "https://y.qq.com/",
		"Content-Type": "application/json",
		"Cookie":       cookieStr,
	}
	var data map[string]any
	var lastErr error
	for _, endpoint := range qqRefreshEndpoints {
		resp, reqErr := s.do(ctx, http.MethodPost, endpoint, payload, headers, true, 25*time.Second, false)
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		if resp.Status != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d", resp.Status)
			continue
		}
		root, parseErr := decodeJSONObject(resp.Body)
		if parseErr != nil {
			lastErr = errors.New("qq refresh json parse error")
			continue
		}
		reqObj, _ := root["req"].(map[string]any)
		codeVal, hasCode := reqObj["code"]
		if !hasCode || anyInt64(codeVal) != 0 {
			if hasCode {
				lastErr = fmt.Errorf("qq refresh api error code: %s", anyText(codeVal))
			} else {
				lastErr = errors.New("qq refresh api error code: ?")
			}
			continue
		}
		data, _ = reqObj["data"].(map[string]any)
		if data == nil {
			data = map[string]any{}
		}
		break
	}
	if data == nil {
		if lastErr == nil {
			lastErr = errors.New("qq refresh failed")
		}
		return nil, lastErr
	}
	newKey := firstNonEmptyStr(anyText(data["musickey"]), anyText(data["qqmusic_key"]))
	if newKey == "" {
		return nil, errors.New("qq refresh returned empty musickey")
	}

	now := time.Now().Unix()
	created := anyInt64(data["musickeyCreateTime"])
	if created <= 0 {
		created = anyInt64(data["musicKeyCreateTime"])
	}
	if created <= 0 {
		created = now
	}
	valid := anyInt64(data["keyExpiresIn"])
	if valid <= 0 {
		valid = qqDefaultKeyExpiresIn
	}

	next := m.clone()
	next.set("musickey", newKey)
	next.set("qqmusic_key", newKey)
	next.set("qm_keyst", newKey)
	next.set("musickeyCreateTime", strconv.FormatInt(created, 10))
	next.set("psrf_musickey_createtime", strconv.FormatInt(created, 10))
	next.set("keyExpiresIn", strconv.FormatInt(valid, 10))
	next.set("needRefreshKeyIn", strconv.FormatInt(anyInt64(data["needRefreshKeyIn"]), 10))
	if !strings.Contains(cookieStr, "music_ignore_pskey=") {
		next.set("music_ignore_pskey", "")
	}

	copyField := func(src string, aliases ...string) {
		v := anyText(data[src])
		if v == "" {
			return
		}
		if src == "musicid" {
			v = strconv.FormatInt(anyInt64(v), 10)
		}
		for _, alias := range aliases {
			next.set(alias, v)
		}
	}
	copyField("openid", "openid", "psrf_qqopenid")
	copyField("unionid", "unionid", "psrf_qqunionid")
	copyField("access_token", "access_token", "psrf_qqaccess_token")
	copyField("refresh_token", "refresh_token", "psrf_qqrefresh_token")
	copyField("encryptUin", "encryptUin", "euin")
	copyField("musicid", "musicid", "str_musicid")
	if uin != "" {
		next.set("uin", uin)
	}
	tmeType := anyText(data["tmeLoginType"])
	if tmeType == "" {
		tmeType = firstNonEmptyStr(next.get("tmeLoginType"), "2")
	}
	next.set("tmeLoginType", tmeType)

	dataExp := anyInt64(data["expired_at"])
	oldExp := parseInt64Str(firstNonEmptyStr(next.get("expired_at"), next.get("psrf_access_token_expiresAt")))
	if dataExp > oldExp {
		next.set("expired_at", strconv.FormatInt(dataExp, 10))
		next.set("psrf_access_token_expiresAt", strconv.FormatInt(dataExp, 10))
	}
	newCookie := joinCookieMap(next)
	if newCookie == "" {
		return nil, errors.New("refresh returned empty cookie")
	}
	return &refreshedCookieMeta{
		Cookie:             newCookie,
		Musickey:           newKey,
		MusickeyCreateTime: created,
		KeyExpiresIn:       valid,
		ExpiresAt:          created + valid,
		OpenID:             next.get("openid"),
	}, nil
}

func currentQQCookie(ctx context.Context, d *deps.Deps) string {
	if d == nil || d.Cookies == nil {
		return ""
	}
	return d.Cookies.Get(ctx, cookie.QQ)
}

// CookieRefreshStatus returns the current QQ credential lifetime and renewal state.
func CookieRefreshStatusSnapshot(ctx context.Context, d *deps.Deps) CookieRefreshStatus {
	qqRefreshMu.Lock()
	defer qqRefreshMu.Unlock()
	return qqCookieStatus(currentQQCookie(ctx, d), loadQQRefreshState(d))
}

// MaybeRefreshQQCookie renews the QQ musickey when it is close to expiry, or
// unconditionally when force is true. A 5-minute failure backoff prevents
// repeatedly hitting the upstream login API.
func MaybeRefreshQQCookie(ctx context.Context, d *deps.Deps, force bool) CookieRefreshResult {
	qqRefreshMu.Lock()
	defer qqRefreshMu.Unlock()

	cookieStr := currentQQCookie(ctx, d)
	st := loadQQRefreshState(d)
	status := qqCookieStatus(cookieStr, st)
	if !force {
		if !status.HasCookie || !status.HasRefreshToken {
			return CookieRefreshResult{Reason: "no_refresh_token", Status: status}
		}
		if status.RemainingSeconds > qqRefreshThreshold {
			return CookieRefreshResult{Reason: "not_needed", Status: status}
		}
		if status.LastError != "" && status.LastErrorAt > time.Now().Unix()-qqRefreshRetrySeconds {
			return CookieRefreshResult{
				Reason: "backoff", Error: status.LastError,
				RetryAfter: status.LastErrorAt + qqRefreshRetrySeconds - time.Now().Unix(),
				Status:     status,
			}
		}
	}

	now := time.Now().Unix()
	st.LastAttemptAt = now
	saveQQRefreshState(d, st)

	meta, err := refreshQQCookie(ctx, d, cookieStr)
	if err == nil && (meta == nil || meta.Cookie == "") {
		err = errors.New("refresh returned empty cookie")
	}
	if err == nil && (d == nil || d.Cookies == nil) {
		err = errors.New("QQ 凭据存储未配置")
	}
	if err == nil {
		if _, saveErr := d.Cookies.SaveDetailed(ctx, cookie.QQ, meta.Cookie); saveErr != nil {
			err = fmt.Errorf("凭据保存失败: %v", saveErr)
		}
	}
	if err != nil {
		st.LastError = err.Error()
		st.LastErrorAt = time.Now().Unix()
		saveQQRefreshState(d, st)
		return CookieRefreshResult{
			Reason: "error", Error: err.Error(),
			Status: qqCookieStatus(cookieStr, st),
		}
	}

	st.LastSuccessAt = time.Now().Unix()
	st.LastError = ""
	st.LastErrorAt = 0
	st.RefreshCount++
	saveQQRefreshState(d, st)
	return CookieRefreshResult{
		Refreshed:    true,
		Forced:       force,
		ExpiresAt:    meta.ExpiresAt,
		KeyExpiresIn: meta.KeyExpiresIn,
		Status:       qqCookieStatus(d.Cookies.Get(ctx, cookie.QQ), st),
	}
}

// StartAutoRefresh starts the process-wide QQ cookie renewal worker. It checks
// immediately at boot and then every minute, renewing only when less than 12
// hours remain.
func StartAutoRefresh(ctx context.Context, d *deps.Deps) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		_ = MaybeRefreshQQCookie(ctx, d, false)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = MaybeRefreshQQCookie(ctx, d, false)
			}
		}
	}()
}
