package ac

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/deps"
	"ammusic/internal/security"
	"ammusic/internal/upstream"
)

func TestMovieIDCodec(t *testing.T) {
	id := encodeMovieID(2, 52820)
	if id < movieIDBase {
		t.Fatalf("encoded id %d below base", id)
	}
	src, vodID, ok := decodeMovieID(id)
	if !ok || src.key != "bdzy" || vodID != 52820 {
		t.Fatalf("decode = %+v %d %v", src, vodID, ok)
	}
	if isMovieID(34573) {
		t.Fatalf("anich id must not be treated as movie")
	}
	if _, _, ok := decodeMovieID(encodeMovieID(9, 1)); ok {
		t.Fatalf("unknown source index should not decode")
	}
}

func TestParseCMSPlayLines(t *testing.T) {
	src := movieSource{key: "ffzy", idx: 1, name: "非凡"}
	v := cmsVod{
		VodPlayFrom: "feifan$$$ffm3u8",
		VodPlayURL: "HD中字$https://share.example.com/share/abc#HD国语$https://share.example.com/share/def" +
			"$$$HD中字$https://vod.example.com/a/index.m3u8#HD国语$https://vod.example.com/b/index.m3u8",
	}
	lines := parseCMSPlayLines(src, v)
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2: %+v", len(lines), lines)
	}
	for _, line := range lines {
		if strings.Contains(line.URL, "/share/") {
			t.Fatalf("share page should be filtered: %+v", line)
		}
		if line.Type != "hls" || line.Caption == "" || line.RawURL != line.URL {
			t.Fatalf("unexpected line: %+v", line)
		}
	}
	if !strings.Contains(lines[0].Caption, "非凡") || !strings.Contains(lines[0].Caption, "HD中字") {
		t.Fatalf("caption = %q", lines[0].Caption)
	}

	mp4 := parseCMSPlayLines(src, cmsVod{
		VodPlayFrom: "local",
		VodPlayURL:  "正片$https://cdn.example.com/movie.mp4",
	})
	if len(mp4) != 1 || mp4[0].Type != "mp4" {
		t.Fatalf("mp4 parse = %+v", mp4)
	}
	// 无直链时不能返回空壳线路
	if got := parseCMSPlayLines(src, cmsVod{VodPlayFrom: "web", VodPlayURL: "HD$https://example.com/watch/1"}); len(got) != 0 {
		t.Fatalf("non-direct url should be filtered: %+v", got)
	}
}

func TestMovieTypeFilter(t *testing.T) {
	movies := []string{"电影", "电影片", "动作片", "动画电影", "纪录片", "4K电影", "Netflix电影"}
	for _, name := range movies {
		if !isMovieTypeName(name) {
			t.Fatalf("%q should be movie type", name)
		}
	}
	others := []string{"连续剧", "国产剧", "大陆综艺", "国产动漫", "短剧", "影视解说", "预告片", "伦理片", "篮球"}
	for _, name := range others {
		if isMovieTypeName(name) {
			t.Fatalf("%q should not be movie type", name)
		}
	}
}

func TestPickExactVodAndTitle(t *testing.T) {
	list := []cmsVod{
		{VodID: 1, VodName: "别的电影"},
		{VodID: 2, VodName: "以他人 之名"},
	}
	if v, ok := pickExactVod(list, "以他人之名"); !ok || int(v.VodID) != 2 {
		t.Fatalf("exact pick = %+v %v", v, ok)
	}
	if _, ok := pickExactVod(list, "不存在"); ok {
		t.Fatalf("should not match missing title")
	}
	if got := parseYearMillis("2026"); got <= 0 {
		t.Fatalf("year millis = %d", got)
	}
	if got := time.UnixMilli(parseYearMillis("2026")).Year(); got != 2026 {
		t.Fatalf("year = %d", got)
	}
}

