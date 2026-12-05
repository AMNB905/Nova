package system

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/monitor"
)

func TestPerformanceEndpointRequiresAdminTokenAndReturnsSnapshot(t *testing.T) {
	cfg := config.Default()
	cfg.System.AdminPassword = "test-password"
	metrics := monitor.New()
	metrics.Begin()
	metrics.Observe("GET", "/qq/api/search.php", http.StatusOK, 12*time.Millisecond)

	mux := http.NewServeMux()
	if err := Register(mux, &deps.Deps{Cfg: cfg, Monitor: metrics}); err != nil {
		t.Fatal(err)
	}

	unauthorized := httptest.NewRecorder()
	mux.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/System/api.php?action=performance", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d; want 401", unauthorized.Code)
	}

	login := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/System/api.php?action=login", bytes.NewBufferString(`{"password":"test-password"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(login, loginReq)
	var loginBody struct {
		Code  int    `json:"code"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &loginBody); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if loginBody.Code != 0 || loginBody.Token == "" {
		t.Fatalf("login response = %#v", loginBody)
	}

	performance := httptest.NewRecorder()
	performanceReq := httptest.NewRequest(http.MethodGet, "/System/api.php?action=performance", nil)
	performanceReq.Header.Set("X-Token", loginBody.Token)
	mux.ServeHTTP(performance, performanceReq)
	if performance.Code != http.StatusOK {
		t.Fatalf("performance status = %d, body: %s", performance.Code, performance.Body.String())
	}
	if !strings.Contains(performance.Body.String(), `"requestCount":1`) || !strings.Contains(performance.Body.String(), `"/qq"`) {
		t.Fatalf("performance snapshot missing expected metrics: %s", performance.Body.String())
	}
}

func TestPerformancePageRedirectsToUnifiedAdminWithoutDatabase(t *testing.T) {
	mux := http.NewServeMux()
	if err := Register(mux, &deps.Deps{Cfg: config.Default(), Monitor: monitor.New()}); err != nil {
		t.Fatal(err)
	}
	legacy := httptest.NewRecorder()
	mux.ServeHTTP(legacy, httptest.NewRequest(http.MethodGet, "/System/performance.php", nil))
	if legacy.Code != http.StatusFound || legacy.Header().Get("Location") != "/System/admin.php#performance" {
		t.Fatalf("legacy performance page status=%d location=%q", legacy.Code, legacy.Header().Get("Location"))
	}
	admin := httptest.NewRecorder()
	mux.ServeHTTP(admin, httptest.NewRequest(http.MethodGet, "/System/admin.php", nil))
	body := admin.Body.String()
	if admin.Code != http.StatusOK || !strings.Contains(body, "服务性能") || !strings.Contains(body, `id="performance"`) {
		t.Fatalf("unified admin page status=%d body starts %q", admin.Code, body[:min(80, admin.Body.Len())])
	}
	// 未闭合的 <style> 会把 <body> 之后的内容全部吞进样式表，页面白屏。
	for _, tag := range []string{"<style>", "</style>", "</head>", "<body>", "</body>"} {
		if !strings.Contains(body, tag) {
			t.Fatalf("admin page missing %q (unclosed style/script would blank the page)", tag)
		}
	}
	if strings.Index(body, "</style>") > strings.Index(body, "<body>") {
		t.Fatalf("admin page has <body> before </style>")
	}
}
