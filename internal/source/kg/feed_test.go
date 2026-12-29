package kg

import "testing"

func TestKugouFeedRawSongCandidate(t *testing.T) {
	// discover 流：只有 hash_128、mixsongid 与 ori_album_id
	disc := kgFeedRawSong{
		SongName:   "发现流之歌",
		AuthorName: "歌手甲",
		AlbumName:  "专辑一",
		AlbumCover: "http://imge.kugou.com/stdmusic/{size}/cover.jpg",
		Hash128:    "abcdef0123456789abcdef0123456789",
		MixSongID:  "965636767",
		OriAlbumID: "208456461",
		TimeLength: 199000,
		Privilege:  0,
	}
	c, ok := disc.candidate()
	if !ok {
		t.Fatalf("discover song should be accepted")
	}
	if c.Hash != "ABCDEF0123456789ABCDEF0123456789" {
		t.Fatalf("hash = %q, want uppercase hash_128", c.Hash)
	}
	if c.AlbumAudio != "965636767" || c.AlbumID != "208456461" {
		t.Fatalf("ids = %q/%q", c.AlbumAudio, c.AlbumID)
	}
	if c.Cover != "https://imge.kugou.com/stdmusic/1500/cover.jpg" {
		t.Fatalf("cover = %q", c.Cover)
	}
	if c.DurationMS != 199000 || c.Artist != "歌手甲" || c.Title != "发现流之歌" {
		t.Fatalf("unexpected candidate: %+v", c)
	}

	// style 流：hash + album_cover + album_audio_id + timelength_128，时长秒级要换算
	style := kgFeedRawSong{
		SongName:      "风格流之歌",
		AuthorName:    "歌手乙",
		AlbumName:     "专辑二",
		AlbumCover:    "http://imge.kugou.com/x/{size}.jpg",
		Hash:          "11111111111111111111111111111111",
		AlbumAudioID:  "777",
		AlbumID:       "888",
		TimeLength128: 65000,
		Privilege:     8,
	}
	c2, ok := style.candidate()
	if !ok {
		t.Fatalf("privilege=8 should be playable")
	}
	if c2.AlbumAudio != "777" || c2.AlbumID != "888" || c2.DurationMS != 65000 {
		t.Fatalf("style candidate wrong: %+v", c2)
	}

	// VIP（privilege&2 != 0）直接跳过
	vip := kgFeedRawSong{SongName: "vip", Hash128: "AABB", Privilege: 10}
	if _, ok := vip.candidate(); ok {
		t.Fatalf("privilege=10 must be skipped")
	}

	// 没有 hash / 没有歌名都视为脏数据
	if _, ok := (kgFeedRawSong{SongName: "无hash"}).candidate(); ok {
		t.Fatalf("empty hash must be skipped")
	}
	if _, ok := (kgFeedRawSong{Hash128: "AABB"}).candidate(); ok {
		t.Fatalf("empty title must be skipped")
	}
}

func TestKugouFeedSongFromCandidateEncodesPlatformData(t *testing.T) {
	song := kgFeedSongFromCandidate(kgFeedCandidate{
		Hash:       "AABBCC",
		Title:      "标题",
		Artist:     "歌手",
		Album:      "专辑",
		Cover:      "http://imge.kugou.com/c.jpg",
		DurationMS: 180000,
		AlbumAudio: "123",
		AlbumID:    "456",
	})
	if song.Source != "kugou" || song.RemoteID != "AABBCC" || song.Title != "标题" {
		t.Fatalf("song = %+v", song)
	}
	if song.PlatformData["hash"] != "AABBCC" || song.PlatformData["album_audio_id"] != "123" || song.PlatformData["album_id"] != "456" {
		t.Fatalf("platformData = %v", song.PlatformData)
	}
	if song.DurationMs != 180000 || song.ArtworkURL != "http://imge.kugou.com/c.jpg" {
		t.Fatalf("song fields = %+v", song)
	}
}

func TestKugouFeedBaseParamsAnonymous(t *testing.T) {
	params, err := kgFeedBaseParams("")
	if err != nil {
		t.Fatalf("anonymous params should not fail: %v", err)
	}
	if params["appid"] != "1005" || params["clientver"] != "22000" {
		t.Fatalf("appid/clientver wrong: %v", params)
	}
	if params["userid"] != "0" {
		t.Fatalf("anonymous userid = %q, want 0", params["userid"])
	}
	if _, hasToken := params["token"]; hasToken {
		t.Fatalf("anonymous request must not carry token")
	}
	for _, k := range []string{"mid", "dfid", "uuid", "clienttime"} {
		if params[k] == "" {
			t.Fatalf("missing %s in %v", k, params)
		}
	}
}
