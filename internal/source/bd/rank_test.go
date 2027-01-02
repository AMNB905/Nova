package bd

import (
	"encoding/json"
	"testing"
)

func TestBDRankIntValue(t *testing.T) {
	if bdRankIntValue("100", 50) != 100 {
		t.Fatal("parse 100 failed")
	}
	if bdRankIntValue("", 50) != 50 {
		t.Fatal("empty default failed")
	}
	if bdRankIntValue("abc", 50) != 50 {
		t.Fatal("invalid default failed")
	}
	if bdRankIntValue("9999999", 50) != 50 {
		t.Fatal("overflow guard failed")
	}
}

func TestBDRankSongJSONFlattensSongFields(t *testing.T) {
	item := bdRankSong{
		Song: Song{
			ID:           "9001",
			Title:        "波点歌",
			Artist:       "歌手",
			Album:        "专辑",
			DurationMs:   180000,
			Source:       bdSourceName,
			ArtworkURL:   "https://example.com/a.jpg",
			PlatformData: map[string]string{"bodian_id": "9001"},
		},
		Rank: 2,
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["id"] != "9001" || m["title"] != "波点歌" || m["artist"] != "歌手" || m["durationMs"].(float64) != 180000 {
		t.Fatalf("bd rank song embed not flattened: %s", raw)
	}
	if int(m["rank"].(float64)) != 2 {
		t.Fatalf("bd rank missing: %s", raw)
	}
}
