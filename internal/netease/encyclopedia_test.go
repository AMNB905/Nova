package netease

import "testing"

func TestParseEncyclopediaPage(t *testing.T) {
	body := []byte(`{
		"code": 200,
		"data": {"blocks": [
			{"code": "SONG_PLAY_ABOUT_SONG_BASIC", "creatives": [
				{"creativeType": "songTag", "resources": [
					{"resourceType": "melody_style", "uiElement": {"mainTitle": {"title": "流行-华语流行"}}}
				]},
				{"creativeType": "songBizTag", "resources": [
					{"uiElement": {"mainTitle": {"title": "思念"}}},
					{"uiElement": {"mainTitle": {"title": "浪漫"}}}
				]},
				{"creativeType": "language", "uiElement": {"textLinks": [{"text": "国语"}]}},
				{"creativeType": "bpm", "uiElement": {"textLinks": [{"text": "69"}]}},
				{"creativeType": "songAward", "resources": [
					{"uiElement": {"mainTitle": {"title": "第15届金曲奖"}, "subTitles": [{"title": "最佳作词人"}]}}
				]},
				{"creativeType": "entertainment", "resources": [
					{"uiElement": {"mainTitle": {"title": "电影《不能说的秘密》"}}}
				]}
			]},
			{"code": "SONG_PLAY_ABOUT_SIMILAR_SONG", "creatives": [
				{"resources": [
					{"resourceType": "SONG", "resourceId": "5257138", "valid": true,
					 "uiElement": {"mainTitle": {"title": "屋顶"}, "subTitles": [{"title": "周杰伦/温岚"}],
					 "images": [{"imageUrl": "http://p1.music.126.net/a.jpg"}]}},
					{"resourceType": "SONG", "resourceId": "5257138", "valid": true,
					 "uiElement": {"mainTitle": {"title": "重复"}}},
					{"resourceType": "SONG", "resourceId": "999", "valid": false,
					 "uiElement": {"mainTitle": {"title": "下架"}}}
				]}
			]},
			{"code": "SONG_PLAY_ABOUT_RELATED_PLAYLIST", "creatives": [
				{"resources": [
					{"resourceType": "PLAYLIST", "resourceId": "826830760", "valid": true,
					 "resourceExt": {"playCount": 31292},
					 "uiElement": {"mainTitle": {"title": "自己喜欢的音乐"}, "images": [{"imageUrl": "http://p1.music.126.net/b.jpg"}]}}
				]}
			]}
		]}
	}`)
	enc, err := parseEncyclopediaPage(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(enc.Genres) != 2 || enc.Genres[0] != "流行" || enc.Genres[1] != "华语流行" {
		t.Fatalf("genres = %#v", enc.Genres)
	}
	if len(enc.Tags) != 2 || enc.Tags[1] != "浪漫" {
		t.Fatalf("tags = %#v", enc.Tags)
	}
	if enc.Language != "国语" || enc.BPM != 69 {
		t.Fatalf("language/bpm = %q/%d", enc.Language, enc.BPM)
	}
	if len(enc.Awards) != 1 || enc.Awards[0].Detail != "最佳作词人" {
		t.Fatalf("awards = %#v", enc.Awards)
	}
	if len(enc.Appearances) != 1 || enc.Appearances[0] != "电影《不能说的秘密》" {
		t.Fatalf("appearances = %#v", enc.Appearances)
	}
	if len(enc.SimilarSongs) != 1 || enc.SimilarSongs[0].Cover != "https://p1.music.126.net/a.jpg" {
		t.Fatalf("similar = %#v", enc.SimilarSongs)
	}
	if len(enc.RelatedPlaylists) != 1 || enc.RelatedPlaylists[0].PlayCount != 31292 {
		t.Fatalf("playlists = %#v", enc.RelatedPlaylists)
	}
}

func TestParseEncyclopediaCredits(t *testing.T) {
	body := []byte(`{"code":200,"data":{"songCreatorsRoleVos":[
		{"roleName":"作词","creatorMetaVOS":[{"artistName":"方文山"},{"artistName":"方文山"}]},
		{"roleName":"作曲","creatorMetaVOS":[{"artistName":"周杰伦"}]},
		{"roleName":"","creatorMetaVOS":[{"artistName":"空角色"}]}
	]}}`)
	roles, err := parseEncyclopediaCredits(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) != 2 || roles[0].Role != "作词" || len(roles[0].Names) != 1 {
		t.Fatalf("roles = %#v", roles)
	}
}

func TestApplyLegacyDetail(t *testing.T) {
	var d LegacySongDetail
	d.Name = "晴天"
	d.Duration = 269000
	d.Publish = 1059580800000 // 2003-07-30 16:00 UTC = 2003-07-31 00:00 CST
	d.Album.Name = "叶惠美"
	d.Album.Company = "杰威尔音乐有限公司"
	d.Artists = append(d.Artists, LegacySongArtist{ID: float64(6452), Name: "周杰伦"})
	enc := Encyclopedia{ID: "186016"}
	ApplyLegacyDetail(&enc, d)
	if enc.Album != "叶惠美" || enc.Company != "杰威尔音乐有限公司" || enc.PublishDate != "2003-07-31" {
		t.Fatalf("enc = %#v", enc)
	}
	if len(enc.Artists) != 1 || enc.Artists[0] != "周杰伦" || enc.DurationMs != 269000 {
		t.Fatalf("artists/duration = %#v/%d", enc.Artists, enc.DurationMs)
	}
}
