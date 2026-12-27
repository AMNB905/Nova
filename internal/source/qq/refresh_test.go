package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

type qqRefreshTransport struct {
	mu        sync.Mutex
	calls     int
	lastBody  map[string]any
	lastCk    string
	responder func(call int) (int, string)
}

func (x *qqRefreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	x.mu.Lock()
	x.calls++
	call := x.calls
	x.lastCk = req.Header.Get("Cookie")
	x.mu.Unlock()
	raw, _ := io.ReadAll(req.Body)
	if len(raw) > 0 {
		var body map[string]any
		if json.Unmarshal(raw, &body) == nil {
			x.mu.Lock()
			x.lastBody = body
			x.mu.Unlock()
		}
	}
	status, body := x.responder(call)
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func newQQRefreshTestDeps(t *testing.T, initialCookie string) (*deps.Deps, *cookie.Store, *qqRefreshTransport) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	kv := cache.NewMemory()
	t.Cleanup(func() { _ = kv.Close() })
	store := cookie.New(kv, filepath.Join(cfg.DataDir, "cookies"))
	if initialCookie != "" {
		if _, err := store.SaveDetailed(context.Background(), cookie.QQ, initialCookie); err != nil {
			t.Fatalf("seed cookie: %v", err)
		}
	}
	up := upstream.New(cfg.Upstream)
	tr := &qqRefreshTransport{}
	up.HTTPClient().Transport = tr
	return &deps.Deps{Cfg: cfg, KV: kv, Cookies: store, Up: up}, store, tr
}

func TestRefreshQQCookieRenewsMusickeyAndPreservesFields(t *testing.T) {
	d, _, tr := newQQRefreshTestDeps(t, "")
	tr.responder = func(call int) (int, string) {
		return 200, `{"req":{"code":0,"data":{"musickey":"NEWKEY","musickeyCreateTime":123456,"keyExpiresIn":259200,"needRefreshKeyIn":43200,"openid":"new-openid","refresh_token":"","access_token":"new-access","expired_at":1000,"tmeLoginType":2}}}`
	}
	initial := "uin=10001; openid=old-openid; psrf_qqopenid=old-openid; refresh_token=old-rt; psrf_qqrefresh_token=old-rt; access_token=old-at; psrf_qqaccess_token=old-at; qqmusic_key=OLDKEY; qm_keyst=OLDKEY; musickey=OLDKEY; musickeyCreateTime=100; psrf_musickey_createtime=100; keyExpiresIn=259200; expired_at=2000000000; psrf_access_token_expiresAt=2000000000; tmeLoginType=2"
	meta, err := refreshQQCookie(context.Background(), d, initial)
	if err != nil {
		t.Fatalf("refreshQQCookie: %v", err)
	}
	if meta.Musickey != "NEWKEY" || meta.MusickeyCreateTime != 123456 || meta.KeyExpiresIn != 259200 {
		t.Fatalf("meta=%+v", meta)
	}
	// Verify upstream payload contract.
	reqObj, _ := tr.lastBody["req"].(map[string]any)
	if reqObj["module"] != "music.login.LoginServer" || reqObj["method"] != "Login" {
		t.Fatalf("req module/method=%v/%v", reqObj["module"], reqObj["method"])
	}
	param, _ := reqObj["param"].(map[string]any)
	if param["strAppid"] != "100497308" || param["refresh_token"] != "old-rt" || param["uin"] != "10001" ||
		param["openid"] != "old-openid" || param["access_token"] != "old-at" {
		t.Fatalf("param=%+v", param)
	}
	m := parseQQCookieString(meta.Cookie)
	for _, k := range []string{"musickey", "qqmusic_key", "qm_keyst"} {
		if m.get(k) != "NEWKEY" {
			t.Fatalf("%s=%q want NEWKEY cookie=%s", k, m.get(k), meta.Cookie)
		}
	}
	for _, k := range []string{"openid", "psrf_qqopenid"} {
		if m.get(k) != "new-openid" {
			t.Fatalf("%s=%q want new-openid", k, m.get(k))
		}
	}
	for _, k := range []string{"access_token", "psrf_qqaccess_token"} {
		if m.get(k) != "new-access" {
			t.Fatalf("%s=%q want new-access", k, m.get(k))
		}
	}
	// Empty refresh_token in response must not overwrite the old token.
	if m.get("refresh_token") != "old-rt" || m.get("psrf_qqrefresh_token") != "old-rt" {
		t.Fatalf("refresh token overwritten: %q", meta.Cookie)
	}
	if m.get("musickeyCreateTime") != "123456" || m.get("psrf_musickey_createtime") != "123456" {
		t.Fatalf("created fields: %s", meta.Cookie)
	}
	if m.get("keyExpiresIn") != "259200" || m.get("needRefreshKeyIn") != "43200" {
		t.Fatalf("expiry fields: %s", meta.Cookie)
	}
	// expired_at may only move forward.
	if m.get("expired_at") != "2000000000" || m.get("psrf_access_token_expiresAt") != "2000000000" {
		t.Fatalf("expired_at regressed: %s", meta.Cookie)
	}
}

