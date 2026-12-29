package bd

import "testing"

func TestBDArtworkURLUpgradesToHD(t *testing.T) {
	cases := map[string]string{
		"http://img4.kuwo.cn/star/albumcover/700/26/27/682197677.webp":                                     "https://img4.kuwo.cn/star/albumcover/1500/26/27/682197677.webp",
		"https://img4.kuwo.cn/star/albumcover/0/26/27/682197677.webp":                                      "https://img4.kuwo.cn/star/albumcover/1500/26/27/682197677.webp",
		"https://img4.kuwo.cn/star/albumcover/800/a.webp":                                                  "https://img4.kuwo.cn/star/albumcover/1500/a.webp",
		"https://img4.kuwo.cn/star/starheads/120/s4s88/11/575776886.jpg":                                   "https://img4.kuwo.cn/star/starheads/1000/s4s88/11/575776886.jpg",
		"https://p.qpic.cn/music_cover/k4Xg9iaFiaMZ8BZfdntWzSEbx4ScdqeQKqicAP8mBvu6kvBicGlFD5CXAQ/600?n=1": "https://p.qpic.cn/music_cover/k4Xg9iaFiaMZ8BZfdntWzSEbx4ScdqeQKqicAP8mBvu6kvBicGlFD5CXAQ/1000?n=1",
		"//img4.kuwo.cn/star/albumcover/700/a.jpg":                                                         "https://img4.kuwo.cn/star/albumcover/1500/a.jpg",
		"": "",
	}
	for in, want := range cases {
		if got := bdArtworkURL(in); got != want {
			t.Fatalf("bdArtworkURL(%q) = %q, want %q", in, got, want)
		}
	}
}
