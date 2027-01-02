package qs

import (
	"encoding/json"
	"testing"
)

func TestQSChartPeriodLabel(t *testing.T) {
	if qsChartPeriodLabel("daily") != "每日更新" || qsChartPeriodLabel("weekly") != "每周更新" {
		t.Fatal("period label mismatch")
	}
	if def, ok := qsChartDefByID(qsChartDefs[0].ID); !ok || def.Name != "热歌榜" {
		t.Fatal("chart def lookup failed")
	}
}

func TestQSRankSongJSONFlattensTrackFields(t *testing.T) {
	item := qsRankSong{
		trackItem: trackItem{ID: "7001", Name: "汽水歌", Artist: "歌手", Album: "专辑", DurationMs: 123000, ClimaxStartMs: 1000},
		Rank:      3,
		RankDelta: -2,
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["id"] != "7001" || m["name"] != "汽水歌" || m["artist"] != "歌手" {
		t.Fatalf("qs rank song embed not flattened: %s", raw)
	}
	if int(m["rank"].(float64)) != 3 || int(m["rankDelta"].(float64)) != -2 {
		t.Fatalf("qs rank fields missing: %s", raw)
	}
}
