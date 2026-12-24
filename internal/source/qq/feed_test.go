package qq

import "testing"

func TestDiscoverTrackFreePlay(t *testing.T) {
	cases := []struct {
		name string
		pay  *discoverPay
		want bool
	}{
		{"nil pay", nil, false},
		{"pay_play=0", &discoverPay{PayPlay: 0}, true},
		{"time_free=1", &discoverPay{PayPlay: 1, TimeFree: 1}, true},
		{"vip only", &discoverPay{PayPlay: 1, PayDown: 1, TimeFree: 0}, false},
	}
	for _, tc := range cases {
		tr := discoverTrack{Pay: tc.pay}
		if got := tr.freePlay(); got != tc.want {
			t.Fatalf("%s: freePlay = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLegacyProbeCandidates(t *testing.T) {
	if got := legacyProbeCandidates("auto"); len(got) != 3 || got[0] != "M500" {
		t.Fatalf("auto chain = %v, want M500 first", got)
	}
	if got := legacyProbeCandidates("128"); got[0] != "M500" {
		t.Fatalf("128 chain = %v", got)
	}
	if got := legacyProbeCandidates("flac"); got[0] != "M800" {
		t.Fatalf("flac fallback chain = %v", got)
	}
	if got := legacyProbeCandidates("aac"); got[0] != "C400" {
		t.Fatalf("aac chain = %v", got)
	}
}

func TestSingleSongMediaMidURL(t *testing.T) {
	got := singleSongMediaMidURL("003CRpbX2GQZUz")
	want := "https://c.y.qq.com/v8/fcg-bin/fcg_play_single_song.fcg?songmid=003CRpbX2GQZUz&format=json&tpl=eplayer"
	if got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}
}

func TestDefaultLegacyCommMatchesReverseSpec(t *testing.T) {
	comm := defaultLegacyComm("1958832195")
	if comm.CT != 24 || comm.CV != 0 || comm.V != 1509000183 || comm.Os != "android" {
		t.Fatalf("unexpected legacy comm: %+v", comm)
	}
	if comm.TmeLoginType != "0" || comm.LoginMode != 1 || comm.Authst != "" || comm.TmeAppID != "qqmusic" {
		t.Fatalf("legacy login fields wrong: %+v", comm)
	}
	if comm.Uin != "1958832195" {
		t.Fatalf("uin = %q", comm.Uin)
	}
}
