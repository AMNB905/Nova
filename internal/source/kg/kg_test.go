package kg

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ammusic/internal/config"
	"ammusic/internal/deps"
)

// ---------------------------------------------------------------------------
// Editions & cookie handling
// ---------------------------------------------------------------------------

func TestEditionDefaultsAndCookie(t *testing.T) {
	if got := editionFromCookie(""); got.StoredValue != "concept" {
		t.Fatalf("default edition = %q, want concept", got.StoredValue)
	}
	if got := editionFromCookie("userid=1; song_kugou_edition=standard; token=x"); got.AppID != "1005" {
		t.Fatalf("standard appId = %q, want 1005", got.AppID)
	}
	if got := editionFromCookie("song_kugou_edition=weird"); got.StoredValue != "concept" {
		t.Fatalf("unknown edition should fall back to concept, got %q", got.StoredValue)
	}
	cookie := setEditionCookie("userid=1; token=abc; song_kugou_edition=concept", Standard)
	if !strings.Contains(cookie, "song_kugou_edition=standard") || strings.Contains(cookie, "song_kugou_edition=concept") {
		t.Fatalf("setEditionCookie = %q", cookie)
	}
	if got := editionFromCookie(cookie); got.AppID != "1005" {
		t.Fatalf("cookie edition after set = %q", got.StoredValue)
	}
}

func TestKugouAuthRequiresAccount(t *testing.T) {
	if _, err := kugouAuth("mid=abc; dfid=xyz"); err == nil {
		t.Fatal("expected error without userid/token")
	}
	auth, err := kugouAuth("userid=123456; token=deadbeef; mid=m1; dfid=d1")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	if auth.UserID != "123456" || auth.Token != "deadbeef" || auth.Edition.StoredValue != "concept" {
		t.Fatalf("unexpected auth: %+v", auth)
	}
}

func TestRequestCookieWhitelist(t *testing.T) {
	req := kugouRequestCookie("userid=1; token=t; mid=m; dfid=d; nickname=bob; picture=http://x")
	for _, banned := range []string{"nickname", "picture"} {
		if strings.Contains(req, banned) {
			t.Fatalf("request cookie leaked %s: %q", banned, req)
		}
	}
	if !strings.Contains(req, "userid=1") || !strings.Contains(req, "token=t") {
		t.Fatalf("request cookie missing session fields: %q", req)
	}
}

// ---------------------------------------------------------------------------
// Signing / crypto
// ---------------------------------------------------------------------------

func TestAndroidSignatureDeterministicAndSorted(t *testing.T) {
	salt := "LnT6xpN3khm36zse0QzvmgTZ3waWdRSA"
	a := kugouAndroidSignature(map[string]string{"b": "2", "a": "1"}, `{"x":1}`, salt)
	b := kugouAndroidSignature(map[string]string{"a": "1", "b": "2"}, `{"x":1}`, salt)
	if a != b {
		t.Fatalf("signature depends on map order: %s vs %s", a, b)
	}
	if len(a) != 32 {
		t.Fatalf("signature length = %d", len(a))
	}
	if got := sortedSignText(map[string]string{"b": "2", "a": "1"}); got != "a=1b=2" {
		t.Fatalf("sortedSignText = %q", got)
	}
	if kugouAndroidSignature(map[string]string{"a": "1"}, `{"x":2}`, salt) == a {
		t.Fatal("signature ignores body")
	}
}

func TestRSAEncryptDeviceKeys(t *testing.T) {
	for _, ed := range []Edition{Concept, Standard} {
		pub, err := editionDevicePublicKey(ed)
		if err != nil {
			t.Fatalf("%s public key: %v", ed.StoredValue, err)
		}
		cipher, err := rsaEncryptPKCS1([]byte(`{"k":"v"}`), pub)
		if err != nil {
			t.Fatalf("%s encrypt: %v", ed.StoredValue, err)
		}
		if len(cipher) != pub.Size() {
			t.Fatalf("%s cipher len = %d, want %d", ed.StoredValue, len(cipher), pub.Size())
		}
		noPad, err := rsaEncryptNoPaddingHex(make([]byte, 16), pub)
		if err != nil {
			t.Fatalf("%s nopad: %v", ed.StoredValue, err)
		}
		if len(noPad) != pub.Size()*2 || strings.ToLower(noPad) != noPad {
			t.Fatalf("%s nopad hex invalid (len=%d)", ed.StoredValue, len(noPad))
		}
	}
	if _, err := kugouLitePublicKey(); err != nil {
		t.Fatalf("lite public key: %v", err)
	}
}

