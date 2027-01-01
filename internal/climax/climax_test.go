package climax

import "testing"

func TestFromLRCRepeatedChorus(t *testing.T) {
	lrc := `[00:00.00]Verse opening line here
[00:05.00]Another verse line goes here
[00:10.00]Chorus first line is long enough
[00:15.00]Chorus second line is also long
[00:20.00]Chorus third line keeps going now
[00:25.00]Chorus final line ends the part
[00:35.00]Verse second part returns again
[00:40.00]Back to the story once more now
[00:50.00]Chorus first line is long enough
[00:55.00]Chorus second line is also long
[01:00.00]Chorus third line keeps going now
[01:05.00]Chorus final line ends the part`
	got, ok := FromLRC(lrc, 130000)
	if !ok {
		t.Fatal("expected repeated chorus to be detected")
	}
	if got.StartMs != 10000 || got.EndMs != 30000 {
		t.Fatalf("unexpected climax: %+v", got)
	}
}

func TestFromLRCVerbatimTimestampsAndFuzzyLines(t *testing.T) {
	lrc := `[ti:Test]
[00:00.00]词[00:00.50]：[00:01.00]某人
[00:10.00]晴[00:10.20]天[00:10.40]的[00:10.60]故[00:10.80]事[00:11.00]开[00:11.20]始[00:11.40]
[00:15.00]我[00:15.20]们[00:15.40]一[00:15.60]起[00:15.80]走[00:16.00]过[00:16.20]这[00:16.40]条[00:16.60]街[00:16.80]
[00:20.00]风[00:20.20]吹[00:20.40]过[00:20.60]的[00:20.80]地[00:21.00]方[00:21.20]有[00:21.40]你[00:21.60]的[00:21.80]笑[00:22.00]
[00:25.00]时[00:25.20]光[00:25.40]慢[00:25.60]慢[00:25.80]停[00:26.00]在[00:26.20]这[00:26.40]一[00:26.60]刻[00:26.80]
[00:35.00]晴[00:35.20]天[00:35.40]的[00:35.60]故[00:35.80]事[00:36.00]开[00:36.20]始[00:36.40]
[00:40.00]我[00:40.20]们[00:40.40]一[00:40.60]起[00:40.80]走[00:41.00]过[00:41.20]这[00:41.40]条[00:41.60]街[00:41.80]
[00:45.00]风[00:45.20]吹[00:45.40]过[00:45.60]的[00:45.80]地[00:46.00]方[00:46.20]有[00:46.40]你[00:46.60]的[00:47.00]笑[00:47.20]
[00:50.00]时[00:50.20]光[00:50.40]慢[00:50.60]慢[00:51.00]停[00:51.20]在[00:51.40]这[00:51.60]一[00:51.80]段[00:52.00]`
	got, ok := FromLRC(lrc, 60000)
	if !ok {
		t.Fatal("expected verbatim repetitive lyric to be detected")
	}
	if got.StartMs < 10000 || got.StartMs > 11000 {
		t.Fatalf("unexpected start: %+v", got)
	}
	if got.EndMs < 28000 || got.EndMs > 33000 {
		t.Fatalf("unexpected end: %+v", got)
	}
}
