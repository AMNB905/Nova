package kg

import "testing"

func TestKugouHDArtwork(t *testing.T) {
	cases := map[string]string{
		"http://imge.kugou.com/stdmusic/{size}/cover.jpg": "https://imge.kugou.com/stdmusic/1500/cover.jpg",
		"http://c1.kgimg.com/custom/500/a.jpg":            "https://c1.kgimg.com/custom/1500/a.jpg",
		"//imge.kugou.com/mcommon/400/x.jpg":              "https://imge.kugou.com/mcommon/1500/x.jpg",
		"http://imge.kugou.com/kugouicon/165/b.jpg":       "https://imge.kugou.com/kugouicon/400/b.jpg",
		"https://imge.kugou.com/kugouicon/1000/c.jpg":     "https://imge.kugou.com/kugouicon/400/c.jpg",
		"": "",
	}
	for in, want := range cases {
		if got := kugouHDArtwork(in); got != want {
			t.Fatalf("kugouHDArtwork(%q) = %q, want %q", in, got, want)
		}
	}
}