func TestAESRoundTripAndPlaylistEncrypt(t *testing.T) {
	seed := "abcdef"
	key, iv, err := pkcs5KeyIV(seed)
	if err != nil {
		t.Fatalf("pkcs5KeyIV: %v", err)
	}
	if len(key) != 16 || len(iv) != 16 {
		t.Fatalf("key/iv len = %d/%d", len(key), len(iv))
	}
	plain := []byte(`{"listid":123,"total_ver":0,"type":1}`)
	enc, err := aesCBCEncryptPKCS7(key, iv, plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	dec, err := aesCBCDecryptPKCS7(key, iv, enc)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if !bytes.Equal(dec, plain) {
		t.Fatalf("roundtrip mismatch: %q", dec)
	}
	// Corrupt padding must fail cleanly rather than silently returning garbage.
	if _, err := aesCBCDecryptPKCS7(key, iv, append(enc[:len(enc)-1], enc[len(enc)-1]^0xff)); err == nil {
		t.Fatal("expected padding error")
	}
	payload, err := kugouPlaylistEncrypt(string(plain))
	if err != nil || len(payload.seed) != 6 || payload.encodedBody == "" {
		t.Fatalf("kugouPlaylistEncrypt = %+v, err=%v", payload, err)
	}
}

// ---------------------------------------------------------------------------
// Lyrics (KRC / LRC)
// ---------------------------------------------------------------------------

func buildTestKrc(t *testing.T, krcText string) string {
	t.Helper()
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	if _, err := zw.Write([]byte(krcText)); err != nil {
		t.Fatalf("zlib write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zlib close: %v", err)
	}
	body := z.Bytes()
	// XOR from byte 4 onward with the per-index key (same as decoder).
	encoded := make([]byte, 0, len(krcHeader)+len(body))
	encoded = append(encoded, krcHeader...)
	for i, b := range body {
		encoded = append(encoded, b^krcXORKey[i%len(krcXORKey)])
	}
	return base64.StdEncoding.EncodeToString(encoded)
}

func TestDecodeKugouKrcPayload(t *testing.T) {
	translation := base64.StdEncoding.EncodeToString([]byte(`{"content":[{"type":1,"lyricContent":[["你好"],["世界"]]}]}`))
	krc := "[ti:测试歌曲]\n[1000,500]<0,100,0>Hello <100,200,0>world\n[2000,800]<0,50,0>Second line\n[language:" + translation + "]\n"
	payload := buildTestKrc(t, krc)
	lyrics := decodeKugouKrcPayload(payload)
	if lyrics == nil {
		t.Fatal("decodeKugouKrcPayload returned nil")
	}
	if !strings.Contains(lyrics.OriginalLrc, "[00:01.000]Hello world") || !strings.Contains(lyrics.OriginalLrc, "[00:02.000]Second line") {
		t.Fatalf("unexpected original lrc:\n%s", lyrics.OriginalLrc)
	}
	if strings.Contains(lyrics.OriginalLrc, "<0,100,0>") {
		t.Fatalf("word timings leaked into plain lrc: %s", lyrics.OriginalLrc)
	}
	if lyrics.WordTimedLyrics == "" || lyrics.WordTimingFormat == "" {
		t.Fatalf("expected word-timed lyrics, got %+v", lyrics)
	}
	if !strings.Contains(lyrics.TranslationLrc, "你好") || !strings.Contains(lyrics.TranslationLrc, "世界") {
		t.Fatalf("unexpected translation lrc: %q", lyrics.TranslationLrc)
	}
}

func TestDecodeKugouLrcAndUsability(t *testing.T) {
	plain := "[00:00.000]纯音乐，请欣赏"
	if isUsableTimedLyrics(plain) {
		t.Fatal("placeholder lyrics should be rejected")
	}
	usable := "[00:01.000]Hello\n[00:05.000]World"
	if !isUsableTimedLyrics(usable) {
		t.Fatal("usable lyrics rejected")
	}
	lrc := decodeKugouLrcPayload(base64.StdEncoding.EncodeToString([]byte(usable)))
	if lrc == nil || lrc.OriginalLrc != usable {
		t.Fatalf("decodeKugouLrcPayload = %+v", lrc)
	}
	if got := decodeKugouLrcPayload(usable); got == nil || got.OriginalLrc != usable {
		t.Fatalf("plain LRC fallback = %+v", got)
	}
	if got := decodeKugouKrcPayload(base64.StdEncoding.EncodeToString([]byte("not a krc document"))); got != nil {
		t.Fatalf("non-KRC payload should decode to nil, got %+v", got)
	}
}

// ---------------------------------------------------------------------------
// Song parsing & trial detection
// ---------------------------------------------------------------------------

func TestKugouSongParsing(t *testing.T) {
	item := map[string]any{
		"filename":        "周杰伦 - 晴天.flac",
		"hash":            "0123456789abcdef0123456789abcdef",
		"timelen":         json.Number("269000"),
		"album_id":        "12345",
		"album_name":      "叶惠美",
		"album_audio_id":  "987654",
		"fileid":          "555",
		"singerinfo":      []any{map[string]any{"name": "周杰伦"}},
		"cover":           "http://imge.kugou.com/stdmusic/{size}/cover.jpg",
		"media_privilege": json.Number("8"),
	}
	song := kugouSong(item, "111")
	if song == nil {
		t.Fatal("kugouSong returned nil")
	}
	if song.Title != "晴天" || song.Artist != "周杰伦" || song.Album != "叶惠美" {
		t.Fatalf("unexpected song: %+v", song)
	}
	if song.DurationMs != 269000 || song.ID != "987654" {
		t.Fatalf("duration/id mismatch: %+v", song)
	}
	if song.PlatformData["requires_vip"] != "1" {
		t.Fatalf("requires_vip not set: %+v", song.PlatformData)
	}
	if song.PlatformData["fileid"] != "555" || song.PlatformData["fileid_listid"] != "111" {
		t.Fatalf("fileid platform data: %+v", song.PlatformData)
	}
	if !strings.HasPrefix(song.ArtworkURL, "https://") {
		t.Fatalf("artwork should be normalized to https: %q", song.ArtworkURL)
	}
	// Search-shaped item (raw fields absent) falls back to stable id.
	item2 := map[string]any{
		"filename": "歌手 - 歌名.mp3",
		"hash":     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"timelen":  json.Number("180"),
	}
	song2 := kugouSong(item2, "")
	if song2 == nil || song2.Title != "歌名" || song2.Artist != "歌手" || song2.DurationMs != 180000 {
		t.Fatalf("song2 = %+v", song2)
	}
	if song2.ID == "" {
		t.Fatal("song2 should get a stable id")
	}
}

func TestParseKugouSearchSongAndPage(t *testing.T) {
	root := map[string]any{
		"data": map[string]any{
			"total": json.Number("2"),
			"lists": []any{
				map[string]any{
					"FileHash":   "0123456789abcdef0123456789abcdef",
					"SongName":   "晴天",
					"SingerName": "周杰伦",
					"AlbumName":  "叶惠美",
					"AlbumID":    "12345",
					"Duration":   json.Number("269"),
					"MixSongID":  "987654",
					"HQFileHash": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				},
				map[string]any{"FileHash": "short", "SongName": "无效"},
			},
		},
	}
	res, err := parseKugouSongSearchPage(root, 0, 20)
	if err != nil {
		t.Fatalf("parse page: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Title != "晴天" || res.Items[0].RemoteID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("unexpected items: %+v", res.Items)
	}
	if res.Items[0].PlatformData["hq_hash"] != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("hq hash missing: %+v", res.Items[0].PlatformData)
	}
	if res.Total == nil || *res.Total != 2 || res.NextOffset != nil {
		t.Fatalf("pagination mismatch: %+v", res)
	}
}

func TestDetectKugouTrialResponse(t *testing.T) {
	cases := []struct {
		name     string
		root     map[string]any
		fullMs   int64
		expected bool
	}{
		{"full length", map[string]any{"timeLength": json.Number("250")}, 250000, false},
		{"short trial", map[string]any{"timeLength": json.Number("30")}, 250000, true},
		{"free part flag", map[string]any{"is_free_part": json.Number("1"), "timeLength": json.Number("250")}, 250000, true},
		{"free part flag missing", map[string]any{"is_free_part": json.Number("0"), "timeLength": json.Number("250")}, 250000, false},
		{"unknown length", map[string]any{}, 250000, false},
	}
	for _, tc := range cases {
		if got := detectKugouTrialResponse(tc.root, tc.fullMs); got != tc.expected {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.expected)
		}
	}
}