func TestMaybeRefreshQQCookieThresholdAndPersistence(t *testing.T) {
	now := time.Now().Unix()
	created := now - qqDefaultKeyExpiresIn + 3600 // 1 hour remaining
	initial := fmt.Sprintf("uin=10001; openid=oid; refresh_token=rt; access_token=at; qqmusic_key=OLDKEY; qm_keyst=OLDKEY; musickey=OLDKEY; musickeyCreateTime=%d; keyExpiresIn=%d", created, qqDefaultKeyExpiresIn)
	d, store, tr := newQQRefreshTestDeps(t, initial)
	tr.responder = func(call int) (int, string) {
		return 200, fmt.Sprintf(`{"req":{"code":0,"data":{"musickey":"FRESHKEY","musickeyCreateTime":%d,"keyExpiresIn":259200,"expired_at":%d,"openid":"oid2"}}}`, time.Now().Unix(), time.Now().Unix()+3600)
	}
	res := MaybeRefreshQQCookie(context.Background(), d, false)
	if !res.Refreshed || res.Status.RefreshCount != 1 || res.Status.HasRefreshToken != true {
		t.Fatalf("result=%+v", res)
	}
	got := store.Get(context.Background(), cookie.QQ)
	if !strings.Contains(got, "qqmusic_key=FRESHKEY") || !strings.Contains(got, "openid=oid2") {
		t.Fatalf("stored cookie not renewed: %s", got)
	}
	if res.Status.RemainingSeconds < 250000 {
		t.Fatalf("remaining=%d", res.Status.RemainingSeconds)
	}
	if second := MaybeRefreshQQCookie(context.Background(), d, false); second.Refreshed || second.Reason != "not_needed" {
		t.Fatalf("second=%+v", second)
	}
}

func TestMaybeRefreshQQCookieBackoffAndNoRefreshToken(t *testing.T) {
	now := time.Now().Unix()
	created := now - qqDefaultKeyExpiresIn + 60
	initial := fmt.Sprintf("uin=10001; refresh_token=bad-rt; qqmusic_key=OLDKEY; qm_keyst=OLDKEY; musickey=OLDKEY; musickeyCreateTime=%d; keyExpiresIn=%d", created, qqDefaultKeyExpiresIn)
	d, store, tr := newQQRefreshTestDeps(t, initial)
	tr.responder = func(call int) (int, string) {
		return 200, `{"req":{"code":1000,"message":"bad token"}}`
	}
	res := MaybeRefreshQQCookie(context.Background(), d, false)
	if res.Refreshed || res.Reason != "error" || !strings.Contains(res.Error, "1000") {
		t.Fatalf("first=%+v", res)
	}
	if store.Get(context.Background(), cookie.QQ) != initial {
		t.Fatal("failed refresh changed stored cookie")
	}
	callsAfterFirst := tr.calls
	second := MaybeRefreshQQCookie(context.Background(), d, false)
	if second.Refreshed || second.Reason != "backoff" || second.RetryAfter <= 0 {
		t.Fatalf("second=%+v", second)
	}
	if tr.calls != callsAfterFirst {
		t.Fatalf("backoff still called upstream: %d -> %d", callsAfterFirst, tr.calls)
	}
	// Force bypasses backoff and retries upstream.
	forced := MaybeRefreshQQCookie(context.Background(), d, true)
	if forced.Refreshed || forced.Reason != "error" {
		t.Fatalf("forced=%+v", forced)
	}
	if tr.calls <= callsAfterFirst {
		t.Fatal("forced refresh did not retry upstream")
	}

	// Missing refresh_token must not call upstream.
	d2, _, tr2 := newQQRefreshTestDeps(t, fmt.Sprintf("uin=10001; qqmusic_key=OLDKEY; musickeyCreateTime=%d; keyExpiresIn=259200", now))
	noRT := MaybeRefreshQQCookie(context.Background(), d2, false)
	if noRT.Refreshed || noRT.Reason != "no_refresh_token" || tr2.calls != 0 {
		t.Fatalf("noRT=%+v calls=%d", noRT, tr2.calls)
	}
}