func TestBuildMovieDetail(t *testing.T) {
	v := cmsVod{
		VodID:       52820,
		VodName:     "复仇者联盟5",
		VodSub:      "Avengers 5 / 复联5",
		VodPic:      "https://img.example.com/p.jpg",
		VodYear:     "2026",
		VodArea:     "美国",
		VodLang:     "英语",
		VodScore:    "6.3",
		VodDouban:   "8.1",
		VodRemarks:  "更新HD",
		TypeName:    "动作片",
		VodClass:    "科幻,动作,科幻",
		VodContent:  "&nbsp;来自<strong>多元宇宙</strong>的英雄<br>面临威胁。",
		VodDirector: "导演甲",
		VodActor:    "演员乙,演员丙",
	}
	d := buildMovieDetail(encodeMovieID(2, 52820), v)
	if d.Title != "复仇者联盟5" || len(d.Genres) != 3 || d.Genres[0] != "动作片" {
		t.Fatalf("detail = %+v", d)
	}
	if strings.Contains(d.Overview, "<") || strings.Contains(d.Overview, "&nbsp;") {
		t.Fatalf("overview not cleaned: %q", d.Overview)
	}
	if len(d.Rating) != 1 || d.Rating[0].Site != "豆瓣" || d.Rating[0].Score != 8.1 {
		t.Fatalf("rating = %+v", d.Rating)
	}
	if len(d.Region) != 1 || d.Region[0] != "美国" {
		t.Fatalf("region = %+v", d.Region)
	}
	if len(d.Titles) != 2 || d.Status != "更新HD" || d.EpisodesTotal != 1 {
		t.Fatalf("detail meta = %+v", d)
	}
}

func TestCMSFlexJSON(t *testing.T) {
	raw := `{"code":1,"msg":"ok","page":"1","pagecount":3,"list":[{"vod_id":52820,"type_id_1":"1","type_name":"动作片","vod_name":"测试","vod_year":2026,"vod_score":"8.4","vod_play_from":"dbm3u8","vod_play_url":"HD$https://cdn.example.com/x.m3u8"}]}`
	var res cmsResponse
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res.Code != 1 || len(res.List) != 1 || int(res.List[0].VodID) != 52820 || string(res.List[0].VodYear) != "2026" || string(res.List[0].VodScore) != "8.4" {
		t.Fatalf("res = %+v", res)
	}
}

