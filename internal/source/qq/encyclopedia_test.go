package qq

import (
	"encoding/json"
	"strings"
	"testing"

	"ammusic/internal/netease"
)

func TestBuildQQEncyclopedia(t *testing.T) {
	wiki := wikiSongOut{
		Mid:      "0039MnYb0qxYhV",
		Name:     "晴天",
		Desc:     "《晴天》是周杰伦作词、作曲并演唱的歌曲。",
		Album:    "叶惠美",
		AlbumMid: "000MkMni19ClKG",
		Company:  "杰威尔音乐有限公司",
		Language: "国语",
		Genre:    "流行",
		Singers:  []string{"周杰伦"},
		Authors: map[string]string{
			"word":     "周杰伦",
			"music":    "周杰伦",
			"arranger": "周杰伦/林迈可",
			"producer": "周杰伦",
		},
	}
	detail := qqEncyclopediaDetail{
		Name:       "晴天",
		AlbumID:    "000MkMni19ClKG",
		Album:      "叶惠美",
		Publish:    "2003-07-31",
		DurationMs: 269000,
		BPM:        69,
		Singers:    []qqEncycloSinger{{ID: "4558", Mid: "0025NhlN2yWrP4", Name: "周杰伦"}},
	}
	enc := buildQQEncyclopedia("0039MnYb0qxYhV", wiki, detail)
	if enc.Name != "晴天" || enc.Album != "叶惠美" || enc.PublishDate != "2003-07-31" {
		t.Fatalf("basic = %#v", enc)
	}
	if enc.DurationMs != 269000 || enc.BPM != 69 || enc.Language != "国语" {
		t.Fatalf("meta = %#v", enc)
	}
	if len(enc.Genres) != 1 || enc.Genres[0] != "流行" {
		t.Fatalf("genres = %#v", enc.Genres)
	}
	if len(enc.Credits) != 4 || enc.Credits[2].Role != "编曲" || len(enc.Credits[2].Names) != 2 {
		t.Fatalf("credits = %#v", enc.Credits)
	}
	if !strings.Contains(enc.AlbumCover, "T002") || len(enc.Artists) != 1 {
		t.Fatalf("cover/artists = %q/%#v", enc.AlbumCover, enc.Artists)
	}
}

func TestSplitNames(t *testing.T) {
	got := splitNames("周杰伦、林迈可/方文山，方文山")
	if len(got) != 3 || got[0] != "周杰伦" || got[1] != "林迈可" || got[2] != "方文山" {
		t.Fatalf("got %#v", got)
	}
}

func TestParseQQWikiSSR(t *testing.T) {
	inner := `{"resData":{"songData":{"info":[` +
		`{"title":"演唱者","type":"JUMP_TO_SINGER","content":[{"value":"周杰伦"}]},` +
		`{"title":"作词","type":"lyricist","content":[{"value":"周杰伦"}]},` +
		`{"title":"作曲","type":"JUMP_TO_SINGER","content":[{"value":"周杰伦"}]},` +
		`{"title":"编曲","type":"arrangement","content":[{"value":"周杰伦"}]},` +
		`{"title":"制作人","type":"producer","content":[{"value":"周杰伦"}]},` +
		`{"title":"歌曲语种","type":"JUMP_TO_CATEGORY","content":[{"value":"国语"}]},` +
		`{"title":"歌曲流派","type":"JUMP_TO_CATEGORY","content":[{"value":"Pop"}]},` +
		`{"title":"录音师","type":"desc","content":[{"value":"杨瑞代"}]},` +
		`{"title":"混音工程师","type":"desc","content":[{"value":"杨大纬"}]},` +
		`{"title":"吉他","type":"desc","content":[{"value":"蔡科俊Again"}]},` +
		`{"title":"唱片公司","type":"JUMP_TO_COMPANY","content":[{"value":"杰威尔音乐有限公司"}]},` +
		`{"title":"简介","type":"SPECIAL_DISPLAY","content":[{"value":"《晴天》是一首偏校园怀旧风的歌曲。"}]},` +
		`{"title":"创作背景","type":"SPECIAL_DISPLAY","content":[{"value":"创作灵感来源于周杰伦对年轻人不主动追求爱情的观察。"}]},` +
		`{"title":"获奖记录","type":"SPECIAL_DISPLAY","content":[{"value":"第十届全球华语音乐榜港台地区最佳歌曲奖（2003）\n第四届全球华语歌曲排行榜年度最受欢迎金曲奖（2005）"}]},` +
		`{"title":"歌词","type":"lyric","content":[{"value":"[00:00.00]故事的小黄花"}]}` +
		`]}}}`
	quoted, err := json.Marshal(inner)
	if err != nil {
		t.Fatal(err)
	}
	html := []byte("<script>window.__ssrFirstPageData__=" + string(quoted) + ";</script>")
	raw, err := extractQQSSRData(html)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	meta, err := parseQQWikiSSR(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if meta.Language != "国语" || meta.Company != "杰威尔音乐有限公司" {
		t.Fatalf("meta = %#v", meta)
	}
	if len(meta.Genres) != 1 || meta.Genres[0] != "Pop" {
		t.Fatalf("genres = %#v", meta.Genres)
	}
	if meta.Description != "《晴天》是一首偏校园怀旧风的歌曲。" || !strings.Contains(meta.Creation, "创作灵感") {
		t.Fatalf("desc = %q / %q", meta.Description, meta.Creation)
	}
	if len(meta.Credits) != 7 {
		t.Fatalf("credits = %#v", meta.Credits)
	}
	roles := make([]string, 0, len(meta.Credits))
	for _, c := range meta.Credits {
		roles = append(roles, c.Role)
	}
	for _, r := range roles {
		if r == "演唱者" || r == "歌词" {
			t.Fatalf("unexpected role %q", r)
		}
	}
	if roles[0] != "作词" || roles[6] != "吉他" {
		t.Fatalf("roles = %#v", roles)
	}
	if len(meta.Awards) != 2 || meta.Awards[0].Title != "第十届全球华语音乐榜港台地区最佳歌曲奖" ||
		meta.Awards[0].Detail != "2003" {
		t.Fatalf("awards = %#v", meta.Awards)
	}

	out := &netease.Encyclopedia{}
	applyQQWikiMeta(out, meta)
	if out.Company != "杰威尔音乐有限公司" || out.Language != "国语" {
		t.Fatalf("applied = %#v", out)
	}
	if len(out.Credits) != 7 || !strings.HasPrefix(out.Description, "《晴天》") ||
		!strings.Contains(out.Description, "创作背景：创作灵感") {
		t.Fatalf("applied desc/credits = %q / %#v", out.Description, out.Credits)
	}
	if len(out.Awards) != 2 {
		t.Fatalf("applied awards = %#v", out.Awards)
	}
}