func TestQualityFallbackChain(t *testing.T) {
	chain := kugouFallbackChain(QualityLossless)
	if len(chain) == 0 || chain[0] != QualityLossless {
		t.Fatalf("chain should start with LOSSLESS: %v", chain)
	}
	chain = kugouFallbackChain(QualityNAC)
	if chain[0] != QualityHiRes {
		t.Fatalf("NAC should normalize to HI_RES: %v", chain)
	}
	if q, ok := parseRequestedQuality(""); !ok || q != QualityLossless {
		t.Fatalf("default requested quality = %v %v", q, ok)
	}
	if _, ok := parseRequestedQuality("bogus"); ok {
		t.Fatal("bogus quality should not parse")
	}
}

// ---------------------------------------------------------------------------
// Account pure helpers
// ---------------------------------------------------------------------------

func TestPlaylistCatalogParsingAndOrdering(t *testing.T) {
	root := map[string]any{
		"data": map[string]any{
			"info": map[string]any{
				"collect": []any{
					map[string]any{"listid": json.Number("11"), "name": "收藏A", "type": json.Number("1")},
					map[string]any{"listid": json.Number("22"), "name": "自建B", "type": json.Number("0")},
				},
				"love": []any{
					map[string]any{"listid": json.Number("33"), "name": "我喜欢", "is_def": json.Number("2")},
				},
			},
		},
	}
	rows, err := extractKugouPlaylistRows(root)
	if err != nil || len(rows) != 3 {
		t.Fatalf("extractKugouPlaylistRows = %d, %v", len(rows), err)
	}
	var playlists []Playlist
	for _, row := range rows {
		if p := parseKugouPlaylistRow(row, "100"); p != nil {
			playlists = append(playlists, *p)
		}
	}
	ordered := orderKugouPlaylists(playlists)
	if len(ordered) != 3 || ordered[0].Name != "我喜欢" || !ordered[0].Favorite || !ordered[0].Owned {
		t.Fatalf("ordered playlists: %+v", ordered)
	}
	byName := map[string]Playlist{}
	for _, p := range ordered {
		byName[p.Name] = p
	}
	if !byName["自建B"].Owned || !byName["自建B"].Writable || byName["收藏A"].Owned || byName["收藏A"].Writable {
		t.Fatalf("ownership mismatch: %+v", byName)
	}
	if byName["自建B"].ID != "cloudlist:22" || byName["收藏A"].ID != "cloudlist:11" {
		t.Fatalf("ids: %+v", byName)
	}
	if _, err := extractKugouPlaylistRows(map[string]any{"data": map[string]any{}}); err == nil {
		t.Fatal("expected error for missing lists")
	}
}