// TestLiveMovies 走真实豆瓣榜单 + 公开 CMS 资源站，验证热门电影、搜索、详情与可播线路。
// 运行：AC_LIVE=1 go test ./internal/source/ac -run TestLiveMovies -v
func TestLiveMovies(t *testing.T) {
	if os.Getenv("AC_LIVE") != "1" {
		t.Skip("set AC_LIVE=1 to hit the live movie sources")
	}
	cfg := config.Default()
	cfg.RedisAddr = ""
	kv := cache.NewMemory()
	guard := security.NewGuard(cfg.Security, kv)
	up := upstream.New(cfg.Upstream)
	d := &deps.Deps{Cfg: cfg, KV: kv, Guard: guard, Up: up}
	s := &server{cfg: cfg, up: up, d: d}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	hot, err := s.moviesHot(ctx, 1)
	if err != nil {
		t.Fatalf("moviesHot: %v", err)
	}
	if len(hot.Data) == 0 {
		t.Fatalf("moviesHot returned no playable hot movies")
	}
	t.Logf("hot movies=%d first=%s id=%d subtitle=%s", len(hot.Data), hot.Data[0].Title, hot.Data[0].ID, hot.Data[0].Tagline)
	foundHot := false
	for _, it := range hot.Data[:min(len(hot.Data), 6)] {
		if strings.Contains(it.Title, "复仇者联盟") || strings.Contains(it.Title, "哪吒") {
			foundHot = true
		}
	}
	if !foundHot {
		for _, it := range hot.Data {
			if strings.Contains(it.Title, "复仇者联盟") || strings.Contains(it.Title, "哪吒") {
				foundHot = true
				break
			}
		}
	}
	if !foundHot {
		t.Logf("note: current douban hot list has no fixed sample title; first=%s", hot.Data[0].Title)
	}

	search, err := s.moviesSearch(ctx, "复仇者联盟")
	if err != nil {
		t.Fatalf("moviesSearch: %v", err)
	}
	if len(search.Data) == 0 {
		t.Fatalf("moviesSearch(复仇者联盟) returned empty")
	}
	t.Logf("search movies=%d first=%s id=%d subtitle=%s", len(search.Data), search.Data[0].Title, search.Data[0].ID, search.Data[0].Tagline)

	rawID := int(hot.Data[0].ID)
	detail, err := s.movieDetail(ctx, rawID)
	if err != nil {
		t.Fatalf("movieDetail: %v", err)
	}
	if detail.Title == "" || detail.Image == "" || detail.Overview == "" {
		t.Fatalf("detail incomplete: %+v", detail)
	}
	t.Logf("detail title=%s genres=%v region=%v rating=%+v overview=%.40s", detail.Title, detail.Genres, detail.Region, detail.Rating, detail.Overview)

	eps, err := s.movieEpisodes(ctx, rawID)
	if err != nil || len(eps.Data) != 1 || eps.Data[0].Title != "正片" {
		t.Fatalf("movieEpisodes: %v %+v", err, eps)
	}

	vod, err := s.movieVod(ctx, rawID)
	if err != nil {
		t.Fatalf("movieVod: %v", err)
	}
	if len(vod.Data) == 0 || vod.Data[0].URL == "" || vod.Data[0].Caption == "" {
		t.Fatalf("movieVod empty: %+v", vod.Data)
	}
	t.Logf("vod lines=%d first=%s | %s", len(vod.Data), vod.Data[0].Caption, vod.Data[0].URL)

	// 直接探测第一条直链，确认不是死链
	probeCtx, pcancel := context.WithTimeout(ctx, 15*time.Second)
	defer pcancel()
	resp, err := up.Do(probeCtx, upstream.Request{
		Method:  http.MethodGet,
		URL:     vod.Data[0].URL,
		Headers: map[string]string{"User-Agent": movieUA, "Range": "bytes=0-1023"},
		Timeout: 12 * time.Second,
	})
	if err != nil {
		t.Fatalf("probe play url: %v", err)
	}
	if resp.Status < 200 || resp.Status >= 400 {
		t.Fatalf("probe play url status=%d", resp.Status)
	}
	t.Logf("probe play url status=%d contentType=%s bytes=%d", resp.Status, resp.Header.Get("Content-Type"), len(resp.Body))

	// HTTP 全链路 + 缓存 + App 现有 bangumi 路由映射
	httptestMux := http.NewServeMux()
	Register(httptestMux, d)
	ticket, sessionKey, _ := guard.IssueTicket(ctx, "devhash", "k1", security.Ticket{})
	get := func(path string) *httptest.ResponseRecorder {
		return signedRequest(httptestMux, cfg, ticket, sessionKey, http.MethodGet, path, true)
	}
	for _, path := range []string{
		"/ac/api/movies/hot?page=1",
		"/ac/api/list?scope=movie&page=1",
		"/ac/api/movies/search?keyword=" + encodeQuery("复仇者联盟"),
		"/ac/api/search?scope=movie&keyword=" + encodeQuery("复仇者联盟"),
		"/ac/api/movies/detail/" + itoa(rawID),
		"/ac/api/movies/episodes/" + itoa(rawID),
		"/ac/api/movies/vod/" + itoa(rawID),
		"/ac/api/bangumi/" + itoa(rawID),
		"/ac/api/bangumi/" + itoa(rawID) + "/episodes",
		"/ac/api/bangumi/" + itoa(rawID) + "/vod/1",
		"/ac/api/bangumi/" + itoa(rawID) + "/danmaku?episode=1&skip=0",
	} {
		rec := get(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s -> %d %s", path, rec.Code, snippet(rec.Body.Bytes()))
		}
		var env struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != 0 || len(env.Data) == 0 || string(env.Data) == "null" {
			t.Fatalf("%s bad envelope: %v %s", path, err, snippet(rec.Body.Bytes()))
		}
		t.Logf("OK %-56s %6d bytes", path, len(rec.Body.Bytes()))
	}
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
