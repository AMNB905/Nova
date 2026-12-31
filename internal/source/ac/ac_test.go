package ac

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readSample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return b
}

func TestDecodeBangumiList(t *testing.T) {
	out, err := decodeBangumiList(readSample(t, "bangumi_list__skip-0.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 50 {
		t.Fatalf("items = %d, want 50", len(out.Data))
	}
	first := out.Data[0]
	if first.ID != 40210 || first.Title != "闽都侠仙传之靖姑" || first.EpisodesTotal != 15 {
		t.Fatalf("first item = %+v", first)
	}
	if first.Tagline != "2026/动画" {
		t.Fatalf("tagline = %q", first.Tagline)
	}
	if out.Next == 0 {
		// upstream pages by last id; sample may omit next when single page, log only
		t.Logf("next is 0 for sample")
	}
}

func TestDecodeLatest(t *testing.T) {
	out, err := decodeLatest(readSample(t, "bangumi_latest.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) == 0 {
		t.Fatal("no latest items")
	}
	found := false
	for _, it := range out.Data {
		if it.ID == 20321 && it.Title == "哆啦A梦" && it.Ep == 1556 && it.Duration == 720 && it.Status {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected 哆啦A梦 ep 1556 in latest, got %+v", out.Data[0])
	}
}

func TestDecodeEpisodes(t *testing.T) {
	out, err := decodeEpisodes(readSample(t, "bangumi_episodes_34573.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 1 {
		t.Fatalf("episodes = %d, want 1", len(out.Data))
	}
	ep := out.Data[0]
	if ep.Sort != 1 || ep.Title == "" {
		t.Fatalf("episode = %+v", ep)
	}
}

func TestDecodeRelated(t *testing.T) {
	out, err := decodeRelated(readSample(t, "bangumi_related_34573.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) == 0 {
		t.Fatal("no related items")
	}
	found := false
	for _, it := range out.Data {
		if it.ID == 32755 && strings.Contains(it.Title, "进击的巨人") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected 32755 in related, got first %+v", out.Data[0])
	}
}

func TestDecodePersons(t *testing.T) {
	out, err := decodePersons(readSample(t, "bangumi_persons_34573.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) == 0 || out.Data[0].Name == "" {
		t.Fatalf("persons = %+v", out.Data)
	}
}

func TestDecodeCharactersEmpty(t *testing.T) {
	out, err := decodeCharacters(readSample(t, "bangumi_characters_34573.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Data == nil || len(out.Data) != 0 {
		t.Fatalf("characters = %+v", out.Data)
	}
}

func TestDecodeVod(t *testing.T) {
	out, err := decodeVod(readSample(t, "vod_34573_1.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) < 10 {
		t.Fatalf("vod lines = %d, want many", len(out.Data))
	}
	gotHTTP := 0
	for _, it := range out.Data {
		if it.RawURL == "" || it.URL == it.RawURL {
			t.Fatalf("url not deobfuscated: %+v", it)
		}
		if strings.HasPrefix(it.URL, "http") {
			gotHTTP++
		}
	}
	if gotHTTP == 0 {
		t.Fatalf("no http urls decoded, first = %+v", out.Data[0])
	}
	m3u8 := 0
	for _, it := range out.Data {
		if strings.Contains(strings.ToLower(it.URL), ".m3u8") {
			m3u8++
		}
	}
	t.Logf("vod lines=%d m3u8=%d first=%s", len(out.Data), m3u8, out.Data[0].URL)
}

func TestDeobfuscateURL(t *testing.T) {
	// "aHR0cHM6Ly9leGFtcGxlLmNvbS9hLm1wNA==" with a junk '0' inserted at index 3
	raw := "aHR0cHM6Ly9leGFtcGxlLmNvbS9hLm1wNA=="
	enc := raw[:3] + "0" + raw[3:]
	if got := deobfuscateURL(enc); got != "https://example.com/a.mp4" {
		t.Fatalf("deobfuscate = %q", got)
	}
	if got := deobfuscateURL("abc"); got != "abc" {
		t.Fatalf("short = %q", got)
	}
}

func TestDecodeDanmaku(t *testing.T) {
	out, err := decodeDanmaku(readSample(t, "danmaku_34573_1.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 2163 {
		t.Fatalf("danmaku = %d, want 2163", len(out.Data))
	}
	nonEmpty := 0
	for _, d := range out.Data {
		if d.Text != "" && d.Time > 0 {
			nonEmpty++
		}
	}
	if nonEmpty == 0 {
		t.Fatalf("no usable danmaku in sample: %+v", out.Data[0])
	}
	minT, maxT := out.Data[0].Time, out.Data[0].Time
	for _, d := range out.Data {
		if d.Time < minT {
			minT = d.Time
		}
		if d.Time > maxT {
			maxT = d.Time
		}
	}
	t.Logf("first danmaku: %+v, skip=%d, time range [%v, %v]", out.Data[0], out.Skip, minT, maxT)
}

func TestUpstreamMessage(t *testing.T) {
	if got := upstreamMessage([]byte(`{"error":true,"message":"unauthorized"}`)); got != "unauthorized" {
		t.Fatalf("message = %q", got)
	}
	if got := upstreamMessage([]byte(`{"message":"ok","error":false}`)); got != "" {
		t.Fatalf("ok message = %q", got)
	}
	if got := upstreamMessage([]byte("not json")); got != "" {
		t.Fatalf("non json = %q", got)
	}
}