func TestCollectedAlbumsAndFollowedArtists(t *testing.T) {
	rows := []kugouPlaylistRow{
		{item: map[string]any{
			"source": "2", "musiclib_id": "900", "name": "专辑甲",
			"authors": []any{map[string]any{"author_id": "77", "author_name": "歌手甲"}},
			"pic":     "http://img/{size}.jpg", "count": json.Number("10"),
		}, category: catCollected},
		{item: map[string]any{"source": "2", "is_del": "1", "musiclib_id": "901", "name": "已删除"}, category: catCollected},
		{item: map[string]any{"source": "1", "listid": "1", "name": "歌单"}, category: catCollected},
	}
	albums := parseKugouCollectedAlbumsFromRows(rows)
	if len(albums) != 1 || albums[0].ID != "900" || albums[0].Name != "专辑甲" || albums[0].ArtistName != "歌手甲" {
		t.Fatalf("albums = %+v", albums)
	}
	if albums[0].ArtworkURL != "https://img/1500.jpg" {
		t.Fatalf("album artwork = %q", albums[0].ArtworkURL)
	}
	if albums[0].SongCount == nil || *albums[0].SongCount != 10 {
		t.Fatalf("album song count = %v", albums[0].SongCount)
	}

	followed, err := parseKugouFollowedArtists(map[string]any{
		"data": map[string]any{
			"lists": []any{
				map[string]any{"singerid": json.Number("123"), "singername": "歌手A", "pic": "http://p/{size}"},
				map[string]any{"singerid": json.Number("0"), "singername": "无效"},
			},
		},
	})
	if err != nil || len(followed) != 1 || followed[0].ID != "123" || followed[0].ArtworkURL != "https://p/1500" {
		t.Fatalf("followed = %+v, err=%v", followed, err)
	}
	if _, err := parseKugouFollowedArtists(map[string]any{"data": map[string]any{}}); err == nil {
		t.Fatal("expected incomplete follow directory error")
	}
}

func TestVipStateParsing(t *testing.T) {
	// Legacy union vip shape.
	known, vip := kugouVipState(map[string]any{
		"errno": json.Number("0"), "error_code": json.Number("0"),
		"vipRemains": json.Number("10"), "isExpiredMember": json.Number("0"), "role": json.Number("1"),
	}, Concept)
	if !known || !vip {
		t.Fatalf("legacy vip state = %v %v", known, vip)
	}
	// Not known at all.
	if known, _ := kugouVipState(map[string]any{"foo": "bar"}, Concept); known {
		t.Fatal("unparseable response should not be known")
	}
	// Standard edition mobile shape.
	known, vip = kugouVipState(map[string]any{
		"status": json.Number("1"), "data": map[string]any{"is_vip": "1"},
	}, Standard)
	if !known || !vip {
		t.Fatalf("standard vip state = %v %v", known, vip)
	}
	// busi_vip array.
	known, vip = kugouVipState(map[string]any{
		"status": json.Number("1"), "error_code": json.Number("0"),
		"data": map[string]any{"busi_vip": []any{map[string]any{"is_vip": json.Number("1")}}},
	}, Concept)
	if !known || !vip {
		t.Fatalf("busi vip state = %v %v", known, vip)
	}
}

func TestPlaylistAckAndCheckInClassify(t *testing.T) {
	cases := []struct {
		root map[string]any
		ok   bool
	}{
		{map[string]any{"status": json.Number("1")}, true},
		{map[string]any{"status": json.Number("200"), "error_code": json.Number("0")}, true},
		{map[string]any{"data": map[string]any{"status": json.Number("1")}}, true},
		{map[string]any{"status": json.Number("0")}, false},
		{map[string]any{"status": json.Number("1"), "error_code": json.Number("5")}, false},
		{map[string]any{"data": map[string]any{}}, false},
	}
	for i, tc := range cases {
		err := requireKugouAlbumMutationAck(tc.root)
		if (err == nil) != tc.ok {
			t.Errorf("case %d: err=%v want ok=%v", i, err, tc.ok)
		}
	}
	if !classifyKugouDailyCheckInResponse(true, map[string]any{"status": json.Number("1"), "code": json.Number("0")}) {
		t.Fatal("successful check-in should classify true")
	}
	if !classifyKugouDailyCheckInResponse(true, map[string]any{"error_code": json.Number("131001")}) {
		t.Fatal("already-received code should classify true")
	}
	if classifyKugouDailyCheckInResponse(false, map[string]any{"status": json.Number("1")}) {
		t.Fatal("http failure should classify false")
	}
}

