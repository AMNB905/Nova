package qq

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

// newDiscoverServer 起一个假的 musicu 网关，并把 cookie 里塞好 uin/qm_keyst。
func newDiscoverServer(t *testing.T, handler http.HandlerFunc) (*server, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Setenv("QQ_DISCOVER_ENDPOINT", srv.URL+"/cgi-bin/musicu.fcg")

	kv := cache.NewMemory()
	t.Cleanup(func() { _ = kv.Close() })
	cs := cookie.New(kv, t.TempDir())
	if _, err := cs.SaveDetailed(context.Background(), cookie.QQ, "uin=o3131472140; qm_keyst=test-keyst"); err != nil {
		t.Fatal(err)
	}
	return &server{d: &deps.Deps{KV: kv, Cookies: cs, Up: upstream.New(config.Default().Upstream)}}, srv
}

func decodeOK(t *testing.T, body []byte) json.RawMessage {
	t.Helper()
	var env struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode envelope: %v body=%s", err, body)
	}
	if env.Code != 0 {
		t.Fatalf("code = %d body=%s", env.Code, body)
	}
	return env.Data
}

func TestRecommendMapsTracksAndComm(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if got := r.Header.Get("Cookie"); !strings.Contains(got, "qm_keyst=test-keyst") {
			t.Errorf("cookie header = %q", got)
		}
		var env struct {
			Comm struct {
				Uin    string `json:"uin"`
				Authst string `json:"authst"`
				CT     int    `json:"ct"`
			} `json:"comm"`
			Req0 struct {
				Module string `json:"module"`
				Method string `json:"method"`
				Param  struct {
					Page    int `json:"Page"`
					NeedNum int `json:"NeedNum"`
				} `json:"param"`
			} `json:"req_0"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if env.Comm.Uin != "3131472140" || env.Comm.Authst != "test-keyst" || env.Comm.CT != 24 {
			t.Errorf("comm = %+v", env.Comm)
		}
		if env.Req0.Module != moduleQQRecommendEntrance || env.Req0.Method != methodQQRecommendAppend {
			t.Errorf("module/method = %s/%s", env.Req0.Module, env.Req0.Method)
		}
		if env.Req0.Param.Page != 1 || env.Req0.Param.NeedNum != 5 {
			t.Errorf("param = %+v", env.Req0.Param)
		}
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{"HasMore":true,"TimeStamp":1797060008,"VecSongs":[
			{"Track":{"id":214920523,"mid":"002eDlpu4U223F","name":"溯","singer":[{"name":"CORSAK"},{"name":"马吟吟"}],
			 "album":{"mid":"002yOiJ347ly2o","name":"溯"},"interval":192,
			 "file":{"size_320mp3":7680000,"size_flac":23859965}}}
		]}}}`))
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/qq/api/recommend?page=1&num=5", nil)
	s.handleRecommend(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out recommendOut
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Songs) != 1 || !out.HasMore {
		t.Fatalf("out = %+v", out)
	}
	song := out.Songs[0]
	if song.ID != "002eDlpu4U223F" || song.Name != "溯" || song.Artist != "CORSAK、马吟吟" {
		t.Fatalf("song = %+v", song)
	}
	if song.Cover != "https://y.gtimg.cn/music/photo_new/T002R1500x1500M000002yOiJ347ly2o.jpg" {
		t.Fatalf("cover = %q", song.Cover)
	}
	if !strings.Contains(rec.Body.String(), `"song_id":"214920523"`) {
		t.Fatalf("extra.song_id missing: %s", rec.Body.String())
	}
	if song.Duration != 192 || song.Size != 23859965 {
		t.Fatalf("duration/size = %d/%d", song.Duration, song.Size)
	}
}

func TestSimilarRejectsSongMid(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not call upstream for a songmid")
	})
	rec := httptest.NewRecorder()
	s.handleSimilarQQ(rec, httptest.NewRequest(http.MethodGet, "/qq/api/similar?mid=0039MnYb0qxYhV", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSimilarMapsVecSong(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			Req0 struct {
				Param struct {
					SongID int64 `json:"songid"`
				} `json:"param"`
			} `json:"req_0"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		if env.Req0.Param.SongID != 97773 {
			t.Errorf("songid = %d", env.Req0.Param.SongID)
		}
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{"vecSong":[
			{"track":{"id":97745,"mid":"0020qX4u2JJRxK","name":"开不了口","singer":[{"name":"周杰伦"}],
			 "album":{"mid":"000I5jJB3blWeN","name":"范特西"},"interval":284,
			 "file":{"size_320mp3":11360000}}}
		]}}}`))
	})
	rec := httptest.NewRecorder()
	s.handleSimilarQQ(rec, httptest.NewRequest(http.MethodGet, "/qq/api/similar?songid=97773", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var songs []Song
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &songs); err != nil {
		t.Fatal(err)
	}
	if len(songs) != 1 || songs[0].ID != "0020qX4u2JJRxK" || songs[0].Artist != "周杰伦" {
		t.Fatalf("songs = %+v", songs)
	}
	if songs[0].Bitrate != 320 {
		t.Fatalf("320k track bitrate = %d", songs[0].Bitrate)
	}
}

func TestWikiParsesDetailAndFallsBackToPageURL(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{
			"basic":{"name":"晴天","desc":"校园怀旧","wikiurl":"","jumpURL":"","album":{"mid":"000MkMni19ClKG","name":"叶惠美"}},
			"singerList":[{"name":"周杰伦"}],
			"songAuthor":{"wordAuthor":{"name":"周杰伦"},"musicAuthor":{"name":"周杰伦"}}
		}}}`))
	})
	rec := httptest.NewRecorder()
	s.handleWiki(rec, httptest.NewRequest(http.MethodGet, "/qq/api/wiki?mid=0039MnYb0qxYhV", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out wikiSongOut
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if out.Name != "晴天" || out.Album != "叶惠美" || len(out.Singers) != 1 {
		t.Fatalf("wiki = %+v", out)
	}
	if !strings.Contains(out.PageURL, "songmid=0039MnYb0qxYhV") {
		t.Fatalf("page url = %q", out.PageURL)
	}
	if out.Authors["word"] != "周杰伦" {
		t.Fatalf("authors = %+v", out.Authors)
	}
}
