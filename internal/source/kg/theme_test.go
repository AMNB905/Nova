package kg

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestThemeTagWhitelist(t *testing.T) {
	for _, tag := range []string{"S14", "s18", " M5 ", "C8"} {
		if !isKugouThemeTag(tag) {
			t.Fatalf("expected tag %q to be allowed", tag)
		}
	}
	for _, tag := range []string{"", "X1", "S99", "S14;drop"} {
		if isKugouThemeTag(tag) {
			t.Fatalf("expected tag %q to be rejected", tag)
		}
	}
}

func TestThemeRouteValidation(t *testing.T) {
	s := newRecognizeTestService(t, "userid=1; token=t; kg_mid=m; kg_dfid=d; uuid=u; song_kugou_edition=standard")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou/", s.handle)

	if rec := doRaw(mux, http.MethodPost, "/kugou/api/theme?tag=S14"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
	if rec := doRaw(mux, http.MethodGet, "/kugou/api/theme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing tag status = %d, want 400", rec.Code)
	}
	if rec := doRaw(mux, http.MethodGet, "/kugou/api/theme?tag=BAD"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid tag status = %d, want 400", rec.Code)
	}
}

func TestThemeHandlerEndToEnd(t *testing.T) {
	oldGateway, oldTracker := kgFeedGatewayBase, kgTrackerCdnBase
	defer func() { kgFeedGatewayBase, kgTrackerCdnBase = oldGateway, oldTracker }()

	const freeHash = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	const vipHash = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	var (
		styleMu   sync.Mutex
		styleTags = map[string]struct{}{}
	)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "everyday_style_recommend") {
			styleMu.Lock()
			styleTags[r.URL.Query().Get("tagids")] = struct{}{}
			styleMu.Unlock()
			_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"song_list":[` +
				`{"hash":"` + freeHash + `","songname":"免费主题曲","author_name":"歌手A","album_name":"专辑","timelength":180000,"privilege":0,"album_audio_id":"1001","album_id":"2001"},` +
				`{"hash":"` + vipHash + `","songname":"VIP主题曲","author_name":"歌手B","privilege":2,"album_audio_id":"1002","album_id":"2002"}` +
				`]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":1,"error_code":0,"data":{"song_info_list":[]}}`))
	}))
	defer gateway.Close()
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("hash") == freeHash {
			_, _ = w.Write([]byte(`{"status":1,"url":["http://cdn.example/free.mp3"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":2}`))
	}))
	defer tracker.Close()
	kgFeedGatewayBase, kgTrackerCdnBase = gateway.URL, tracker.URL

	s := newRecognizeTestService(t, "userid=1; token=t; kg_mid=m; kg_dfid=d; uuid=u; song_kugou_edition=standard")
	mux := http.NewServeMux()
	mux.HandleFunc("/kugou/", s.handle)
	rec := doRaw(mux, http.MethodGet, "/kugou/api/theme?tag=S14&n=8")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	styleMu.Lock()
	_, askedRequestedTag := styleTags["S14"]
	styleMu.Unlock()
	if !askedRequestedTag {
		t.Fatalf("style tags = %v, want requested S14 among them", styleTags)
	}
	var body struct {
		Data struct {
			Tracks []struct {
				Title   string `json:"title"`
				Source  string `json:"source"`
				Remote  string `json:"remoteId"`
				HasMore bool   `json:"hasMore"`
			} `json:"tracks"`
			NextSession int  `json:"next_session"`
			HasMore     bool `json:"has_more"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Data.Tracks) != 1 || body.Data.Tracks[0].Title != "免费主题曲" || body.Data.Tracks[0].Remote != freeHash {
		t.Fatalf("tracks = %+v, want only free theme track", body.Data.Tracks)
	}
	if body.Data.NextSession < 2 {
		t.Fatalf("next_session = %d, want >= 2", body.Data.NextSession)
	}
}

func doRaw(mux *http.ServeMux, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}
