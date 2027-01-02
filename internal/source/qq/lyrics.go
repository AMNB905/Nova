package qq

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

// Literal port of the QRC half of Lyrics.php (parseQRC + convertVerbatimLRC).

var (
	reLyricTag     = regexp.MustCompile(`^\[([A-Za-z]+):([^\]]*)\]$`)
	reQRCLine      = regexp.MustCompile(`^\[(\d+),(\d+)\](.*)$`)
	reQRCContent   = regexp.MustCompile(`(?s)<Lyric_1[^>]*LyricContent="(.*?)"\s*/>`)
	reQRCWord      = regexp.MustCompile(`(?:\[\d+,\d+\])?([^()]*?)\((\d+),(\d+)\)`)
	rePlainLrcLine = regexp.MustCompile(`^((?:\[\d{1,3}:\d{2}(?:[.:]\d{1,3})?\])+)\s*(.*)$`)
	lyricTagsOrder = []string{"ti", "ar", "al", "by", "offset"}
)

type lyricPoint struct {
	ms int
	ok bool
}

type lyricWord struct {
	start lyricPoint
	end   lyricPoint
	text  string
}

type lyricLine struct {
	start lyricPoint
	end   lyricPoint
	words []lyricWord
}

// parseQRC parses a decrypted QRC document into tags and lines.
func parseQRC(raw string) (map[string]string, []lyricLine) {
	if m := reQRCContent.FindStringSubmatch(raw); m != nil {
		raw = html.UnescapeString(m[1])
	}
	tags := map[string]string{}
	var out []lyricLine
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if tm := reLyricTag.FindStringSubmatch(line); tm != nil {
			tags[tm[1]] = tm[2]
			continue
		}
		m := reQRCLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		start := int(jint(m[1]))
		end := start + int(jint(m[2]))
		content := m[3]
		var words []lyricWord
		hadTimingMarker := false
		for _, wm := range reQRCWord.FindAllStringSubmatch(content, -1) {
			hadTimingMarker = true
			wordStart := int(jint(wm[2]))
			wordEnd := wordStart + int(jint(wm[3]))
			if wm[1] == "" || wm[1] == "\r" {
				continue
			}
			words = append(words, lyricWord{
				start: lyricPoint{ms: wordStart, ok: true},
				end:   lyricPoint{ms: wordEnd, ok: true},
				text:  wm[1],
			})
		}
		// 纯时间标记（如罗马音前奏的 `[0,529](496,33)`）没有文字，不能把整段
		// 标记文本当成歌词；否则会被 mappedIndex 误挂到原词行上。
		if len(words) == 0 && content != "" && !hadTimingMarker {
			words = []lyricWord{{
				start: lyricPoint{ms: start, ok: true},
				end:   lyricPoint{ms: end, ok: true},
				text:  content,
			}}
		}
		out = append(out, lyricLine{
			start: lyricPoint{ms: start, ok: true},
			end:   lyricPoint{ms: end, ok: true},
			words: words,
		})
	}
	return tags, out
}

