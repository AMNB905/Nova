package system

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
)

type noNetworkTransport struct{ t *testing.T }

func (x noNetworkTransport) RoundTrip(*http.Request) (*http.Response, error) {
	x.t.Fatal("credential management attempted a network request")
	return nil, io.EOF
}

func credentialTestServer(t *testing.T) *srv {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.System.AdminPassword = "offline-admin-password"
	cfg.Bodian.CredentialsFile = filepath.Join(cfg.DataDir, "bodian", "credentials.json")
	store := cookie.New(nil, filepath.Join(cfg.DataDir, "cookies"))
	store.SetDefault(cookie.WY, "MUSIC_U=offline-configuration")
	store.SetFallback(cookie.QS, "deployment-file", func() (string, error) { return "sessionid=offline-qishui", nil })
	return &srv{d: &deps.Deps{Cfg: cfg, Cookies: store, RawHTTP: &http.Client{Transport: noNetworkTransport{t}}}}
}

func credentialRequest(t *testing.T, s *srv, method, action, body string, auth bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/System/api.php?action="+action+"&key=wy", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if auth {
		req.Header.Set("X-Token", s.sessionToken())
	}
	rec := httptest.NewRecorder()
	s.apiHandler(rec, req)
	return rec
}

func TestCookieActionsRequireAdminAndEmptyPasswordFailsClosed(t *testing.T) {
	s := credentialTestServer(t)
	for _, action := range []string{"cookie_list", "cookie_get", "cookie_save", "cookie_verify", "cookie_reset"} {
		if rec := credentialRequest(t, s, http.MethodPost, action, `{"key":"wy","cookie":"MUSIC_U=offline"}`, false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without admin status %d", action, rec.Code)
		}
	}
	for _, password := range []string{"", "   "} {
		s.d.Cfg.System.AdminPassword = password
		sum := sha256.Sum256([]byte(password + time.Now().In(shanghai).Format("2006-01-02")))
		req := httptest.NewRequest(http.MethodGet, "/System/api.php?action=cookie_get&key=wy", nil)
		req.Header.Set("X-Token", hex.EncodeToString(sum[:]))
		rec := httptest.NewRecorder()
		s.apiHandler(rec, req)
		if rec.Code != http.StatusUnauthorized || s.sessionToken() != "" {
			t.Fatal("empty/blank password accepted a predictable admin token")
		}
	}
}

func TestCookieSaveListGetResetAndVerifyStayOffline(t *testing.T) {
	s := credentialTestServer(t)
	save := credentialRequest(t, s, http.MethodPost, "cookie_save", `{"key":"wy","cookie":"Cookie: MUSIC_U=offline-new-secret"}`, true)
	if save.Code != http.StatusOK {
		t.Fatalf("save: %d %s", save.Code, save.Body)
	}
	if strings.Contains(save.Body.String(), "offline-new-secret") {
		t.Fatal("save/list leaked a raw credential")
	}
	get := credentialRequest(t, s, http.MethodGet, "cookie_get", "", true)
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), "MUSIC_U=offline-new-secret") {
		t.Fatalf("get: %d %s", get.Code, get.Body)
	}
	verify := credentialRequest(t, s, http.MethodPost, "cookie_verify", `{"key":"wy"}`, true)
	var result struct {
		Data struct {
			Network     bool   `json:"network"`
			Validity    string `json:"validity"`
			FormatValid bool   `json:"formatValid"`
			Mode        string `json:"mode"`
		} `json:"data"`
	}
	if json.Unmarshal(verify.Body.Bytes(), &result) != nil || verify.Code != http.StatusOK || result.Data.Network || result.Data.Validity != "unknown" || result.Data.Mode != "local" || !result.Data.FormatValid {
		t.Fatalf("verification: %s", verify.Body)
	}
	bad := credentialRequest(t, s, http.MethodPost, "cookie_verify", `{"key":"wy_qr","cookie":"NOT_MUSIC_U=offline"}`, true)
	if !strings.Contains(bad.Body.String(), `"formatValid":false`) {
		t.Fatalf("substring marker accepted: %s", bad.Body)
	}
	reset := httptest.NewRecorder()
	s.actionCookieReset(reset, httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"key":"wy"}`)))
	if reset.Code != http.StatusOK || s.d.Cookies.Get(context.Background(), cookie.WY) != "MUSIC_U=offline-configuration" {
		t.Fatalf("reset: %d %s", reset.Code, reset.Body)
	}
	for _, action := range []string{"cookie_save", "cookie_verify"} {
		if rec := credentialRequest(t, s, http.MethodGet, action, `{"key":"wy"}`, true); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s accepted wrong method: %d", action, rec.Code)
		}
	}
}

func TestCookieListContainsStructuredSourcesAndSafeMasks(t *testing.T) {
	s := credentialTestServer(t)
	for _, body := range []string{`{"key":"qq","cookie":"uin=42; qqmusic_key=short"}`, `{"key":"bd","secret":{"uid":"42","token":"offline-bodian-token","devId":"offline-device"}}`} {
		rec := credentialRequest(t, s, http.MethodPost, "cookie_save", body, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("save: %d %s", rec.Code, rec.Body)
		}
	}
	rec := credentialRequest(t, s, http.MethodGet, "cookie_list", "", true)
	text := rec.Body.String()
	if strings.Contains(text, "short") || strings.Contains(text, "offline-bodian-token") || strings.Contains(text, "offline-device") {
		t.Fatal("list leaked a credential")
	}
	if !strings.Contains(text, `"key":"qs"`) || !strings.Contains(text, `"key":"bd"`) || !strings.Contains(text, `"kind":"credentials"`) {
		t.Fatalf("source catalog missing structured sources: %s", text)
	}
	verify := credentialRequest(t, s, http.MethodPost, "cookie_verify", `{"key":"bd"}`, true)
	if verify.Code != http.StatusOK || !strings.Contains(verify.Body.String(), `"formatValid":true`) || !strings.Contains(verify.Body.String(), `"validity":"unknown"`) || strings.Contains(verify.Body.String(), "offline-bodian-token") || strings.Contains(verify.Body.String(), `"secret"`) {
		t.Fatalf("unsafe or misleading BD verification: %s", verify.Body)
	}
	bad := credentialRequest(t, s, http.MethodPost, "cookie_save", `{"key":"wy","cookie":"MUSIC_U="}`, true)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid credential status: %d", bad.Code)
	}
}
