package rev

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// proxyForTest 直接驱动 forward 的转发段：不经过设备鉴权（那套在 security 包
// 自己有用例），专门盯「白名单 + 路径/参数透传 + 状态码」三件事。
func TestForwardPassesPathAndQuery(t *testing.T) {
	var gotPath, gotQuery string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"songs":[]}}`))
	}))
	defer up.Close()

	rt := &router{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		NeteasePrefix+"/similar/songs?songid=347230&limit=5", nil)
	rt.rawForward(rec, req, NeteasePrefix, up.URL, "REV_NETEASE_BASE", neteaseAllowed)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if gotPath != "/similar/songs" {
		t.Fatalf("上游路径=%q", gotPath)
	}
	if gotQuery != "limit=5&songid=347230" && gotQuery != "songid=347230&limit=5" {
		t.Fatalf("上游 query=%q", gotQuery)
	}
	if !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("响应体没原样回传：%s", rec.Body)
	}
}

func TestForwardRejectsUnknownSegment(t *testing.T) {
	rt := &router{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, QQPrefix+"/internal/secret", nil)
	rt.rawForward(rec, req, QQPrefix, "http://127.0.0.1:1", "REV_QQMUSIC_BASE", qqAllowed)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("白名单没拦住：%d %s", rec.Code, rec.Body)
	}
}

func TestForwardWithoutBaseReturns503(t *testing.T) {
	rt := &router{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, NeteasePrefix+"/healthz", nil)
	rt.rawForward(rec, req, NeteasePrefix, "", "REV_NETEASE_BASE", neteaseAllowed)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未配置时应当 503：%d %s", rec.Code, rec.Body)
	}
}

func TestForwardUpstreamErrorMaps502(t *testing.T) {
	rt := &router{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, NeteasePrefix+"/healthz", nil)
	// 127.0.0.1:1 必定连不上
	rt.rawForward(rec, req, NeteasePrefix, "http://127.0.0.1:1", "REV_NETEASE_BASE", neteaseAllowed)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("上游不通应当 502：%d %s", rec.Code, rec.Body)
	}
}

// TestLiveServices 只在两台逆向服务真在本机跑着时手动点开：
//
//	$env:REV_LIVE='1'; go test ./internal/source/rev -run TestLiveServices -v
func TestLiveServices(t *testing.T) {
	if os.Getenv("REV_LIVE") != "1" {
		t.Skip("live reverse-service probe")
	}
	cases := []struct {
		name string
		base string
		path string
		q    url.Values
	}{
		{"netease-similar", "http://127.0.0.1:18090", "/api/similar/songs", url.Values{"songid": {"347230"}}},
		{"qq-similar", "http://127.0.0.1:8080", "/api/similar", url.Values{"songid": {"97773"}}},
	}
	for _, c := range cases {
		body, status, err := New(c.base, 0).Get(t.Context(), c.path, c.q)
		if err != nil || status != 200 {
			t.Fatalf("%s: status=%d err=%v", c.name, status, err)
		}
		if !strings.Contains(string(body), `"code":0`) {
			t.Fatalf("%s: 返回异常 %s", c.name, truncate(string(body), 200))
		}
		t.Logf("%s ok, %d bytes", c.name, len(body))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
