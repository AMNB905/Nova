package bd

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBodianModuleParseModels(t *testing.T) {
	wire := obj{
		"id":       json.Number("228908"),
		"name":     "晴天",
		"artist":   "周杰伦",
		"album":    "叶惠美",
		"albumId":  json.Number("12345"),
		"duration": json.Number("269"),
		"albumPic": "http://img.example/cover.webp",
		"artists": []any{
			map[string]any{"artistId": json.Number("3526"), "name": "周杰伦", "pic": "//img.example/artist.jpg"},
		},
		"pay": json.Number("1"),
	}
	song := parseSongWire(wire)
	if song == nil {
		t.Fatal("parseSongWire returned nil")
	}
	if song.ID != "228908" || song.RemoteID != "228908" || song.Title != "晴天" || song.Artist != "周杰伦" {
		t.Fatalf("unexpected song identity: %+v", song)
	}
	if song.DurationMs != 269000 {
		t.Fatalf("durationMs=%d want 269000", song.DurationMs)
	}
	if song.AlbumID != "12345" || song.Source != bdSourceName {
		t.Fatalf("album/source mismatch: %+v", song)
	}
	if song.ArtworkURL != "https://img.example/cover.webp" {
		t.Fatalf("artwork=%q", song.ArtworkURL)
	}
	if len(song.CatalogArtists) != 1 || song.CatalogArtists[0].ID != "3526" || song.CatalogArtists[0].ArtworkURL != "https://img.example/artist.jpg" {
		t.Fatalf("artists=%+v", song.CatalogArtists)
	}
	if song.CatalogAlbum == nil || song.CatalogAlbum.ID != "12345" || song.CatalogAlbum.Name != "叶惠美" {
		t.Fatalf("album=%+v", song.CatalogAlbum)
	}
	if song.PlatformData["bodian_pay"] == "" {
		t.Fatalf("platformData=%v", song.PlatformData)
	}

	// 毫秒级 duration 原样保留。
	ms := parseSongWire(obj{"id": "1", "name": "x", "duration": 269000})
	if ms == nil || ms.DurationMs != 269000 {
		t.Fatalf("ms song=%+v", ms)
	}
	// 无 id 的脏数据被拒绝。
	if parseSongWire(obj{"name": "x"}) != nil {
		t.Fatal("song without numeric id should be rejected")
	}
}

