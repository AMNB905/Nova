package system

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/source/kg"
)

func kgAdminTestServer(t *testing.T) *srv {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.System.AdminPassword = "offline-admin-password"
	cfg.Kugou.CookieFile = filepath.Join(cfg.DataDir, "kugou", "cookie.txt")
	cfg.Kugou.AdminTokenFile = filepath.Join(cfg.DataDir, "kugou", "admin_token.txt")
	store := cookie.New(nil, filepath.Join(cfg.DataDir, "cookies"))
	d := &deps.Deps{Cfg: cfg, Cookies: store}
	kg.Register(http.NewServeMux(), d)
	return &srv{d: d}
}

func TestKugouStandardCookieSeparate(t *testing.T) {
	s := kgAdminTestServer(t)
	rec := credentialRequest(t, s, http.MethodPost, "cookie_save", `{"key":"kg_std","cookie":"userid=5566; token=std-token"}`, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("kg_std cookie_save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if kg.AdminCredentialSnapshot("standard").Cookie == "" {
		t.Fatal("standard cookie not stored")
	}
	if kg.AdminCredentialSnapshot("concept").Cookie != "" {
		t.Fatal("standard cookie leaked into concept slot")
	}
	getReq := httptest.NewRequest(http.MethodGet, "/System/api.php?action=cookie_get&key=kg_std", nil)
	getReq.Header.Set("X-Token", s.sessionToken())
	getRec := httptest.NewRecorder()
	s.apiHandler(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "song_kugou_edition=standard") {
		t.Fatalf("kg_std cookie_get body=%s", getRec.Body.String())
	}
	rec = credentialRequest(t, s, http.MethodPost, "cookie_reset", `{"key":"kg_std"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("kg_std reset status=%d", rec.Code)
	}
	if kg.AdminCredentialSnapshot("standard").Cookie != "" {
		t.Fatal("standard cookie still present after reset")
	}
}

func TestKugouCookieAndQRActions(t *testing.T) {
	s := kgAdminTestServer(t)
	for _, action := range []string{"kg_qr_create", "kg_qr_check"} {
		if rec := credentialRequest(t, s, http.MethodGet, action, "", false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without admin: status=%d", action, rec.Code)
		}
	}
	rec := credentialRequest(t, s, http.MethodPost, "cookie_save", `{"key":"kg","cookie":"userid=42; token=offline-token","edition":"concept"}`, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("kg cookie_save status=%d body=%s", rec.Code, rec.Body.String())
	}
	getReq := httptest.NewRequest(http.MethodGet, "/System/api.php?action=cookie_get&key=kg", nil)
	getReq.Header.Set("X-Token", s.sessionToken())
	getRec := httptest.NewRecorder()
	s.apiHandler(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "song_kugou_edition=concept") {
		t.Fatalf("kg cookie_get body=%s", getRec.Body.String())
	}
	rec = credentialRequest(t, s, http.MethodPost, "cookie_verify", `{"key":"kg"}`, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"formatValid":true`) {
		t.Fatalf("kg cookie_verify body=%s", rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/System/api.php?action=kg_qr_check", nil)
	req.Header.Set("X-Token", s.sessionToken())
	qrRec := httptest.NewRecorder()
	s.apiHandler(qrRec, req)
	if qrRec.Code != http.StatusBadRequest {
		t.Fatalf("kg_qr_check missing ticket: status=%d body=%s", qrRec.Code, qrRec.Body.String())
	}
	rec = credentialRequest(t, s, http.MethodPost, "cookie_reset", `{"key":"kg"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("kg cookie_reset status=%d", rec.Code)
	}
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if kg.AdminCredentialSnapshot("concept").Cookie != "" {
		t.Fatal("kg cookie still present after reset")
	}
}