func TestSongPaginationContinuation(t *testing.T) {
	if !shouldContinueKugouSongPagination(20, 1, 20, 20, 0, nil, []string{"a"}) {
		t.Fatal("expected continuation for full page without total")
	}
	if shouldContinueKugouSongPagination(20, 1, 20, 20, 0, []string{"a"}, []string{"a"}) {
		t.Fatal("repeated page keys should stop pagination")
	}
	if shouldContinueKugouSongPagination(20, 1, 20, 20, 20, nil, []string{"a"}) {
		t.Fatal("cursor reached total should stop")
	}
	if shouldContinueKugouSongPagination(20, 1, 20, 10, 0, nil, []string{"a"}) {
		t.Fatal("short page without total should stop")
	}
}

// ---------------------------------------------------------------------------
// HTTP routing (offline)
// ---------------------------------------------------------------------------

type testEnvelope struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
	Msg  string          `json:"msg"`
}

func newTestService(t *testing.T) (*service, *http.ServeMux) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Kugou.CookieFile = filepath.Join(dir, "cookie.txt")
	cfg.Kugou.AdminTokenFile = filepath.Join(dir, "admin_token.txt")
	if err := os.WriteFile(cfg.Kugou.AdminTokenFile, []byte("secret-token"), 0o600); err != nil {
		t.Fatalf("write admin token: %v", err)
	}
	s := newService(&deps.Deps{Cfg: cfg})
	mux := http.NewServeMux()
	mux.HandleFunc("/kg", s.handle)
	mux.HandleFunc("/kg/", s.handle)
	return s, mux
}

func doJSON(t *testing.T, mux http.Handler, method, target, body string, headers map[string]string) (int, testEnvelope) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s: invalid JSON response %q: %v", method, target, rec.Body.String(), err)
	}
	return rec.Code, env
}

func TestHTTPHealthAndRoot(t *testing.T) {
	_, mux := newTestService(t)
	status, env := doJSON(t, mux, http.MethodGet, "/kg", "", nil)
	if status != 200 || env.Code != 200 {
		t.Fatalf("root status=%d env=%+v", status, env)
	}
	var root struct {
		Service   string   `json:"service"`
		Edition   string   `json:"edition"`
		Endpoints []string `json:"endpoints"`
	}
	if err := json.Unmarshal(env.Data, &root); err != nil {
		t.Fatalf("root data: %v", err)
	}
	if root.Service != "am-kugou" || root.Edition != "concept" || len(root.Endpoints) == 0 {
		t.Fatalf("root payload = %+v", root)
	}
	status, env = doJSON(t, mux, http.MethodGet, "/kg/api/health", "", nil)
	if status != 200 || env.Code != 200 {
		t.Fatalf("health status=%d env=%+v", status, env)
	}
	var health struct {
		OK        bool   `json:"ok"`
		LoggedIn  bool   `json:"loggedIn"`
		CredState string `json:"credentialState"`
	}
	if err := json.Unmarshal(env.Data, &health); err != nil {
		t.Fatalf("health data: %v", err)
	}
	if !health.OK || health.LoggedIn || health.CredState != "missing" {
		t.Fatalf("health payload = %+v", health)
	}
	status, env = doJSON(t, mux, http.MethodGet, "/kg/api/session", "", nil)
	if status != 200 || env.Code != 200 {
		t.Fatalf("session status=%d env=%+v", status, env)
	}
	var sess Session
	if err := json.Unmarshal(env.Data, &sess); err != nil {
		t.Fatalf("session data: %v", err)
	}
	if sess.LoggedIn || sess.Edition != "concept" {
		t.Fatalf("session = %+v", sess)
	}
	// Unknown endpoint -> 404 envelope.
	status, env = doJSON(t, mux, http.MethodGet, "/kg/api/nope", "", nil)
	if status != 404 || env.Code != 404 {
		t.Fatalf("unknown endpoint status=%d env=%+v", status, env)
	}
}

