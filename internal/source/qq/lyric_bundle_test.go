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

func TestParsePlainLrcTranslation(t *testing.T) {
	raw := "[ti:Lemon]\n[ar:米津玄師]\n[kana:1よね1づ]\n[00:00.00]//\n[00:00.53]//\n[00:01.54]如果只是一场梦\n[00:02.88]那该有多好\n[00:06.88]你依旧出现在我梦里"
	got := parsePlainLrcTranslation(raw)
	want := "[00:01.54]如果只是一场梦\n[00:02.88]那该有多好\n[00:06.88]你依旧出现在我梦里"
	if got != want {
		t.Fatalf("plain translation = %q, want %q", got, want)
	}
}

func TestParseQRCSkipsTimingOnlyRomaLines(t *testing.T) {
	// 罗马音前奏行没有文字，只有 (start,dur) 标记；不能生成 "(496,33)" 这样的歌词。
	raw := "[ti:Lemon]\n[0,529](496,33)\n[530,529](970,88)\n[1547,1151]yu (1547,223)me (1771,152)"
	_, lines := parseQRC(raw)
	if len(lines) != 3 {
		t.Fatalf("line count = %d, want 3", len(lines))
	}
	if lineHasText(lines[0]) || lineHasText(lines[1]) {
		t.Fatalf("timing-only lines should have no text: %+v %+v", lines[0], lines[1])
	}
	if !lineHasText(lines[2]) || !strings.Contains(lineToString(lines[2]), "yu ") {
		t.Fatalf("real roma line lost: %+v", lines[2])
	}
}

func lineToString(line lyricLine) string {
	var b strings.Builder
	for _, w := range line.words {
		b.WriteString(w.text)
	}
	return b.String()
}