func TestBodianPlaylistAndIDParse(t *testing.T) {
	p := parsePlaylistWire(obj{
		"id":           json.Number("3358370056"),
		"sourceType":   json.Number("4"),
		"name":         "周杰伦歌单",
		"musicCount":   json.Number("182"),
		"pic":          "http://img.example/pl.jpg",
		"creatorId":    json.Number("42"),
		"creatorName":  "小周",
		"description":  "经典",
		"source":       json.Number("4"),
		"musicList":    []any{},
		"playlistName": "ignored",
	}, nil, false, false, true)
	if p == nil {
		t.Fatal("playlist parse nil")
	}
	if p.ID != "pl-4-3358370056" || p.RawID != "3358370056" || p.SourceType != 4 {
		t.Fatalf("playlist id=%s raw=%s source=%d", p.ID, p.RawID, p.SourceType)
	}
	if p.TrackCount != 182 || p.Owned || p.Writable || p.Favorite {
		t.Fatalf("playlist flags wrong: %+v", p)
	}
	if p.PlatformData[BodianPublicFlag] != "true" || p.PlatformData["bodian_creator_id"] != "42" {
		t.Fatalf("platform=%v", p.PlatformData)
	}

	fav := parsePlaylistWire(obj{"id": "99"}, intPtr(BDPlaylistOwn), true, true, false)
	if fav == nil || fav.Name != "我喜欢的音乐" || !fav.Favorite || !fav.Writable || fav.ID != "pl-5-99" {
		t.Fatalf("fav=%+v", fav)
	}

	cases := []struct {
		in   string
		src  int
		raw  string
		okay bool
	}{
		{"pl-4-123", 4, "123", true},
		{"pl-0-123", 0, "123", true},
		{"123456", 0, "123456", true},
		{"pl-4-abc", 0, "", false},
		{"pl--1", 0, "", false},
		{"", 0, "", false},
	}
	for _, c := range cases {
		src, raw, ok := parsePlaylistID(c.in)
		if ok != c.okay || (ok && (src != c.src || raw != c.raw)) {
			t.Fatalf("parsePlaylistID(%q)=(%d,%q,%v) want (%d,%q,%v)", c.in, src, raw, ok, c.src, c.raw, c.okay)
		}
	}
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func TestBodianPlaylistPaginationGuard(t *testing.T) {
	total := int64(250)
	if !shouldContinueBodianPlaylistPagination(1, 100, 100, &total, nil, []string{"1"}, 100) {
		t.Fatal("page1 total250 should continue")
	}
	if !shouldContinueBodianPlaylistPagination(2, 100, 100, &total, []string{"1"}, []string{"2"}, 100) {
		t.Fatal("page2 total250 should continue")
	}
	if shouldContinueBodianPlaylistPagination(3, 100, 50, &total, []string{"2"}, []string{"3"}, 100) {
		t.Fatal("page3 total250 should stop")
	}
	if shouldContinueBodianPlaylistPagination(100, 100, 100, &total, nil, []string{"1"}, 100) {
		t.Fatal("max page should stop")
	}
	if shouldContinueBodianPlaylistPagination(1, 100, 100, nil, nil, []string{"1"}, 100) == false {
		t.Fatal("unknown total full page should continue")
	}
	if shouldContinueBodianPlaylistPagination(2, 100, 100, nil, []string{"1", "2"}, []string{"1", "2"}, 100) {
		t.Fatal("duplicate repeated page should stop")
	}
	if shouldContinueBodianPlaylistPagination(1, 100, 40, nil, nil, []string{"1"}, 100) {
		t.Fatal("short page without total should stop")
	}
	zero := int64(0)
	if !shouldContinueBodianPlaylistPagination(1, 100, 100, &zero, nil, []string{"1"}, 100) {
		t.Fatal("zero total should be treated as unknown")
	}
}

func TestConvertLrcxToKrc(t *testing.T) {
	lrcx := "[kuwo:107]\n[offset:100]\n[00:12.34]<100,300>你<100,300>好\n[00:20.00]<200,400>世界"
	krc := convertLrcxToKrc(lrcx)
	if krc == "" {
		t.Fatal("krc empty")
	}
	// octal 107 -> 71 -> startFactor=7, durationFactor=1
	// line1 start=12*1000+340=12340; word1 start=|100+300|/14=28, dur=|100-300|/2=100
	// line1 maxEnd=128 -> [12340,128]
	wantFirst := "[12340,128]<28,100,0>你<28,100,0>好"
	if !strings.Contains(krc, wantFirst) {
		t.Fatalf("krc=%q missing %q", krc, wantFirst)
	}
	if !strings.HasPrefix(krc, "[offset:100]\n") {
		t.Fatalf("offset header lost: %q", krc)
	}
	if strings.Contains(krc, "<100,300>") {
		t.Fatal("raw lrcx tags left")
	}
	if got := convertLrcxToKrc("[00:01.00] plain lyric"); got != "" {
		t.Fatalf("plain lyric should not convert: %q", got)
	}
	if got := convertLrcxToKrc("[kuwo:107]\n[00:01.00] plain"); got != "" {
		t.Fatalf("line without word tags should not convert: %q", got)
	}
}

func TestBodianStreamQualityHelpers(t *testing.T) {
	if plan := bodianBitratePlan(QualityLossless); len(plan) != 4 || plan[0] != 2000 || plan[1] != 20000 {
		t.Fatalf("lossless plan=%v", plan)
	}
	if plan := bodianBitratePlan(QualityHigh); len(plan) != 2 || plan[0] != 320 || plan[1] != 128 {
		t.Fatalf("high plan=%v", plan)
	}
	if plan := bodianBitratePlan(QualityStandard); len(plan) != 1 || plan[0] != 128 {
		t.Fatalf("standard plan=%v", plan)
	}
	if q, ok := parseRequestedQuality("flac"); !ok || q != QualityLossless {
		t.Fatalf("flac quality=%v ok=%v", q, ok)
	}
	if q, ok := parseRequestedQuality("320k"); !ok || q != QualityHigh {
		t.Fatalf("320k quality=%v ok=%v", q, ok)
	}
	if q, ok := parseRequestedQuality(""); !ok || q != QualityLossless {
		t.Fatalf("default quality=%v ok=%v", q, ok)
	}
	if _, ok := parseRequestedQuality("bogus"); ok {
		t.Fatal("bogus quality should fail")
	}
	if normalizeStreamBitrate(20000, 20000, "flac") != 2000 {
		t.Fatal("20000 flac should normalize to 2000")
	}
	if normalizeStreamBitrate(0, 320, "mp3") != 320 {
		t.Fatal("missing bitrate should fall back to requested br")
	}
	if streamQuality("flac", 2000) != QualityLossless || streamQuality("mp3", 320) != QualityHigh || streamQuality("mp3", 128) != QualityStandard {
		t.Fatal("streamQuality mapping mismatch")
	}
	if !bodianTrackIsTrial(obj{"isFreePart": true}, 269000, 269) {
		t.Fatal("explicit free part should be trial")
	}
	if !bodianTrackIsTrial(obj{}, 269000, 30) {
		t.Fatal("30s clip of 269s song should be trial")
	}
	if bodianTrackIsTrial(obj{}, 269000, 269) {
		t.Fatal("full duration should not be trial")
	}
	if bodianTrackIsTrial(obj{}, 60000, 30) {
		t.Fatal("short song heuristic should not mark trial")
	}
}

func TestBuildWinURLAndHeaders(t *testing.T) {
	u := buildWinURL("https://bd-api.kuwo.cn/api/", "search/music/list", [][2]string{
		{"keyword", "周杰伦 晴天"}, {"pn", "0"},
	}, &Credentials{UID: "42", Token: "tok", DevID: "dev1"})
	if !strings.HasPrefix(u, "https://bd-api.kuwo.cn/api/search/music/list?") {
		t.Fatalf("url=%s", u)
	}
	if !strings.Contains(u, "keyword=%E5%91%A8%E6%9D%B0%E4%BC%A6%20%E6%99%B4%E5%A4%A9") {
		t.Fatalf("url query encoding wrong: %s", u)
	}
	if !strings.Contains(u, "uid=42") || !strings.Contains(u, "token=tok") {
		t.Fatalf("url auth missing: %s", u)
	}
	u2 := buildWinURL("https://bd-api.kuwo.cn/api/", "ucenter/login/qrCode", nil, nil)
	if strings.Contains(u2, "uid=") || strings.Contains(u2, "token=") {
		t.Fatalf("anonymous url should not have auth: %s", u2)
	}
	u3 := buildWinURL("https://bd-api.kuwo.cn/api/", "ucenter/vip/give/popup", [][2]string{{"uid", "7"}, {"action", "play"}}, &Credentials{UID: "42", Token: "tok"})
	if strings.Count(u3, "uid=") != 1 || !strings.Contains(u3, "uid=7") {
		t.Fatalf("explicit uid should win and not duplicate: %s", u3)
	}

	h := winHeaders(nil, "devx", map[string]string{"plat": "android"}, true, "POST")
	if h["plat"] != "android" || h["devid"] != "devx" || h["qimei36"] != "devx" || h["Content-Type"] == "" {
		t.Fatalf("headers=%v", h)
	}
	if _, ok := h["uid"]; ok {
		t.Fatalf("anonymous headers should not contain uid: %v", h)
	}
	h2 := winHeaders(&Credentials{UID: "42", Token: "tok"}, "devx", nil, false, "GET")
	if h2["uid"] != "42" || h2["token"] != "tok" || h2["plat"] != "win" || h2["ver"] != "1.1.7" {
		t.Fatalf("auth headers=%v", h2)
	}
	if _, ok := h2["Content-Type"]; ok {
		t.Fatalf("GET should not set Content-Type: %v", h2)
	}
}

func TestParseDailyAndCommentPayload(t *testing.T) {
	// aiPlaylistDetail 直接返回歌曲数组。
	songs := parseDailySongsPayload(obj{"musicList": []any{
		map[string]any{"id": json.Number("1"), "name": "a", "artist": "x", "duration": json.Number("200")},
	}})
	if len(songs) != 1 || songs[0].ID != "1" {
		t.Fatalf("direct daily songs=%+v", songs)
	}
	// 首页模块：songList 中 id=0 的日推块。
	songs2 := parseDailySongsPayload(obj{"songList": []any{
		map[string]any{"id": json.Number("9"), "songs": []any{map[string]any{"id": "9", "name": "no"}}},
		map[string]any{"id": json.Number("0"), "songs": []any{map[string]any{"id": "2", "name": "b", "artist": "y"}}},
	}})
	if len(songs2) != 1 || songs2[0].ID != "2" {
		t.Fatalf("module daily songs=%+v", songs2)
	}
	// 无 id=0 时按标题包含“日推”选择。
	songs3 := parseDailySongsPayload(obj{"songList": []any{
		map[string]any{"id": "7", "title": "随便", "songs": []any{map[string]any{"id": "7", "name": "no"}}},
		map[string]any{"id": "8", "title": "每日日推", "songs": []any{map[string]any{"id": "8", "name": "yes", "artist": "z"}}},
	}})
	if len(songs3) != 1 || songs3[0].ID != "8" {
		t.Fatalf("title daily songs=%+v", songs3)
	}

	cm := parseCommentWire(obj{
		"id":         json.Number("123"),
		"content":    "好听",
		"time":       "2026-12-19 10:30",
		"likeCount":  json.Number("5"),
		"ipProvince": "广东",
		"ipCity":     "广州",
		"userInfo": map[string]any{
			"id": json.Number("9"), "nickname": "小明", "headImg": "http://img.example/u.jpg",
		},
	})
	if cm == nil {
		t.Fatal("comment nil")
	}
	if cm.ID != 123 || cm.Content != "好听" || cm.User.ID != 9 || cm.User.Nickname != "小明" {
		t.Fatalf("comment=%+v", cm)
	}
	if cm.User.AvatarURL != "https://img.example/u.jpg" || cm.LikedCount != 5 || cm.Location != "广东 广州" {
		t.Fatalf("comment detail=%+v", cm)
	}
	if cm.TimeMs == 0 {
		t.Fatal("comment time should parse")
	}
}

func TestParseProfileVIP(t *testing.T) {
	p := parseProfileFromPub(obj{
		"userInfo": map[string]any{
			"id": json.Number("42"), "nickname": "小周", "headImg": "http://img.example/a.webp",
			"isVip": json.Number("1"), "vipType": json.Number("1"),
		},
	}, "42", nil)
	if p.UID != "42" || p.Nickname != "小周" || p.AvatarURL != "https://img.example/a.webp" {
		t.Fatalf("profile=%+v", p)
	}
	if !p.VIPKnown || p.VIPType != 1 {
		t.Fatalf("vip=%v type=%d", p.VIPKnown, p.VIPType)
	}
	// 仅提供过期时间时按当前时间判定。
	p2 := parseProfileFromPub(obj{"userInfo": map[string]any{"nickname": "x", "vipEndTime": "1700000000000"}}, "42", nil)
	if p2.VIPKnown && p2.VIPType != 0 {
		t.Fatalf("expired vip should not be active: %+v", p2)
	}
}
