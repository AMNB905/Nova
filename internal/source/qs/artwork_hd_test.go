package qs

import "testing"

func TestUpgradeQSImage(t *testing.T) {
	cases := map[string]string{
		"http://p3.douyinpic.com/a~tplv-abc-crop-center:1080:1080.jpg": "https://p3.douyinpic.com/a~tplv-abc-crop-center:1440:1440.jpg",
		"https://p3.douyinpic.com/a~c5_500x500.jpg":                    "https://p3.douyinpic.com/a~c5_1440x1440.jpg",
		"": "",
	}
	for in, want := range cases {
		if got := upgradeQSImage(in); got != want {
			t.Fatalf("upgradeQSImage(%q) = %q, want %q", in, got, want)
		}
	}
	cover := pickCover(map[string]any{
		"album": map[string]any{
			"url_cover": map[string]any{
				"uri":             "abc",
				"template_prefix": "tplv-abc",
				"urls":            []any{"http://p3.douyinpic.com/"},
			},
		},
	})
	if cover != "https://p3.douyinpic.com/abc~tplv-abc-crop-center:1440:1440.jpg" {
		t.Fatalf("pickCover = %q", cover)
	}
}
