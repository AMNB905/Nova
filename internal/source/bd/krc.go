package bd

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	kuwoFactorsRe = regexp.MustCompile(`\[kuwo:([0-7]+)(?:\][^\]]*)?\]`)
	krcLineRe     = regexp.MustCompile(`^\[(\d{1,3}):(\d{2})(?:\.(\d{1,3}))?\](.*)$`)
	krcWordTagRe  = regexp.MustCompile(`<(-?\d+),(-?\d+)>`)
)

type krcRow struct {
	startMs  int64
	body     string
	maxEndMs int64
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// convertLrcxToKrc 将酷我 LRCX 逐字歌词转换为 KRC 逐字格式：
//
//	[kuwo:107]（八进制） -> startFactor=7, durationFactor=1
//	<a,b>               -> <|a+b|/(2*startFactor), |a-b|/(2*durationFactor), 0>
//	行头由 [mm:ss.xx] 换算成 [startMs,durationMs]
func convertLrcxToKrc(content string) string {
	trimmedContent := strings.TrimSpace(content)
	if trimmedContent == "" {
		return ""
	}
	factors := int64(11)
	if m := kuwoFactorsRe.FindStringSubmatch(trimmedContent); m != nil {
		if v, ok := parseOct8(m[1]); ok {
			factors = v
		}
	}
	startFactor := factors / 10
	durationFactor := factors % 10
	if startFactor <= 0 || durationFactor <= 0 {
		return ""
	}

	var offsetHeader string
	rows := make([]krcRow, 0, 32)
	for _, rawLine := range strings.Split(strings.ReplaceAll(trimmedContent, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || kuwoFactorsRe.FindString(line) == line {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "[offset:") && strings.HasSuffix(line, "]") {
			if offsetHeader == "" {
				offsetHeader = line
			}
			continue
		}
		m := krcLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		minutes, _ := strconv.ParseInt(m[1], 10, 64)
		seconds, _ := strconv.ParseInt(m[2], 10, 64)
		frac := m[3]
		var millis int64
		switch len(frac) {
		case 0:
			millis = 0
		case 1:
			millis, _ = strconv.ParseInt(frac, 10, 64)
			millis *= 100
		case 2:
			millis, _ = strconv.ParseInt(frac, 10, 64)
			millis *= 10
		default:
			millis, _ = strconv.ParseInt(frac[:3], 10, 64)
		}
		lineStartMs := minutes*60000 + seconds*1000 + millis
		body := m[4]
		if !krcWordTagRe.MatchString(body) {
			continue
		}
		// 全 <0,0> 的行是双语 LRCX 的译文占位行，不能当成原词的逐字行。
		if isZeroLrcxWordTags(body) {
			continue
		}
		maxEnd := int64(0)
		krcBody := krcWordTagRe.ReplaceAllStringFunc(body, func(tag string) string {
			sub := krcWordTagRe.FindStringSubmatch(tag)
			a, _ := strconv.ParseInt(sub[1], 10, 64)
			b, _ := strconv.ParseInt(sub[2], 10, 64)
			start := absInt64(a+b) / (2 * startFactor)
			duration := absInt64(a-b) / (2 * durationFactor)
			if start+duration > maxEnd {
				maxEnd = start + duration
			}
			return "<" + strconv.FormatInt(start, 10) + "," + strconv.FormatInt(duration, 10) + ",0>"
		})
		rows = append(rows, krcRow{startMs: lineStartMs, body: krcBody, maxEndMs: maxEnd})
	}
	if len(rows) == 0 {
		return ""
	}

	var out strings.Builder
	if offsetHeader != "" {
		out.WriteString(offsetHeader)
		out.WriteByte('\n')
	}
	for i, row := range rows {
		lineDuration := int64(0)
		if row.maxEndMs > 0 {
			lineDuration = row.maxEndMs
			if lineDuration < 1 {
				lineDuration = 1
			}
		} else if i+1 < len(rows) && rows[i+1].startMs > row.startMs {
			lineDuration = rows[i+1].startMs - row.startMs
		} else {
			lineDuration = 5000
		}
		out.WriteByte('[')
		out.WriteString(strconv.FormatInt(row.startMs, 10))
		out.WriteByte(',')
		out.WriteString(strconv.FormatInt(lineDuration, 10))
		out.WriteByte(']')
		out.WriteString(row.body)
		out.WriteByte('\n')
	}
	return strings.TrimSpace(out.String())
}
