package alias

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func containsAlias(aliases []string, want string) bool {
	for _, item := range aliases {
		if item == want {
			return true
		}
	}
	return false
}

func TestKnownAliasesAndTypo(t *testing.T) {
	r := New(Options{})
	ctx := context.Background()
	for _, keyword := range []string{"水源千鹤", "水原千鹤", "水原千鶴"} {
		aliases := r.Expand(ctx, keyword)
		if !containsAlias(aliases, "租借女友") || !containsAlias(aliases, "Kanojo, Okarishimasu") {
			t.Fatalf("%q aliases = %v", keyword, aliases)
		}
		for _, item := range aliases {
			if normalize(item) == normalize(keyword) {
				t.Fatalf("%q aliases should not repeat the original keyword: %v", keyword, aliases)
			}
		}
	}
	if aliases := r.Expand(ctx, "五条悟"); !containsAlias(aliases, "咒术回战") {
		t.Fatalf("五条悟 aliases = %v", aliases)
	}
	for _, keyword := range []string{"重生高考99天", "重生高考前99天", "重生高考九十九天"} {
		aliases := r.Expand(ctx, keyword)
		if !containsAlias(aliases, "都重生了谁考公务员啊") {
			t.Fatalf("%q aliases = %v", keyword, aliases)
		}
	}
}

func TestAniListCharacterExpansionAndCache(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "测试角色") {
			t.Errorf("request missing keyword: %s", string(body))
		}
		var vars struct {
			Variables map[string]string `json:"variables"`
		}
		_ = json.Unmarshal(body, &vars)
		resp := map[string]any{
			"data": map[string]any{
				"char": map[string]any{
					"characters": []map[string]any{{
						"name": map[string]any{"full": "Test Character", "native": "测试角色", "alternative": []string{}},
						"media": map[string]any{"nodes": []map[string]any{{
							"type": "MANGA", "title": map[string]any{"romaji": "Tesuto", "english": "Test Work", "native": "テスト"},
							"synonyms": []string{"测试作品"},
						}}},
					}},
				},
				"charT":  map[string]any{"characters": []any{}},
				"media":  map[string]any{"media": []any{}},
				"mediaT": map[string]any{"media": []any{}},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	r := New(Options{Endpoint: server.URL, Client: server.Client()})
	ctx := context.Background()
	aliases := r.Expand(ctx, "测试角色")
	if !containsAlias(aliases, "测试作品") || !containsAlias(aliases, "Test Work") {
		t.Fatalf("aliases = %v", aliases)
	}
	_ = r.Expand(ctx, "测试角色")
	if calls.Load() != 1 {
		t.Fatalf("expected cached result, anilist calls = %d", calls.Load())
	}
}

func TestAniListFailureFallsBackToNil(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()
	r := New(Options{Endpoint: server.URL, Client: server.Client()})
	if aliases := r.Expand(context.Background(), "未知角色"); len(aliases) != 0 {
		t.Fatalf("aliases = %v", aliases)
	}
}
