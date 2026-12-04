package bd

import (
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