func TestHTTPCredentialsAdminFlow(t *testing.T) {
	s, mux := newTestService(t)
	cookie := "userid=123456; token=tok; mid=m; dfid=d; nickname=tester; vip_type=3; pic=https%3A%2F%2Fimg%2Fa.jpg"

	// Without token -> 403.
	status, _ := doJSON(t, mux, http.MethodPost, "/kg/api/credentials", `{"cookie":"`+cookie+`"}`, nil)
	if status != 403 {
		t.Fatalf("missing admin token status=%d, want 403", status)
	}
	// Invalid cookie -> 400.
	status, _ = doJSON(t, mux, http.MethodPost, "/kg/api/credentials", `{"cookie":"mid=only"}`, map[string]string{"X-KG-Token": "secret-token"})
	if status != 400 {
		t.Fatalf("invalid cookie status=%d, want 400", status)
	}
	// The concept module rejects a standard-edition credential push and points to /kugou.
	status, env := doJSON(t, mux, http.MethodPost, "/kg/api/credentials", `{"cookie":"`+cookie+`","edition":"standard"}`, map[string]string{"X-KG-Token": "secret-token"})
	if status != 400 {
		t.Fatalf("concept module accepted standard edition: status=%d env=%+v", status, env)
	}
	// Valid JSON body saves the concept edition.
	status, env = doJSON(t, mux, http.MethodPost, "/kg/api/credentials", `{"cookie":"`+cookie+`","edition":"concept"}`, map[string]string{"X-KG-Token": "secret-token"})
	if status != 200 || env.Code != 200 {
		t.Fatalf("credentials save status=%d env=%+v", status, env)
	}
	var saved struct {
		Updated bool    `json:"updated"`
		UserID  string  `json:"userId"`
		Edition string  `json:"edition"`
		Session Session `json:"session"`
	}
	if err := json.Unmarshal(env.Data, &saved); err != nil {
		t.Fatalf("credentials data: %v", err)
	}
	if !saved.Updated || saved.UserID != "123456" || saved.Edition != "concept" || !saved.Session.LoggedIn {
		t.Fatalf("saved = %+v", saved)
	}
	if saved.Session.Nickname != "tester" || saved.Session.AvatarURL == "" || saved.Session.VIPType != 3 {
		t.Fatalf("session = %+v", saved.Session)
	}
	if got := s.creds.Cookie(); !strings.Contains(got, "song_kugou_edition=concept") {
		t.Fatalf("stored cookie = %q", got)
	}
	status, env = doJSON(t, mux, http.MethodGet, "/kg/api/health", "", nil)
	if status != 200 {
		t.Fatalf("health after login status=%d", status)
	}
	var health struct {
		LoggedIn  bool   `json:"loggedIn"`
		UserID    string `json:"userId"`
		Edition   string `json:"edition"`
		CredState string `json:"credentialState"`
	}
	_ = json.Unmarshal(env.Data, &health)
	if !health.LoggedIn || health.UserID != "123456" || health.Edition != "concept" || health.CredState != "loaded" {
		t.Fatalf("health after login = %+v", health)
	}
	// Logout clears the cookie.
	status, env = doJSON(t, mux, http.MethodPost, "/kg/api/logout", "", map[string]string{"X-KG-Token": "secret-token"})
	if status != 200 || env.Code != 200 {
		t.Fatalf("logout status=%d env=%+v", status, env)
	}
	status, env = doJSON(t, mux, http.MethodGet, "/kg/api/health", "", nil)
	_ = json.Unmarshal(env.Data, &health)
	if status != 200 || health.LoggedIn || health.CredState != "missing" {
		t.Fatalf("health after logout = %+v (status %d)", health, status)
	}
}

func TestDualModulesAndAutoCheckInState(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Kugou.CookieFile = filepath.Join(dir, "cookie.txt")
	cfg.Kugou.StandardCookieFile = filepath.Join(dir, "cookie_standard.txt")
	cfg.Kugou.AdminTokenFile = filepath.Join(dir, "admin_token.txt")
	if err := os.WriteFile(cfg.Kugou.AdminTokenFile, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, &deps.Deps{Cfg: cfg})
	admin := map[string]string{"X-KG-Token": "secret-token"}
	cookie := "userid=778899; token=tok2; mid=m2; dfid=d2; nickname=dual"

	status, env := doJSON(t, mux, http.MethodGet, "/kugou", "", nil)
	if status != 200 || !strings.Contains(string(env.Data), `"edition":"standard"`) {
		t.Fatalf("standard root status=%d env=%+v", status, env)
	}
	status, env = doJSON(t, mux, http.MethodPost, "/kugou/api/credentials", `{"cookie":"`+cookie+`"}`, admin)
	if status != 200 || env.Code != 200 {
		t.Fatalf("standard save status=%d env=%+v", status, env)
	}
	if !strings.Contains(serviceFor(Standard).creds.Cookie(), "song_kugou_edition=standard") {
		t.Fatal("standard cookie missing edition marker")
	}
	if serviceFor(Concept).creds.Cookie() != "" {
		t.Fatal("standard login leaked into concept credential")
	}
	// Cross-edition parameters are rejected without hitting upstream.
	if status, _ := doJSON(t, mux, http.MethodGet, "/kg/api/qr/create?edition=standard", "", admin); status != 400 {
		t.Fatalf("concept qr create standard edition status=%d", status)
	}
	if status, _ := doJSON(t, mux, http.MethodGet, "/kugou/api/qr/create?edition=concept", "", admin); status != 400 {
		t.Fatalf("standard qr create concept edition status=%d", status)
	}

	// Concept module keeps its own credential and auto check-in state.
	status, env = doJSON(t, mux, http.MethodPost, "/kg/api/credentials", `{"cookie":"userid=2333; token=tok3; mid=m3; dfid=d3"}`, admin)
	if status != 200 || env.Code != 200 {
		t.Fatalf("concept save status=%d env=%+v", status, env)
	}
	concept := serviceFor(Concept)
	concept.resetCheckInState()
	day := shanghaiDay()
	userHash := md5HexText("2333")
	st := concept.checkInStatusSnapshot()
	if !st.LoggedIn || !st.Auto || st.Confirmed || st.UserID != "2333" {
		t.Fatalf("initial checkin status = %+v", st)
	}
	concept.markCheckInConfirmed(day, userHash)
	st = concept.checkInStatusSnapshot()
	if !st.Confirmed || !st.Already {
		t.Fatalf("confirmed checkin status = %+v", st)
	}
	res, err := concept.claimConceptBenefit(context.Background())
	if err != nil || !res.Confirmed || !res.Already {
		t.Fatalf("persisted confirmed day should short-circuit: res=%+v err=%v", res, err)
	}
	if backoff := autoCheckInBackoff(1); backoff != 5*time.Minute {
		t.Fatalf("backoff(1) = %v", backoff)
	}
	if backoff := autoCheckInBackoff(9); backoff != 60*time.Minute {
		t.Fatalf("backoff(9) = %v", backoff)
	}
	if _, err := os.Stat(filepath.Join(dir, "checkin_state.json")); err != nil {
		t.Fatalf("checkin state not persisted: %v", err)
	}
}

