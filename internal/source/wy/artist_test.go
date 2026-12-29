package wy

import (
	"encoding/json"
	"testing"
)

func TestWYArtistSongMapsQualityAndMeta(t *testing.T) {
	s := map[string]any{
		"id":   json.Number("185709"),
		"name": "稻香",
		"ar":   []any{map[string]any{"name": "周杰伦"}},
		"al":   map[string]any{"name": "魔杰座", "picUrl": "http://p2.music.126.net/a.jpg"},
		"dt":   json.Number("223453"),
		"mv":   json.Number("506121"),
		"fee":  json.Number("1"),
		"hr":   map[string]any{"size": json.Number("50000000"), "br": json.Number("1500000")},
		"sq":   map[string]any{"size": json.Number("26098171"), "br": json.Number("934357")},
		"h":    map[string]any{"size": json.Number("8941236"), "br": json.Number("320000")},
		"l":    map[string]any{"size": json.Number("3576520"), "br": json.Number("128000")},
	}
	out := wyArtistSong(s)
	if out.ID != "185709" || out.Name != "稻香" || out.Artist != "周杰伦" {
		t.Fatalf("identity = %+v", out)
	}
	if out.Album != "魔杰座" || out.Duration != 223 || out.Cover != "https://p2.music.126.net/a.jpg?param=1500y1500" {
		t.Fatalf("album/duration/cover = %+v", out)
	}
	if out.Size != 50000000 || out.Bitrate != 1500 {
		t.Fatalf("size/bitrate = %d/%d", out.Size, out.Bitrate)
	}
	if len(out.Qualities) != 4 || out.Qualities[0] != "hires" || out.Qualities[3] != "128" {
		t.Fatalf("qualities = %v", out.Qualities)
	}
	if !out.HasMV || !out.IsVIP {
		t.Fatalf("mv/vip = %v/%v", out.HasMV, out.IsVIP)
	}
}

func TestWYArtistPicSizeAndDate(t *testing.T) {
	cases := map[string]string{
		"":            "1500y1500",
		"420y420":     "420y420",
		"200":         "1500y1500",
		"abc":         "1500y1500",
		"10000y10000": "1500y1500",
		"150y150":     "150y150",
	}
	for in, want := range cases {
		if got := wyArtistPicSize(in); got != want {
			t.Fatalf("size %q = %q want %q", in, got, want)
		}
	}
	if got := wyDate(1774409488576); got != "2026-03-25" {
		t.Fatalf("date = %q", got)
	}
	if got := wyDate(0); got != "" {
		t.Fatalf("zero date = %q", got)
	}
}
