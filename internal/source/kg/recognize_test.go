package kg

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ammusic/internal/config"
	"ammusic/internal/deps"
)

func TestRecognizeSignatureVectors(t *testing.T) {
	params := map[string]string{
		"appid":             "1005",
		"area_code":         "1",
		"clienttime":        "1700000000",
		"clientver":         "22000",
		"dfid":              "dfid01",
		"fpid":              "0",
		"include_unpublish": "1",
		"mid":               "mid01",
		"userid":            "1001",
		"uuid":              "uuid01",
	}
	parseSig := func(q string) string {
		u, err := url.ParseQuery(q)
		if err != nil {
			t.Fatalf("parse query: %v", err)
		}
		return u.Get("signature")
	}
	body := []byte{0, 1, 2, 3, 4, 5, 6, 7}
	if got := parseSig(recognizeSignQuery(params, body)); got != "a0fb59373987f28faf177a68f6c2fb83" {
		t.Fatalf("signature with body = %s, want a0fb59373987f28faf177a68f6c2fb83", got)
	}
	if got := parseSig(recognizeSignQuery(params, nil)); got != "9b4c60d23559d2630e7c395fabd3e420" {
		t.Fatalf("signature without body = %s, want 9b4c60d23559d2630e7c395fabd3e420", got)
	}
}

func makeTestWAV(pcm []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+len(pcm)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16000))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(32000))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pcm)))
	buf.Write(pcm)
	return buf.Bytes()
}

func TestParseRecognizeTolerantFields(t *testing.T) {
	raw := []byte(`{"status":1,"error_code":0,"data":[{"songname":"A","album":{"albumid":"1","albumname":"X","img":"http://i"},"authors":{"author_id":"9","author_name":"B"},"hit":"7"}]}`)
	var env fingerprintEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	res, err := parseRecognizeEnvelope(&env)
	if err != nil {
		t.Fatalf("parseRecognizeEnvelope: %v", err)
	}
	if len(res.Songs) != 1 {
		t.Fatalf("songs = %d, want 1", len(res.Songs))
	}
	s := res.Songs[0]
	if len(s.Album) != 1 || s.Album[0].AlbumName != "X" || len(s.Authors) != 1 || s.Authors[0].AuthorName != "B" || int(s.Hit) != 7 {
		t.Fatalf("unexpected song: %+v", s)
	}
	// Empty data / {} must yield zero songs without error.
	for _, data := range []string{"", "{}", "[]"} {
		e := &fingerprintEnvelope{Status: 1, Data: []byte(data)}
		r, err := parseRecognizeEnvelope(e)
		if err != nil || len(r.Songs) != 0 {
			t.Fatalf("data %q -> %+v, %v", data, r, err)
		}
	}
}

func TestStripWAV(t *testing.T) {
	pcm := make([]byte, 6400)
	for i := range pcm {
		pcm[i] = byte(i % 251)
	}
	out, err := stripWAV(makeTestWAV(pcm))
	if err != nil {
		t.Fatalf("stripWAV: %v", err)
	}
	if !bytes.Equal(out, pcm) {
		t.Fatalf("stripWAV payload mismatch: got %d bytes want %d", len(out), len(pcm))
	}
	plain := []byte("not a wav")
	out, err = stripWAV(plain)
	if err != nil || !bytes.Equal(out, plain) {
		t.Fatalf("stripWAV non-wav = %q, %v", out, err)
	}
}

func newRecognizeTestService(t *testing.T, cookie string) *service {
	t.Helper()
	dir := t.TempDir()
	cookieFile := filepath.Join(dir, "cookie_standard.txt")
	if err := os.WriteFile(cookieFile, []byte(cookie), 0o600); err != nil {
		t.Fatalf("write cookie: %v", err)
	}
	cfg := config.Default()
	cfg.Kugou.StandardCookieFile = cookieFile
	cfg.Kugou.AdminTokenFile = filepath.Join(dir, "admin_token.txt")
	return newServiceWith(&deps.Deps{Cfg: cfg}, Standard, cookieFile, cfg.Kugou.AdminTokenFile, "/kugou")
}