func TestHTTPValidationErrors(t *testing.T) {
	_, mux := newTestService(t)
	cases := []struct {
		method string
		target string
		body   string
		want   int
	}{
		{http.MethodGet, "/kg/api/search", "", 400},
		{http.MethodPost, "/kg/api/search", "", 405},
		{http.MethodGet, "/kg/api/link", "", 400},
		{http.MethodGet, "/kg/api/lyrics", "", 400},
		{http.MethodGet, "/kg/api/comments", "", 400},
		{http.MethodGet, "/kg/api/comments/replies", "", 400},
		{http.MethodGet, "/kg/api/playlist/songs", "", 400},
		{http.MethodPost, "/kg/api/playlist/create", `{}`, 424}, // no cookie -> 请先登录 (HTTP 424 避免 Cloudflare 吞掉 502 JSON)
		{http.MethodPost, "/kg/api/like", `{}`, 400},
		{http.MethodGet, "/kg/api/playlists", "", 424}, // no cookie -> 请先登录 (HTTP 424 避免 Cloudflare 吞掉 502 JSON)
		{http.MethodPost, "/kg/api/album/collect", `{}`, 400},
		{http.MethodPost, "/kg/api/artist/follow", `{}`, 400},
	}
	for _, tc := range cases {
		status, env := doJSON(t, mux, tc.method, tc.target, tc.body, nil)
		if status != tc.want {
			t.Errorf("%s %s: status=%d want %d (env=%+v)", tc.method, tc.target, status, tc.want, env)
		}
	}
}

