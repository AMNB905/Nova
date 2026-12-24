package recofeed

import (
	"net/http/httptest"
	"testing"
)

func TestParsePlayed(t *testing.T) {
	set := ParsePlayed(" a, b ,,c , a ")
	if len(set) != 3 {
		t.Fatalf("len = %d, want 3 (%v)", len(set), set)
	}
	for _, k := range []string{"a", "b", "c"} {
		if _, ok := set[k]; !ok {
			t.Fatalf("missing %q in %v", k, set)
		}
	}
	if len(ParsePlayed("")) != 0 {
		t.Fatalf("empty played should parse to empty set")
	}
}

func TestParseSessionAndLimit(t *testing.T) {
	cases := []struct {
		query        string
		session, n   int
		wantSess, wn int
	}{
		{"", 1, 6, 1, 6},
		{"session=4&n=9", 1, 6, 4, 9},
		{"session=0&n=0", 1, 6, 1, 6},
		{"session=-5&n=99", 1, 6, 1, 12},
		{"session=abc&n=xyz", 1, 6, 1, 6},
		{"n=1", 1, 6, 1, 1},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/x?"+tc.query, nil)
		if got := ParseSession(r); got != tc.wantSess {
			t.Fatalf("session(%q) = %d, want %d", tc.query, got, tc.wantSess)
		}
		if got := ParseLimit(r, tc.n, 12); got != tc.wn {
			t.Fatalf("limit(%q) = %d, want %d", tc.query, got, tc.wn)
		}
	}
}

func TestResponseAdvancesCursor(t *testing.T) {
	out := Response("wy", []Track{{ID: "1", Name: "a"}}, 3, 3)
	if out["source"] != "wy" || out["has_more"] != true {
		t.Fatalf("unexpected envelope: %v", out)
	}
	if out["next_session"] != 4 {
		t.Fatalf("next_session = %v, want 4 (must advance)", out["next_session"])
	}
	// next > session 时原样保留
	if got := Response("qq", nil, 1, 5)["next_session"]; got != 5 {
		t.Fatalf("next_session = %v, want 5", got)
	}
}
