package kg

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func decodeRecommendBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode recommend body: %v (%s)", err, string(raw))
	}
	return body
}

func verifyRecommendSignature(t *testing.T, q url.Values, body []byte) {
	t.Helper()
	params := map[string]string{}
	for k, vs := range q {
		if k == "signature" || len(vs) == 0 {
			continue
		}
		params[k] = vs[0]
	}
	want := md5HexText(recognizeSecret + sortedSignText(params) + string(body) + recognizeSecret)
	if got := q.Get("signature"); got != want {
		t.Fatalf("signature = %q, want %q (params=%v body=%s)", got, want, params, string(body))
	}
}

// TestRecommendHandlerEndToEnd drives /kugou/api/recommend/playlists against a
// local fake upstream and checks POST body, signature, headers and mapping.
func TestRecommendHandlerEndToEnd(t *testing.T) {
	oldBase := recommendGatewayBase
	defer func() { recommendGatewayBase = oldBase }()

	var gotMethod, gotPath, gotContentType, gotUA string
	var gotQuery url.Values
	var gotHeader http.Header
	var gotBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		gotContentType = r.Header.Get("Content-Type")
		gotUA = r.Header.Get("User-Agent")
		gotHeader = r.Header.Clone()
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"has_next":1,"session":"sess-1","special_list":[` +
			`{"specialid":"7179611","specialname":"深夜emo歌曲","intro":"欢迎收听","singername":"群星","nickname":"西西里","play_count":82452846,"collectcount":71627,"imgurl":"http://c1.kgimg.com/custom/{size}/20250805/a.jpg","pic":"http://imge.kugou.com/kugouicon/165/b.jpg","tags":[{"tag_name":"流行","tag_id":9},{"tag_name":"伤感","tag_id":578}],"infos":[{"name":"x"}]},` +
			`{"specialid":8888,"specialname":"第二个歌单","nickname":"作者","play_count":"123","pic":"http://imge.kugou.com/kugouicon/165/c.jpg"}` +
			`]}}`))
	}))
	defer upstream.Close()
	recommendGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "userid=2175596510; token=test-token; kg_mid=mid-x; kg_dfid=dfid-y; uuid=uuid-z; song_kugou_edition=standard")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)

	req := httptest.NewRequest(http.MethodGet, "/kugou/api/recommend/playlists?page=2&pagesize=12&module_id=15&area_code=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotMethod != http.MethodPost || gotPath != recommendPath {
		t.Fatalf("upstream = %s %s", gotMethod, gotPath)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Fatalf("content-type = %q", gotContentType)
	}
	if gotUA == "" || gotHeader.Get("clienttime") == "" || gotHeader.Get("mid") != "mid-x" || gotHeader.Get("dfid") != "dfid-y" {
		t.Fatalf("missing headers: %v", gotHeader)
	}
	verifyRecommendSignature(t, gotQuery, gotBody)
	for k, want := range map[string]string{
		"appid": "1005", "clientver": "22000", "mid": "mid-x", "dfid": "dfid-y", "uuid": "uuid-z", "fakem": "",
	} {
		if got := gotQuery.Get(k); got != want {
			t.Fatalf("query %s = %q, want %q (all=%v)", k, got, want, gotQuery)
		}
	}
	body := decodeRecommendBody(t, gotBody)
	if body["appid"] != "1005" || body["userid"] != "2175596510" || body["platform"] != "android" {
		t.Fatalf("unexpected body: %v", body)
	}
	if body["clientver"] != float64(22000) || body["module_id"] != float64(15) || body["page"] != float64(2) || body["pagesize"] != float64(12) {
		t.Fatalf("unexpected numeric body: %v", body)
	}
	tokenStr, ok := body["token"].(string)
	if !ok {
		t.Fatalf("token must be a JSON string, got %T", body["token"])
	}
	var tokenObj map[string]string
	if err := json.Unmarshal([]byte(tokenStr), &tokenObj); err != nil || tokenObj["token"] != "test-token" {
		t.Fatalf("token payload = %q (%v)", tokenStr, err)
	}
	clientTime := gotQuery.Get("clienttime")
	clientTimeNum := body["clienttime"].(float64)
	wantKey := md5HexText("1005" + recognizeSecret + "22000" + clientTime)
	if body["key"] != wantKey {
		t.Fatalf("key = %v, want %s", body["key"], wantKey)
	}
	if int64(clientTimeNum) != parseInt64(t, clientTime) {
		t.Fatalf("clienttime mismatch: body=%v query=%s", clientTimeNum, clientTime)
	}
	section := body["special_recommend"].(map[string]any)
	if section["withsong"] != float64(0) || section["area_code"] != "1" {
		t.Fatalf("special_recommend = %v", section)
	}

	var env struct {
		Code int `json:"code"`
		Data struct {
			Page     int              `json:"page"`
			PageSize int              `json:"pagesize"`
			HasNext  bool             `json:"has_next"`
			Session  string           `json:"session"`
			Count    int              `json:"count"`
			Items    []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 200 || env.Data.Page != 2 || env.Data.PageSize != 12 || !env.Data.HasNext || env.Data.Session != "sess-1" || env.Data.Count != 2 {
		t.Fatalf("unexpected payload: %s", rec.Body.String())
	}
	first := env.Data.Items[0]
	if first["id"] != "7179611" || first["name"] != "深夜emo歌曲" || first["creator"] != "西西里" {
		t.Fatalf("first item = %v", first)
	}
	if first["cover"] != "https://c1.kgimg.com/custom/1500/20250805/a.jpg" {
		t.Fatalf("cover = %v", first["cover"])
	}
	if first["playCount"].(float64) != 82452846 || first["collectCount"].(float64) != 71627 {
		t.Fatalf("counts = %v", first)
	}
	if tags, ok := first["tags"].([]any); !ok || len(tags) != 2 || tags[1] != "伤感" {
		t.Fatalf("tags = %v", first["tags"])
	}
	second := env.Data.Items[1]
	if second["id"] != "8888" || second["cover"] != "https://imge.kugou.com/kugouicon/400/c.jpg" || second["playCount"].(float64) != 123 {
		t.Fatalf("second item = %v", second)
	}
	if _, ok := first["infos"]; ok {
		t.Fatalf("raw infos must not leak into item: %v", first)
	}
}

func parseInt64(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			t.Fatalf("not an integer: %q", s)
		}
		n = n*10 + int64(ch-'0')
	}
	return n
}

// TestRecommendAuthFallbackAndAnonymous verifies that a rejected login token
// falls back to an anonymous request, and anonymous requests stay anonymous.
func TestRecommendAuthFallbackAndAnonymous(t *testing.T) {
	oldBase := recommendGatewayBase
	defer func() { recommendGatewayBase = oldBase }()

	var bodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := decodeRecommendBody(t, raw)
		bodies = append(bodies, body)
		if body["userid"] != "0" {
			_, _ = w.Write([]byte(`{"status":0,"error_code":20018,"data":"请先登录"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"has_next":1,"special_list":[{"specialid":"1","specialname":"匿名推荐"}]}}`))
	}))
	defer upstream.Close()
	recommendGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "userid=2175596510; token=test-token; song_kugou_edition=standard")
	res, err := s.recommendPlaylists(t.Context(), "userid=2175596510; token=test-token", recommendOptions{})
	if err != nil {
		t.Fatalf("recommendPlaylists: %v", err)
	}
	if len(res.SpecialList) != 1 || len(bodies) != 2 {
		t.Fatalf("fallback failed: items=%d attempts=%d", len(res.SpecialList), len(bodies))
	}
	if bodies[0]["userid"] != "2175596510" || bodies[1]["userid"] != "0" {
		t.Fatalf("unexpected userids: %v %v", bodies[0]["userid"], bodies[1]["userid"])
	}
	if bodies[1]["token"] != `{"token":""}` {
		t.Fatalf("anonymous token = %v", bodies[1]["token"])
	}

	bodies = nil
	if _, err := s.recommendPlaylists(t.Context(), "", recommendOptions{}); err != nil {
		t.Fatalf("anonymous recommend: %v", err)
	}
	if len(bodies) != 1 || bodies[0]["userid"] != "0" {
		t.Fatalf("anonymous should issue one request: %v", bodies)
	}
}

func TestRecommendUpstreamErrorAndValidation(t *testing.T) {
	oldBase := recommendGatewayBase
	defer func() { recommendGatewayBase = oldBase }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":0,"error_code":500,"data":"推荐服务繁忙"}`))
	}))
	defer upstream.Close()
	recommendGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)

	req := httptest.NewRequest(http.MethodGet, "/kugou/api/recommend/playlists", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusFailedDependency || !strings.Contains(rec.Body.String(), "酷狗推荐歌单暂时不可用") {
		t.Fatalf("error mapping: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/kugou/api/recommend/playlists?page=x", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "page") {
		t.Fatalf("bad page: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/kugou/api/recommend/playlists", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d body=%s", rec.Code, rec.Body.String())
	}

	// root endpoint list advertises the recommend route
	req = httptest.NewRequest(http.MethodGet, "/kugou", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "/api/recommend/playlists") {
		t.Fatalf("root endpoints missing recommend: %s", rec.Body.String())
	}
}

// TestRecommendLive hits the real Kugou gateway. Enable with KG_RECOMMEND_LIVE=1;
// KG_LIVE_COOKIE_FILE may point at a logged-in cookie file (optional).
func TestRecommendLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv("KG_RECOMMEND_LIVE")) == "" {
		t.Skip("KG_RECOMMEND_LIVE not set")
	}
	s := &service{client: &http.Client{Timeout: 20 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := s.recommendPlaylists(ctx, "", recommendOptions{})
	if err != nil {
		t.Fatalf("recommendPlaylists: %v", err)
	}
	if len(res.SpecialList) == 0 {
		t.Fatalf("recommend returned no items")
	}
	items := recommendPlaylistItems(res.SpecialList)
	t.Logf("recommend items=%d first=%s id=%s", len(items), items[0].Name, items[0].ID)
}
