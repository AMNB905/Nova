package qq

import (
	"strings"
	"testing"
)

func TestConvertVerbatimSingleLanguageOrder(t *testing.T) {
	tags := map[string]string{"ti": "Song"}
	data := map[string][]lyricLine{
		"orig": {
			{start: lyricPoint{ms: 1000, ok: true}, end: lyricPoint{ms: 1800, ok: true}, words: []lyricWord{{text: "Hello", start: lyricPoint{ms: 1000, ok: true}, end: lyricPoint{ms: 1400, ok: true}}}},
		},
		"ts": {
			{start: lyricPoint{ms: 1000, ok: true}, end: lyricPoint{ms: 1800, ok: true}, words: []lyricWord{{text: "你好", start: lyricPoint{ms: 1000, ok: true}, end: lyricPoint{ms: 1400, ok: true}}}},
		},
		"roma": {
			{start: lyricPoint{ms: 1000, ok: true}, end: lyricPoint{ms: 1800, ok: true}, words: []lyricWord{{text: "hello", start: lyricPoint{ms: 1000, ok: true}, end: lyricPoint{ms: 1400, ok: true}}}},
		},
	}
	orig := convertVerbatimLRC(tags, data, []string{"orig"})
	if !strings.Contains(orig, "Hello") || strings.Contains(orig, "你好") || strings.Contains(orig, "hello") {
		t.Fatalf("orig-only output mixed languages: %q", orig)
	}
	trans := convertVerbatimLRC(tags, data, []string{"ts"})
	if !strings.Contains(trans, "你好") || strings.Contains(trans, "Hello") {
		t.Fatalf("translation output wrong: %q", trans)
	}
	roma := convertVerbatimLRC(tags, data, []string{"roma"})
	if !strings.Contains(roma, "hello") || strings.Contains(roma, "你好") {
		t.Fatalf("roman output wrong: %q", roma)
	}
}
