package qq

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSingerSearchMapsProfileAndClampsNum(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			Req0 struct {
				Module string `json:"module"`
				Method string `json:"method"`
				Param  struct {
					Page  int    `json:"Page"`
					Num   int    `json:"Num"`
					Query string `json:"Query"`
				} `json:"param"`
			} `json:"req_0"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		if env.Req0.Module != "music.musichallSinger.SingerList" || env.Req0.Method != "GetSingerList" {
			t.Errorf("module/method = %s/%s", env.Req0.Module, env.Req0.Method)
		}
		if env.Req0.Param.Query != "周杰伦" || env.Req0.Param.Num != 200 || env.Req0.Param.Page != 0 {
			t.Errorf("param = %+v", env.Req0.Param)
		}
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{"hotlist":[
			{"singer_id":4558,"singer_mid":"0025NhlN2yWrP4","singer_name":"周杰伦","other_name":"Jay Chou",
			 "spell":"zhoujielun","concernNum":51152194,"area_id":0},
			{"singer_id":4286,"singer_mid":"001BLpXF2DyJe2","singer_name":"林俊杰","concernNum":26034042},
			{"singer_id":5062,"singer_mid":"002J4UUk29y8BY","singer_name":"薛之谦","concernNum":25855395}
		]}}}`))
	})

	rec := httptest.NewRecorder()
	s.handleSingerSearch(rec, httptest.NewRequest(http.MethodGet, "/qq/api/singer/search?q=%E5%91%A8%E6%9D%B0%E4%BC%A6&num=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out singerSearchResult
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Singers) != 2 || out.Total != 2 || !out.HasMore {
		t.Fatalf("out = %+v", out)
	}
	if out.Singers[0].Name != "周杰伦" || out.Singers[0].ConcernNum != 51152194 {
		t.Fatalf("first = %+v", out.Singers[0])
	}
	if out.Singers[0].PicURL != "https://y.qq.com/music/photo_new/T001R300x300M0000025NhlN2yWrP4.jpg" {
		t.Fatalf("pic = %q", out.Singers[0].PicURL)
	}
}

func TestSingerSearchSlicesPageLocally(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{"hotlist":[
			{"singer_id":4558,"singer_mid":"0025NhlN2yWrP4","singer_name":"周杰伦"},
			{"singer_id":4286,"singer_mid":"001BLpXF2DyJe2","singer_name":"林俊杰"},
			{"singer_id":5062,"singer_mid":"002J4UUk29y8BY","singer_name":"薛之谦"}
		]}}}`))
	})
	rec := httptest.NewRecorder()
	s.handleSingerSearch(rec, httptest.NewRequest(http.MethodGet, "/qq/api/singer/search?q=x&page=1&num=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out singerSearchResult
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Singers) != 1 || out.Singers[0].Name != "林俊杰" || !out.HasMore {
		t.Fatalf("out = %+v", out)
	}
}

func TestSingerAlbumsMapsCover(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			Req0 struct {
				Module string `json:"module"`
				Method string `json:"method"`
				Param  struct {
					SingerMid string `json:"singerMid"`
					Order     int    `json:"order"`
				} `json:"param"`
			} `json:"req_0"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		if env.Req0.Module != "music.musichallAlbum.AlbumListServer" || env.Req0.Param.SingerMid != "0025NhlN2yWrP4" || env.Req0.Param.Order != 1 {
			t.Errorf("req = %+v", env.Req0)
		}
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{"total":43,"albumList":[
			{"albumID":1458791,"albumMid":"003RMaRI1iFoYd","albumName":"周杰伦的床边故事","publishDate":"2016-06-24"}
		]}}}`))
	})

	rec := httptest.NewRecorder()
	s.handleSingerAlbums(rec, httptest.NewRequest(http.MethodGet, "/qq/api/singer/albums?mid=0025NhlN2yWrP4&num=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out singerAlbumResult
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 43 || len(out.Albums) != 1 || out.Albums[0].AlbumName != "周杰伦的床边故事" {
		t.Fatalf("out = %+v", out)
	}
	if out.Albums[0].PicURL != "https://y.qq.com/music/photo_new/T002R300x300M000003RMaRI1iFoYd.jpg" {
		t.Fatalf("cover = %q", out.Albums[0].PicURL)
	}
}

func TestSingerSongsMapsPlayableSong(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			Req0 struct {
				Module string `json:"module"`
				Method string `json:"method"`
			} `json:"req_0"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		if env.Req0.Module != "music.musichallSong.SongListInter" || env.Req0.Method != "GetSingerSongList" {
			t.Errorf("module/method = %s/%s", env.Req0.Module, env.Req0.Method)
		}
		_, _ = w.Write([]byte(`{"code":0,"req_0":{"code":0,"data":{"totalNum":1012,"songList":[
			{"songInfo":{"id":649556373,"mid":"003FdJZH1wljMU","name":"西西里","interval":229,
			 "album":{"mid":"0041WVfh2vtlJE","name":"太阳之子"},
			 "file":{"size_128mp3":3665466,"size_320mp3":9163812,"size_flac":48561998},
			 "mv":{"vid":"t0032kwa29w"}}}
		]}}}`))
	})

	rec := httptest.NewRecorder()
	s.handleSingerSongs(rec, httptest.NewRequest(http.MethodGet, "/qq/api/singer/songs?mid=0025NhlN2yWrP4&num=1&name=%E5%91%A8%E6%9D%B0%E4%BC%A6", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out singerSongResult
	if err := json.Unmarshal(decodeOK(t, rec.Body.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1012 || len(out.Songs) != 1 {
		t.Fatalf("out = %+v", out)
	}
	song := out.Songs[0]
	if song.ID != "003FdJZH1wljMU" || song.Name != "西西里" || song.Artist != "周杰伦" {
		t.Fatalf("song = %+v", song)
	}
	if song.Album != "太阳之子" || song.AlbumID != "0041WVfh2vtlJE" || song.Duration != 229 {
		t.Fatalf("album/duration = %+v", song.Song)
	}
	if song.Size != 48561998 || !song.HasMV || !strings.Contains(strings.Join(song.Qualities, ","), "flac") {
		t.Fatalf("size/mv/qualities = %+v", song)
	}
	if !strings.Contains(rec.Body.String(), `"song_id":"649556373"`) {
		t.Fatalf("extra.song_id missing: %s", rec.Body.String())
	}
}

func TestSingerAvatarNormalizesSize(t *testing.T) {
	s, _ := newDiscoverServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("avatar should not call upstream")
	})
	rec := httptest.NewRecorder()
	s.handleSingerAvatar(rec, httptest.NewRequest(http.MethodGet, "/qq/api/singer/avatar?mid=0025NhlN2yWrP4&size=420", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"size":500`) || !strings.Contains(body, "T001R500x500M0000025NhlN2yWrP4.jpg") {
		t.Fatalf("body = %s", body)
	}
}
