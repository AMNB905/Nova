package kg

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRankLive hits the real Kugou ranking gateway. Enable with KG_RANK_LIVE=1;
// KG_LIVE_COOKIE_FILE may point at a logged-in cookie file (optional).
func TestRankLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv("KG_RANK_LIVE")) == "" {
		t.Skip("KG_RANK_LIVE not set")
	}
	cookie := ""
	if p := strings.TrimSpace(os.Getenv("KG_LIVE_COOKIE_FILE")); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read cookie: %v", err)
		}
		cookie = strings.TrimSpace(string(raw))
	}
	s := &service{client: &http.Client{Timeout: 20 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := s.rankList(ctx, cookie, 1, 5, "0")
	if err != nil {
		t.Fatalf("rankList: %v", err)
	}
	if len(list.Info) == 0 {
		t.Fatalf("rankList returned no items")
	}
	var first struct {
		RankID   flexInt `json:"rankid"`
		RankName string  `json:"rankname"`
	}
	_ = json.Unmarshal(list.Info[0], &first)
	t.Logf("rank list: total=%d first=%d %s", int(list.Total), int(first.RankID), first.RankName)
	songs, err := s.rankSongs(ctx, cookie, strconv.Itoa(int(first.RankID)), 1, 3, "")
	if err != nil {
		t.Fatalf("rankSongs: %v", err)
	}
	if len(songs.Info) == 0 {
		t.Fatalf("rankSongs returned no items")
	}
	var song struct {
		SongName string `json:"songname"`
		Hash     string `json:"hash"`
	}
	_ = json.Unmarshal(songs.Info[0], &song)
	t.Logf("rank song: total=%d first=%s hash=%s", int(songs.Total), song.SongName, song.Hash)
}

func verifyRankSignature(t *testing.T, q url.Values) {
	t.Helper()
	params := map[string]string{}
	for k, vs := range q {
		if k == "signature" || len(vs) == 0 {
			continue
		}
		params[k] = vs[0]
	}
	want := md5HexText(recognizeSecret + sortedSignText(params) + recognizeSecret)
	if got := q.Get("signature"); got != want {
		t.Fatalf("signature = %q, want %q (params=%v)", got, want, params)
	}
}

// TestRankListHandlerEndToEnd drives the rank list route against a local fake
// upstream, checking params, signature, classify filtering and raw passthrough.
func TestRankListHandlerEndToEnd(t *testing.T) {
	oldBase := rankGatewayBase
	defer func() { rankGatewayBase = oldBase }()

	var gotPath string
	var gotQuery url.Values
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		if r.Header.Get("User-Agent") == "" {
			t.Errorf("missing User-Agent")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"timestamp":1,"total":3,"info":[` +
			`{"rankid":8888,"rankname":"TOP500","classify":1,"update_frequency":"每天","intro":"a"},` +
			`{"rankid":6666,"rankname":"飙升榜","classify":1,"update_frequency":"每天","intro":"b"},` +
			`{"rankid":31308,"rankname":"内地榜","classify":2,"update_frequency":"工作日","intro":"c"}` +
			`]}}`))
	}))
	defer upstream.Close()
	rankGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)

	req := httptest.NewRequest(http.MethodGet, "/kugou/api/rank/list?classify=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Page          int               `json:"page"`
			PageSize      int               `json:"pagesize"`
			Total         int               `json:"total"`
			Count         int               `json:"count"`
			ClassifyNames map[string]string `json:"classifyNames"`
			Items         []map[string]any  `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 200 || env.Data.Count != 2 || env.Data.Total != 3 || len(env.Data.Items) != 2 {
		t.Fatalf("unexpected payload: %s", rec.Body.String())
	}
	if env.Data.ClassifyNames["1"] != "综合热门" {
		t.Fatalf("classifyNames = %v", env.Data.ClassifyNames)
	}
	if env.Data.Items[0]["rankname"] != "TOP500" {
		t.Fatalf("raw item not preserved: %v", env.Data.Items[0])
	}
	if gotPath != rankListPath {
		t.Fatalf("upstream path = %q", gotPath)
	}
	verifyRankSignature(t, gotQuery)
	for k, want := range map[string]string{
		"appid": "1005", "clientver": "22000", "page": "1", "pagesize": "200", "parent_id": "0",
	} {
		if got := gotQuery.Get(k); got != want {
			t.Fatalf("query %s = %q, want %q", k, got, want)
		}
	}
	if gotQuery.Get("userid") != "" || gotQuery.Get("token") != "" {
		t.Fatalf("anonymous request must omit userid/token: %v", gotQuery)
	}
	for _, k := range []string{"mid", "dfid", "uuid", "clienttime"} {
		if gotQuery.Get(k) == "" {
			t.Fatalf("missing common param %s", k)
		}
	}
	// invalid integer page must be 400
	req = httptest.NewRequest(http.MethodGet, "/kugou/api/rank/list?page=x", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad page status = %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestRankSongHandlerAuth verifies userid/token pairing on upstream requests and
// the rank/song response shape.
func TestRankSongHandlerAuth(t *testing.T) {
	oldBase := rankGatewayBase
	defer func() { rankGatewayBase = oldBase }()

	var gotQuery url.Values
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"timestamp":1,"total":500,"info":[` +
			`{"sort":1,"songname":"小熊","hash":"H1","320hash":"H2","sqhash":"H3","duration":228,"album_id":"217907363","album_audio_id":"995881286","album_sizable_cover":"http://img/{size}/a.jpg"},` +
			`{"sort":2,"songname":"第二首","hash":"H4","duration":200}` +
			`]}}`))
	}))
	defer upstream.Close()
	rankGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "userid=2175596510; token=test-token; kg_mid=mid-x; kg_dfid=dfid-y; song_kugou_edition=standard")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)

	req := httptest.NewRequest(http.MethodGet, "/kugou/api/rank/song?rankid=8888&page=1&pagesize=50", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != rankSongPath {
		t.Fatalf("upstream path = %q", gotPath)
	}
	verifyRankSignature(t, gotQuery)
	if gotQuery.Get("userid") != "" || gotQuery.Get("token") != "" {
		t.Fatalf("rank requests must stay anonymous: %v", gotQuery)
	}
	if gotQuery.Get("rankid") != "8888" || gotQuery.Get("page") != "1" || gotQuery.Get("pagesize") != "50" {
		t.Fatalf("unexpected query: %v", gotQuery)
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			RankID   string           `json:"rankid"`
			Page     int              `json:"page"`
			PageSize int              `json:"pagesize"`
			Total    int              `json:"total"`
			Count    int              `json:"count"`
			Items    []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 200 || env.Data.RankID != "8888" || env.Data.Total != 500 || env.Data.Count != 2 {
		t.Fatalf("unexpected payload: %s", rec.Body.String())
	}
	if env.Data.Items[0]["songname"] != "小熊" || env.Data.Items[0]["hash"] != "H1" {
		t.Fatalf("unexpected item: %v", env.Data.Items[0])
	}
	// missing rankid must be rejected before hitting upstream
	req = httptest.NewRequest(http.MethodGet, "/kugou/api/rank/song", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "rankid") {
		t.Fatalf("missing rankid: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRankUpstreamErrorAndPartialAuth(t *testing.T) {
	oldBase := rankGatewayBase
	defer func() { rankGatewayBase = oldBase }()

	var gotQuery url.Values
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte(`{"status":0,"error_code":20018,"data":"请先登录"}`))
	}))
	defer upstream.Close()
	rankGatewayBase = upstream.URL

	// cookie has userid but no token: must not send a lone userid (upstream 20018)
	s := newRecognizeTestService(t, "userid=2175596510; song_kugou_edition=standard")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)
	req := httptest.NewRequest(http.MethodGet, "/kugou/api/rank/song?rankid=8888", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if gotQuery.Get("userid") != "" || gotQuery.Get("token") != "" {
		t.Fatalf("cookie identity must never leak into rank requests: %v", gotQuery)
	}
	if rec.Code != http.StatusFailedDependency || !strings.Contains(rec.Body.String(), "酷狗排行榜暂时不可用") {
		t.Fatalf("error mapping: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRankSongsAllPagination(t *testing.T) {
	oldBase := rankGatewayBase
	defer func() { rankGatewayBase = oldBase }()

	pages := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages = page
		size := 100
		if page == 2 {
			size = 2
		}
		items := make([]string, 0, size)
		for i := 0; i < size; i++ {
			items = append(items, fmt.Sprintf(`{"songname":"s%d-%d"}`, page, i))
		}
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"total":102,"info":[` + strings.Join(items, ",") + `]}}`))
	}))
	defer upstream.Close()
	rankGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "")
	items, total, err := s.rankSongsAll(t.Context(), "", "6666", "", 0)
	if err != nil {
		t.Fatalf("rankSongsAll: %v", err)
	}
	if total != 102 || len(items) != 102 || pages != 2 {
		t.Fatalf("total=%d len=%d pages=%d", total, len(items), pages)
	}
	items, _, err = s.rankSongsAll(t.Context(), "", "6666", "", 10)
	if err != nil || len(items) != 10 {
		t.Fatalf("limit 10 -> len=%d err=%v", len(items), err)
	}
}

func TestRankVolsAndInfoRoutes(t *testing.T) {
	oldBase := rankGatewayBase
	defer func() { rankGatewayBase = oldBase }()

	var paths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == rankVolsPath {
			_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"rank_cid":0,"vol":[{"year":2026,"vols":[{"volid":229793,"volname":"第1期"}]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"rankid":8888,"rankname":"TOP500"}}`))
	}))
	defer upstream.Close()
	rankGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)

	for _, target := range []string{"/kugou/api/rank/info?rankid=8888", "/kugou/api/rank/vols?rankid=8888"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":200`) {
			t.Fatalf("%s -> %d %s", target, rec.Code, rec.Body.String())
		}
	}
	if len(paths) != 2 || paths[0] != rankInfoPath || paths[1] != rankVolsPath {
		t.Fatalf("upstream paths = %v", paths)
	}
	// root endpoint list advertises rank routes
	req := httptest.NewRequest(http.MethodGet, "/kugou", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "/api/rank/list") || !strings.Contains(rec.Body.String(), "/api/rank/vols") {
		t.Fatalf("root endpoints missing rank: %s", rec.Body.String())
	}
}
