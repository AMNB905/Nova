package bd

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	// [kuwo:N] header: N is octal, tens digit -> start divisor, units -> dur.
	kuwoLineRe = regexp.MustCompile(`\[kuwo:(\d+)\]`)
	// [mm:ss.xx]正文
	lrcTimeRe = regexp.MustCompile(`\[(\d+):(\d+\.?\d*)\](.*)`)
	// <...> tags are stripped for plain LRC text.
	lrcTagRe = regexp.MustCompile(`<[^>]*>`)
	// LRCX word tokenisation: either <o1,o2> or a run of non-'<' characters.
	lrcxWordRe = regexp.MustCompile(`(<(-?\d+),(-?\d+)>)|([^<]+)`)
)

type LrcxWord struct {
	Text       string `json:"text"`
	StartMs    int64  `json:"startMs"`
	DurationMs int64  `json:"durationMs"`
}

type LrcxLine struct {
	LineMs int64      `json:"lineMs"`
	Text   string     `json:"text"`
	Words  []LrcxWord `json:"words"`
}

// splitLines mirrors `s.split(/\r?\n/)` (a lone \r is not a separator).
func splitLines(s string) []string {
	parts := strings.Split(s, "\n")
	for i := range parts {
		parts[i] = strings.TrimSuffix(parts[i], "\r")
	}
	return parts
}

// lrcxToLrc mirrors the JS helper: strip all <...> tags, drop blank lines that
// carry no timing bracket, join with "\n".
func lrcxToLrc(lrcx string) string {
	lines := splitLines(lrcx)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = lrcTagRe.ReplaceAllString(line, "")
		if strings.TrimSpace(line) != "" || strings.Contains(line, "[") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// isZeroLrcxWordTags 判断一行的逐字标签是否全为 <0,0>。
// 波点双语 LRCX 里，译文行用全零标签占位（如 `[00:02.880]<0,0>如<0,0>果...`），
// 原词行才有真实时间偏移；没有标签的普通行返回 false。
func isZeroLrcxWordTags(body string) bool {
	tags := krcWordTagRe.FindAllStringSubmatch(body, -1)
	if len(tags) == 0 {
		return false
	}
	for _, tag := range tags {
		a, _ := strconv.ParseInt(tag[1], 10, 64)
		b, _ := strconv.ParseInt(tag[2], 10, 64)
		if a != 0 || b != 0 {
			return false
		}
	}
	return true
}

func formatLrcxTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("[%02d:%02d.%03d]", ms/60000, (ms%60000)/1000, ms%1000)
}

// splitLrcxBilingual 把波点 LRCX 拆成干净的原词 LRC 与翻译 LRC。
//
// 上游 LRCX 会把译文行和原词行混在同一份文档里：译文行全部是 <0,0> 标签，
// 并且出现在它所翻译的原词行的**下一行时间戳**位置（原词 01.547 → 译文行
// 02.880，紧接着才是 02.880 的原词）。所以这里按出现顺序把译文挂回最近一条
// 原词，并用原词的时间作为译文时间；原词、翻译、逐字 KRC 三份输出互不混入。
func splitLrcxBilingual(lrcx string) (original, translation string) {
	type row struct {
		lineMs int64
		text   string
		zero   bool
	}
	type transEntry struct {
		lineMs int64
		texts  []string
	}
	var meta []string
	var rows []row
	for _, rawLine := range splitLines(lrcx) {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "[kuwo:") {
			continue
		}
		if lm := lrcTimeRe.FindStringSubmatch(line); lm != nil {
			minutes, _ := strconv.ParseInt(lm[1], 10, 64)
			seconds, _ := strconv.ParseFloat(lm[2], 64)
			lineMs := minutes*60000 + int64(math.Floor(seconds*1000))
			body := lm[3]
			rows = append(rows, row{
				lineMs: lineMs,
				text:   strings.TrimSpace(lrcTagRe.ReplaceAllString(body, "")),
				zero:   isZeroLrcxWordTags(body),
			})
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && strings.Contains(line, ":") {
			meta = append(meta, line)
		}
	}
	var orig strings.Builder
	for _, line := range meta {
		orig.WriteString(line)
		orig.WriteByte('\n')
	}
	var trans []transEntry
	prevTime := int64(0)
	hasPrev := false
	for _, r := range rows {
		if r.zero {
			if r.text == "" || !hasPrev {
				continue
			}
			if n := len(trans); n > 0 && trans[n-1].lineMs == prevTime {
				trans[n-1].texts = append(trans[n-1].texts, r.text)
			} else {
				trans = append(trans, transEntry{lineMs: prevTime, texts: []string{r.text}})
			}
			continue
		}
		if r.text == "" {
			continue
		}
		orig.WriteString(formatLrcxTimestamp(r.lineMs))
		orig.WriteString(r.text)
		orig.WriteByte('\n')
		prevTime = r.lineMs
		hasPrev = true
	}
	var tr strings.Builder
	for _, entry := range trans {
		if len(entry.texts) == 0 {
			continue
		}
		tr.WriteString(formatLrcxTimestamp(entry.lineMs))
		tr.WriteString(strings.Join(entry.texts, " "))
		tr.WriteByte('\n')
	}
	return strings.TrimRight(orig.String(), "\n"), strings.TrimRight(tr.String(), "\n")
}

// parseOct8 mirrors parseInt(s, 8): leading octal digits, stopping at the first
// invalid digit; ok=false when there is no leading octal digit (NaN).
func parseOct8(s string) (int64, bool) {
	var v int64
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '7' {
			break
		}
		v = v*8 + int64(c-'0')
		n++
	}
	if n == 0 {
		return 0, false
	}
	return v, true
}

// parseLrcx mirrors parseLrcx: offsets start=(o1+o2)/(f1*2),
// dur=(o1-o2)/(f2*2); the token belongs to the preceding text run.
func parseLrcx(lrcx string) []LrcxLine {
	f1, f2 := 1.0, 6.0
	out := []LrcxLine{}
	for _, line := range splitLines(lrcx) {
		if km := kuwoLineRe.FindStringSubmatch(line); km != nil {
			if v, ok := parseOct8(km[1]); ok {
				if d := v / 10; d != 0 {
					f1 = float64(d)
				} else {
					f1 = 1
				}
				if d := v % 10; d != 0 {
					f2 = float64(d)
				} else {
					f2 = 1
				}
			} else {
				f1, f2 = 1, 1
			}
			continue
		}
		lm := lrcTimeRe.FindStringSubmatch(line)
		if lm == nil {
			continue
		}
		minutes, _ := strconv.ParseInt(lm[1], 10, 64)
		seconds, _ := strconv.ParseFloat(lm[2], 64)
		lineMs := minutes*60000 + int64(math.Floor(seconds*1000))
		body := lm[3]

		words := []LrcxWord{}
		for _, wm := range lrcxWordRe.FindAllStringSubmatch(body, -1) {
			if wm[4] != "" {
				words = append(words, LrcxWord{Text: wm[4]})
				continue
			}
			if len(words) == 0 {
				continue
			}
			o1, _ := strconv.ParseInt(wm[2], 10, 64)
			o2, _ := strconv.ParseInt(wm[3], 10, 64)
			start := float64(o1+o2) / (f1 * 2)
			dur := float64(o1-o2) / (f2 * 2)
			w := &words[len(words)-1]
			w.StartMs = jsRound(start)
			w.DurationMs = jsRound(dur)
		}
		out = append(out, LrcxLine{
			LineMs: lineMs,
			Text:   lrcTagRe.ReplaceAllString(body, ""),
			Words:  words,
		})
	}
	return out
}