func TestQRAdminEndpointsAndImage(t *testing.T) {
	s, mux := newTestService(t)
	admin := map[string]string{"X-KG-Token": "secret-token"}
	// QR endpoints require the admin token because they modify the global credential.
	for _, target := range []string{"/kg/api/qr/create", "/kg/api/qr/check?ticket=x", "/kg/api/qr/image?ticket=x"} {
		if status, _ := doJSON(t, mux, http.MethodGet, target, "", nil); status != 403 {
			t.Fatalf("%s without token: status=%d want 403", target, status)
		}
	}
	if status, _ := doJSON(t, mux, http.MethodGet, "/kg/api/qr/check", "", admin); status != 400 {
		t.Fatalf("qr/check missing ticket: status=%d want 400", status)
	}
	if status, _ := doJSON(t, mux, http.MethodGet, "/kg/api/qr/create?edition=bogus", "", admin); status != 400 {
		t.Fatalf("qr/create bogus edition: status=%d want 400", status)
	}
	if status, _ := doJSON(t, mux, http.MethodGet, "/kg/api/qr/image", "", admin); status != 400 {
		t.Fatalf("qr/image missing ticket: status=%d want 400", status)
	}
	if status, _ := doJSON(t, mux, http.MethodGet, "/kg/api/qr/image?ticket=unknown", "", admin); status != 404 {
		t.Fatalf("qr/image unknown ticket: status=%d want 404", status)
	}
	// A pending ticket with content renders a PNG image.
	s.qr.put("t1", &qrPending{Edition: Concept, Key: "k1", Content: "https://h5.kugou.com/apps/loginQRCode/html/index.html?qrcode=k1", ExpiresAt: time.Now().Add(time.Minute)})
	req := httptest.NewRequest(http.MethodGet, "/kg/api/qr/image?ticket=t1", nil)
	req.Header.Set("X-KG-Token", "secret-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.Bytes()
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || len(body) < 8 || string(body[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("qr image status=%d type=%q bytes=%d", rec.Code, rec.Header().Get("Content-Type"), len(body))
	}
	dataURL, err := s.QRDataURL("t1")
	if err != nil || !strings.HasPrefix(dataURL, "data:image/png;base64,") {
		t.Fatalf("QRDataURL err=%v prefix=%q", err, dataURL[:min(len(dataURL), 32)])
	}
}

func TestQRStoreAndDeviceInit(t *testing.T) {
	store := newQRStore()
	store.put("t1", &qrPending{Edition: Concept, ExpiresAt: time.Now().Add(time.Minute)})
	if p, ok := store.get("t1"); !ok || p.Edition.StoredValue != "concept" {
		t.Fatalf("qr store get = %+v %v", p, ok)
	}
	store.remove("t1")
	if _, ok := store.get("t1"); ok {
		t.Fatal("qr store entry should be removed")
	}
	dev := initKugouDevice()
	if dev["KUGOU_API_MID"] == "" || dev["KUGOU_API_GUID"] == "" || dev["KUGOU_API_MAC"] == "" || dev["KUGOU_API_DEV"] == "" {
		t.Fatalf("initKugouDevice = %+v", dev)
	}
}

// Ensure the context import is exercised even if real network tests are skipped.
var _ = context.Background

// Sanity check that rsa encryption with an ephemeral key round-trips (guards the
// PKCS#1 helper independent of Kugou's modulus).
func TestRSAPKCS1RoundTrip(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	msg := []byte(`{"clienttime":1700000000,"token":"abc"}`)
	cipher, err := rsaEncryptPKCS1(msg, &key.PublicKey)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	plain, err := rsa.DecryptPKCS1v15(nil, key, cipher)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if !bytes.Equal(plain, msg) {
		t.Fatalf("roundtrip = %q", plain)
	}
}

// TestLiveKugouSmoke hits the real Kugou endpoints. It is skipped unless
// KG_LIVE=1 is set (CI runs offline).
func TestLiveKugouSmoke(t *testing.T) {
	if os.Getenv("KG_LIVE") != "1" {
		t.Skip("set KG_LIVE=1 to run live Kugou smoke test")
	}
	s, _ := newTestService(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	search, err := s.searchKugouSongs(ctx, "晴天", 0, 5, "")
	if err != nil {
		t.Fatalf("live search: %v", err)
	}
	if len(search.Items) == 0 {
		t.Fatal("live search returned no items")
	}
	first := search.Items[0]
	t.Logf("search[0]: id=%s title=%s artist=%s hash=%s", first.ID, first.Title, first.Artist, first.RemoteID)

	if lyrics := s.fetchKugouLyrics(ctx, &first); lyrics == nil {
		t.Log("live lyrics: none returned")
	} else {
		t.Logf("live lyrics: lrcLen=%d wordTimed=%v translation=%v", len(lyrics.OriginalLrc), lyrics.WordTimedLyrics != "", lyrics.TranslationLrc != "")
	}

	var track *Track
	var lastErr error
	for _, item := range search.Items {
		tr, err := s.resolveKugou(ctx, item, QualityStandard, "", false)
		if err != nil {
			t.Logf("live link skip %s: %v", item.Title, err)
			lastErr = err
			continue
		}
		track = tr
		t.Logf("live link: track=%s endpoint=%s quality=%s bitrate=%d trial=%v urlHost=%s", item.Title, tr.Endpoint, tr.ResolvedQuality, tr.Bitrate, tr.IsTrial, hostOf(tr.URL))
		break
	}
	if track == nil {
		t.Fatalf("live link: no playable item among %d (last err: %v)", len(search.Items), lastErr)
	}
	if strings.TrimSpace(track.URL) == "" {
		t.Fatal("live link returned empty url")
	}

	artists, err := s.searchArtists(ctx, "周杰伦", 0, 5)
	if err != nil {
		t.Fatalf("live artist search: %v", err)
	}
	if len(artists.Items) > 0 {
		t.Logf("live artist[0]: id=%s name=%s", artists.Items[0].ID, artists.Items[0].Name)
		detail, err := s.getArtist(ctx, artists.Items[0].ID)
		if err != nil {
			t.Errorf("live getArtist: %v", err)
		} else {
			t.Logf("live artist detail: %s introLen=%d", detail.Artist.Name, len([]rune(detail.Intro)))
		}
	} else {
		t.Error("live artist search returned no items")
	}

	playlists, err := s.searchPlaylists(ctx, "周杰伦", 0, 3)
	if err != nil {
		t.Fatalf("live playlist search: %v", err)
	}
	t.Logf("live playlists: %d", len(playlists.Items))
}

func hostOf(raw string) string {
	idx := strings.Index(raw, "://")
	if idx < 0 {
		return ""
	}
	rest := raw[idx+3:]
	if slash := strings.Index(rest, "/"); slash >= 0 {
		return rest[:slash]
	}
	return rest
}