// convertVerbatimLRC renders per-word LRC across the display languages.
func convertVerbatimLRC(tags map[string]string, data map[string][]lyricLine, order []string) string {
	var b strings.Builder
	b.WriteString(writeTags(tags))
	if len(order) == 0 {
		order = defaultDisplayOrder()
	}
	orig := data["orig"]
	for i, origLine := range orig {
		lineStart := lineStart(origLine)
		lineEnd := lineEnd(origLine)
		for _, lang := range order {
			lines := data[lang]
			if len(lines) == 0 {
				continue
			}
			idx := mappedIndex(lines, i, origLine)
			if idx < 0 || idx >= len(lines) {
				continue
			}
			if !lineHasText(lines[idx]) {
				continue
			}
			b.WriteString(lineToVerbatimLRC(lines[idx], lineStart, lineEnd))
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func defaultDisplayOrder() []string { return []string{"orig", "roma", "ts"} }

func lineToVerbatimLRC(line lyricLine, forcedStart, forcedEnd lyricPoint) string {
	start := forcedStart
	if !start.ok {
		start = lineStart(line)
	}
	end := forcedEnd
	if !end.ok {
		end = lineEnd(line)
	}
	var b strings.Builder
	if start.ok {
		b.WriteString("[" + formatLrcTime(start.ms) + "]")
	}
	lastEnd := start
	for _, word := range line.words {
		if word.text == "" {
			continue
		}
		if word.start.ok && (!lastEnd.ok || word.start.ms != lastEnd.ms) {
			b.WriteString("[" + formatLrcTime(word.start.ms) + "]")
		}
		b.WriteString(word.text)
		if word.end.ok {
			b.WriteString("[" + formatLrcTime(word.end.ms) + "]")
			lastEnd = word.end
		}
	}
	s := b.String()
	if end.ok && (s == "" || s[len(s)-1] != ']') {
		s += "[" + formatLrcTime(end.ms) + "]"
	}
	return s
}

func writeTags(tags map[string]string) string {
	var b strings.Builder
	for _, k := range lyricTagsOrder {
		v := strings.TrimSpace(tags[k])
		if v != "" {
			b.WriteString("[" + k + ":" + v + "]\n")
		}
	}
	if len(tags) > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

func mappedIndex(lines []lyricLine, i int, origLine lyricLine) int {
	if origLine.start.ok {
		for idx, line := range lines {
			if line.start.ok && line.start.ms == origLine.start.ms && lineHasText(line) {
				return idx
			}
		}
		if hasTimedLines(lines) {
			return -1
		}
	}
	if i < len(lines) {
		return i
	}
	return -1
}

func hasTimedLines(lines []lyricLine) bool {
	for _, line := range lines {
		if line.start.ok {
			return true
		}
	}
	return false
}

func lineStart(line lyricLine) lyricPoint {
	if len(line.words) > 0 && line.words[0].start.ok {
		return line.words[0].start
	}
	return line.start
}

func lineEnd(line lyricLine) lyricPoint {
	if len(line.words) > 0 && line.words[len(line.words)-1].end.ok {
		return line.words[len(line.words)-1].end
	}
	return line.end
}

func lineHasText(line lyricLine) bool {
	for _, w := range line.words {
		if strings.TrimSpace(w.text) != "" {
			return true
		}
	}
	return false
}

func linesHaveText(lines []lyricLine) bool {
	for _, line := range lines {
		if lineHasText(line) {
			return true
		}
	}
	return false
}

// parsePlainLrcTranslation 解析 QQ 翻译字段解密后的普通 LRC。
//
// QQ 的 `trans` 虽然和 `lyric` 一起从 GetPlayLyricInfo 返回，但它是整句 LRC
// （`[00:01.54]如果只是一场梦`），不是 `[start,dur]字(start,dur)` 的 QRC；
// 里面还会带 `[kana:...]` 读音标签和无翻译行的 `//` 占位，后者要丢掉，
// 否则客户端会把 `//` 当成一行翻译显示。
func parsePlainLrcTranslation(raw string) string {
	if m := reQRCContent.FindStringSubmatch(raw); m != nil {
		raw = html.UnescapeString(m[1])
	}
	var out []string
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || reLyricTag.MatchString(line) {
			continue
		}
		m := rePlainLrcLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		text := strings.TrimSpace(m[2])
		if text == "" || strings.Trim(text, "/ ") == "" {
			continue
		}
		out = append(out, m[1]+text)
	}
	return strings.Join(out, "\n")
}

func formatLrcTime(ms int) string {
	if ms < 0 {
		ms = 0
	}
	minute := ms / 60000
	second := (ms % 60000) / 1000
	centisecond := (ms % 1000) / 10
	return fmt.Sprintf("%02d:%02d.%02d", minute, second, centisecond)
}
