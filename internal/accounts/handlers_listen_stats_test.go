package accounts

import "testing"

func TestNormalizeListeningStat(t *testing.T) {
	item, ok := normalizeListeningStat(map[string]any{
		"dayKey":       "2027-01-01",
		"hour":         float64(21),
		"songKey":      "qq:abc",
		"title":        "晴天",
		"artist":       "周杰伦",
		"album":        "叶惠美",
		"coverUrl":     "https://img.test/a.jpg",
		"durationMs":   float64(125000),
		"lastPlayedAt": float64(1796123456789),
	})
	if !ok {
		t.Fatal("valid bucket rejected")
	}
	if item.Hour != 21 || item.DurationMs != 125000 || item.LastPlayedAt != 1796123456789 {
		t.Fatalf("unexpected normalized item: %+v", item)
	}

	cases := []map[string]any{
		{"dayKey": "2027-02-30", "hour": 1, "songKey": "qq:a", "durationMs": 1000},
		{"dayKey": "2027-01-01", "hour": 24, "songKey": "qq:a", "durationMs": 1000},
		{"dayKey": "2027-01-01", "hour": 1, "songKey": "  ", "durationMs": 1000},
		{"dayKey": "2027-01-01", "hour": 1, "songKey": "qq:a", "durationMs": 0},
	}
	for _, raw := range cases {
		if _, ok := normalizeListeningStat(raw); ok {
			t.Fatalf("invalid bucket accepted: %+v", raw)
		}
	}

	capped, ok := normalizeListeningStat(map[string]any{
		"dayKey": "2027-01-01", "hour": 1, "songKey": "qq:a", "durationMs": float64(listeningStatsDayMax * 2),
	})
	if !ok || capped.DurationMs != listeningStatsDayMax {
		t.Fatalf("duration cap failed: %+v ok=%v", capped, ok)
	}
}