// TestRecognizeHandlerEndToEnd drives the HTTP handler against a local fake
// fingerprint gateway to verify routing, envelope, WAV stripping and signing.
func TestRecognizeHandlerEndToEnd(t *testing.T) {
	oldGateway, oldFP, oldLink := recognizeGatewayBase, recognizeFingerprintBase, recognizeLinkEndpoint
	defer func() {
		recognizeGatewayBase, recognizeFingerprintBase, recognizeLinkEndpoint = oldGateway, oldFP, oldLink
	}()

	pcm := bytes.Repeat([]byte{0x01, 0x02}, 3200) // 6400 bytes 16k s16le mono
	var gotPath, gotSig string
	var gotBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		gotSig = r.URL.Query().Get("signature")
		if r.URL.Path == "/v1/music_trackid_mulit" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":[{"songname":"传奇","singername":"Myrthos","songid":722523194,"mixsongid":"994279866","hash_128":"ABC","hit":"203"}]}`))
			return
		}
		if r.URL.Path == "/v1/history/version" {
			_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"song_count":32,"version":32}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	recognizeGatewayBase = upstream.URL

	s := newRecognizeTestService(t, "userid=2175596510; token=test-token; kg_mid=mid-x; kg_dfid=dfid-y; song_kugou_edition=standard")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou", s.handle)
	mux.HandleFunc("/kugou/", s.handle)

	req := httptest.NewRequest(http.MethodPost, "/kugou/api/recognize/v1", bytes.NewReader(makeTestWAV(pcm)))
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Version string          `json:"version"`
			Hit     bool            `json:"hit"`
			Songs   []recognizeSong `json:"songs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 0 || !env.Data.Hit || len(env.Data.Songs) != 1 {
		t.Fatalf("unexpected envelope: %s", rec.Body.String())
	}
	song := env.Data.Songs[0]
	if song.SongName != "传奇" || string(song.SongID) != "722523194" || int(song.Hit) != 203 {
		t.Fatalf("unexpected song: %+v", song)
	}
	if gotPath != "/v1/music_trackid_mulit" {
		t.Fatalf("upstream path = %q", gotPath)
	}
	if !bytes.Equal(gotBody, pcm) {
		t.Fatalf("upstream body should be stripped PCM (%d bytes), got %d", len(pcm), len(gotBody))
	}
	if gotSig == "" {
		t.Fatal("missing signature on upstream request")
	}

	// history/version route
	req = httptest.NewRequest(http.MethodGet, "/kugou/api/history/version", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"version":32`) {
		t.Fatalf("history version: %d %s", rec.Code, rec.Body.String())
	}

	// route root advertises the endpoints
	req = httptest.NewRequest(http.MethodGet, "/kugou", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "/api/recognize/v2") {
		t.Fatalf("root endpoints missing recognize: %s", rec.Body.String())
	}
}

// TestRecognizeLive hits the real Kugou fingerprint service. It only runs when
// KG_LIVE_COOKIE_FILE points at a logged-in Kugou cookie file and
// KG_LIVE_SAMPLE points at a 16k mono s16le PCM sample.
func TestRecognizeLive(t *testing.T) {
	cookieFile := strings.TrimSpace(os.Getenv("KG_LIVE_COOKIE_FILE"))
	sample := strings.TrimSpace(os.Getenv("KG_LIVE_SAMPLE"))
	if cookieFile == "" || sample == "" {
		t.Skip("KG_LIVE_COOKIE_FILE / KG_LIVE_SAMPLE not set")
	}
	pcm, err := os.ReadFile(sample)
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	cfg := config.Default()
	cfg.Kugou.StandardCookieFile = cookieFile
	cfg.Kugou.AdminTokenFile = filepath.Join(filepath.Dir(cookieFile), "admin_token.txt")
	s := newServiceWith(&deps.Deps{Cfg: cfg}, Standard, cookieFile, cfg.Kugou.AdminTokenFile, "/kugou")
	cookie := s.creds.Cookie()
	res, err := s.recognizePCM(t.Context(), cookie, pcm, "v1")
	if err != nil {
		t.Fatalf("recognizePCM: %v", err)
	}
	if len(res.Songs) == 0 {
		t.Fatalf("recognize returned no songs: %+v", res)
	}
	t.Logf("live recognize hit: %s - %s (hit=%d)", res.Songs[0].SongName, res.Songs[0].SingerName, res.Songs[0].Hit)
	if s.ffmpegPath = strings.TrimSpace(os.Getenv("KG_LIVE_FFMPEG")); s.ffmpegPath != "" {
		if mp3Path := strings.TrimSpace(os.Getenv("KG_LIVE_MP3")); mp3Path != "" {
			mp3, rerr := os.ReadFile(mp3Path)
			if rerr != nil {
				t.Fatalf("read mp3: %v", rerr)
			}
			decoded, derr := s.recognizeDecodeAudio(t.Context(), mp3, 0)
			if derr != nil {
				t.Fatalf("decode mp3: %v", derr)
			}
			mres, merr := s.recognizePCM(t.Context(), cookie, decoded, "v1")
			if merr != nil {
				t.Fatalf("recognize mp3: %v", merr)
			}
			t.Logf("live mp3 recognize: %d songs, first=%v", len(mres.Songs), mres.Songs[0].SongName)
		}
	}
	v, err := s.recognizeHistoryVersion(t.Context(), cookie)
	if err != nil {
		t.Fatalf("history version: %v", err)
	}
	t.Logf("history version: %+v", v)
}
