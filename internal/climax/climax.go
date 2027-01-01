// Package climax provides shared song climax (副歌/高潮点) helpers: lyric
// repetition analysis used when a source exposes no climax metadata, and a
// strict exact-match lookup through Kugou's public song endpoints used as a
// fallback for sources without their own climax data.
package climax

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Point is the unified climax payload returned by every source's /api/climax.
// EndMs is optional because Qishui only exposes the chorus start point.
type Point struct {
	StartMs int64 `json:"startMs"`
	EndMs   int64 `json:"endMs,omitempty"`
}

// HasPoint reports whether p contains at least a usable climax start.
func HasPoint(p Point) bool { return p.StartMs > 0 }

// HasRange reports whether p contains a complete, sane interval.
func HasRange(p Point) bool { return p.StartMs > 0 && p.EndMs > p.StartMs }

var (
	lrcPrefixRe = regexp.MustCompile(`^\[(\d{1,3}):(\d{1,2})(?:[.:](\d{1,3}))?\]`)
	lrcInlineRe = regexp.MustCompile(`\[(?:\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?)\]|<[\d,]+>`)
)

type lyricLine struct {
	startMs int64
	norm    string
	text    string
}

var creditPrefixes = []string{
	"作词", "作曲", "编曲", "制作", "制作人", "监制", "出品", "发行", "策划", "统筹", "企划",
	"词", "曲", "演唱", "原唱", "和声", "合唱", "和音", "吉他", "贝斯", "鼓", "键盘", "弦乐",
	"录音", "录音师", "录音棚", "录音助理", "录音工程", "混音", "混音师", "混音工程", "母带",
	"母带工程", "后期", "人声", "配唱", "音频编辑", "旁白", "对白", "版权", "op", "sp",
	"lyricist", "lyrics", "lyric", "composer", "composed", "producer", "produced", "arranger", "arranged",
	"mix", "mixing", "mixed", "master", "mastering", "recorded", "recording", "engineer", "engineered",
	"vocal", "vocals", "guitar", "guitars", "bass", "drum", "drums", "keyboard", "keyboards", "strings",
	"publisher", "publishing", "label", "artist", "singer", "music", "words", "music by", "written by",
}

var placeholderLines = map[string]bool{
	"纯音乐请欣赏":   true,
	"纯音乐":      true,
	"暂无歌词":     true,
	"暂无歌词敬请期待": true,
	"此歌曲为没有填词的纯音乐请您欣赏": true,
	"instrumental": true,
	"music":        true,
}

func parseTimestamp(match []string) int64 {
	var minutes, seconds int64
	for _, r := range match[1] {
		minutes = minutes*10 + int64(r-'0')
	}
	for _, r := range match[2] {
		seconds = seconds*10 + int64(r-'0')
	}
	ms := minutes*60_000 + seconds*1_000
	if len(match) > 3 && match[3] != "" {
		frac := match[3]
		for len(frac) < 3 {
			frac += "0"
		}
		frac = frac[:3]
		var f int64
		for _, r := range frac {
			f = f*10 + int64(r-'0')
		}
		ms += f
	}
	return ms
}

func normalizeText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isCreditLine(text string) bool {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return false
	}
	colon := strings.IndexAny(raw, ":：")
	if colon <= 0 || colon > 24 {
		return false
	}
	head := normalizeText(raw[:colon])
	if head == "" || len([]rune(head)) > 12 {
		return false
	}
	for _, p := range creditPrefixes {
		if head == p || strings.HasPrefix(head, p) && len([]rune(head)) <= len([]rune(p))+3 {
			return true
		}
	}
	return false
}

func parseLyricLines(lrc string) []lyricLine {
	rawLines := strings.Split(strings.ReplaceAll(lrc, "\r\n", "\n"), "\n")
	out := make([]lyricLine, 0, len(rawLines))
	for _, raw := range rawLines {
		s := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
		if s == "" || !strings.HasPrefix(s, "[") {
			continue
		}
		var starts []int64
		pos := 0
		for {
			m := lrcPrefixRe.FindStringSubmatch(s[pos:])
			if m == nil {
				break
			}
			starts = append(starts, parseTimestamp(m))
			pos += len(m[0])
		}
		if len(starts) == 0 {
			continue
		}
		body := strings.TrimSpace(lrcInlineRe.ReplaceAllString(s[pos:], ""))
		if body == "" || isCreditLine(body) {
			continue
		}
		norm := normalizeText(body)
		if len([]rune(norm)) < 2 || placeholderLines[norm] {
			continue
		}
		for _, start := range starts {
			out = append(out, lyricLine{startMs: start, norm: norm, text: body})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].startMs < out[j].startMs })
	// Deduplicate identical timestamps (e.g. bilingual/verbatim duplicate tags).
	dedup := out[:0]
	for _, line := range out {
		if len(dedup) > 0 && line.startMs == dedup[len(dedup)-1].startMs {
			continue
		}
		dedup = append(dedup, line)
	}
	return dedup
}

func levenshtein(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			m := prev[j] + 1
			if cur[j-1]+1 < m {
				m = cur[j-1] + 1
			}
			if prev[j-1]+cost < m {
				m = prev[j-1] + cost
			}
			cur[j] = m
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func lineSimilar(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	maxLen := len(ra)
	if len(rb) > maxLen {
		maxLen = len(rb)
	}
	if maxLen == 0 {
		return true
	}
	if float64(absInt(len(ra)-len(rb)))/float64(maxLen) > 0.35 {
		return false
	}
	dist := levenshtein(ra, rb)
	return float64(dist)/float64(maxLen) <= 0.25
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func median(values []int64) int64 {
	if len(values) == 0 {
		return 3500
	}
	cp := append([]int64(nil), values...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	mid := len(cp) / 2
	if len(cp)%2 == 0 {
		return (cp[mid-1] + cp[mid]) / 2
	}
	return cp[mid]
}

// FromLRC estimates the chorus interval from repeated timed lyric blocks.
// It is deterministic and requires no network access. The zero value and
// false are returned when the lyric has no usable repetition (e.g. an
// instrumental track).
func FromLRC(lrc string, durationMs int64) (Point, bool) {
	lines := parseLyricLines(lrc)
	n := len(lines)
	if n < 4 {
		return Point{}, false
	}
	intervals := make([]int64, 0, n-1)
	for i := 0; i+1 < n; i++ {
		if d := lines[i+1].startMs - lines[i].startMs; d > 0 {
			intervals = append(intervals, d)
		}
	}
	med := median(intervals)
	if med <= 0 {
		med = 3500
	}
	lineEnd := func(i int) int64 {
		gap := med
		if i+1 < n {
			gap = lines[i+1].startMs - lines[i].startMs
		}
		maxGap := med * 2
		if maxGap < 7000 {
			maxGap = 7000
		}
		if gap <= 0 || gap >= maxGap {
			gap = med
		}
		return lines[i].startMs + gap
	}

	maxBlock := 14
	if n/2 < maxBlock {
		maxBlock = n / 2
	}
	bestScore := -1.0
	bestStartIdx, bestLen := -1, 0
	var bestOcc []int
	for blockLen := 2; blockLen <= maxBlock; blockLen++ {
		for i := 0; i+blockLen <= n; i++ {
			occ := []int{i}
			for j := i + blockLen; j+blockLen <= n; {
				match := true
				for k := 0; k < blockLen; k++ {
					if !lineSimilar(lines[i+k].norm, lines[j+k].norm) {
						match = false
						break
					}
				}
				if match {
					occ = append(occ, j)
					j += blockLen
				} else {
					j++
				}
			}
			if len(occ) < 2 {
				continue
			}
			chars := 0
			for k := 0; k < blockLen; k++ {
				chars += len([]rune(lines[i+k].norm))
			}
			if chars < 8 {
				continue
			}
			score := float64(chars * (len(occ) - 1))
			if score > bestScore || (score == bestScore && blockLen > bestLen) ||
				(score == bestScore && blockLen == bestLen && i < bestStartIdx) {
				bestScore = score
				bestStartIdx = i
				bestLen = blockLen
				bestOcc = append(bestOcc[:0], occ...)
			}
		}
	}
	if bestStartIdx < 0 || bestLen == 0 {
		return Point{}, false
	}
	// Estimate the block duration from every occurrence and take the longest
	// complete one; truncated final repeats (outro) otherwise shorten the end.
	var maxDur int64
	for _, oi := range bestOcc {
		if oi+bestLen > n {
			continue
		}
		dur := lineEnd(oi+bestLen-1) - lines[oi].startMs
		if dur > maxDur {
			maxDur = dur
		}
	}
	if maxDur <= 0 {
		maxDur = lineEnd(bestStartIdx+bestLen-1) - lines[bestStartIdx].startMs
	}
	start := lines[bestStartIdx].startMs
	end := start + maxDur
	if durationMs > 0 {
		if start >= durationMs {
			return Point{}, false
		}
		if end > durationMs {
			end = durationMs
		}
	}
	// Clamp pathologically long estimates.
	if maxDur > 120_000 {
		end = start + 120_000
	}
	if end <= start || end-start < 3_000 {
		return Point{}, false
	}
	return Point{StartMs: start, EndMs: end}, true
}

// ---------------------------------------------------------------------------
// Strict cross-source lookup through Kugou's public endpoints.
// ---------------------------------------------------------------------------

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

func cleanHTMLText(s string) string {
	return strings.TrimSpace(html.UnescapeString(htmlTagRe.ReplaceAllString(s, "")))
}

func normalizeTitle(s string) string {
	s = cleanHTMLText(s)
	// Strip common metadata decorations after normalizing punctuation anyway;
	// brackets remain content so Live/Remix versions never accidentally match.
	return normalizeText(s)
}

func artistTokens(s string) []string {
	s = cleanHTMLText(s)
	repl := strings.NewReplacer(
		"，", "/", ",", "/", "、", "/", "&", "/", "＆", "/", "／", "/",
		"feat.", "/", "feat", "/", "ft.", "/", "ft", "/", " with ", "/", " x ", "/",
	)
	s = repl.Replace(strings.ToLower(s))
	parts := strings.Split(s, "/")
	seen := map[string]bool{}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		// Drop parenthesised romanizations e.g. 周杰伦 (Jay Chou).
		for {
			l := strings.IndexAny(p, "（(")
			r := strings.IndexAny(p, "）)")
			if l >= 0 && r > l {
				p = p[:l] + p[r+1:]
				continue
			}
			break
		}
		n := normalizeText(p)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func sameArtistSet(a, b string) bool {
	ta, tb := artistTokens(a), artistTokens(b)
	if len(ta) == 0 || len(tb) == 0 || len(ta) != len(tb) {
		return false
	}
	for i := range ta {
		if ta[i] != tb[i] {
			return false
		}
	}
	return true
}

func sameTitle(a, b string) bool {
	na, nb := normalizeTitle(a), normalizeTitle(b)
	return na != "" && na == nb
}

func parseAnyInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err == nil {
			return n, true
		}
		f, err := x.Float64()
		if err == nil {
			return int64(f), true
		}
	case float64:
		return int64(x), true
	case string:
		x = strings.TrimSpace(x)
		if x == "" {
			return 0, false
		}
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return int64(f), true
		}
	}
	return 0, false
}

var (
	clientHTTP = &http.Client{Timeout: 12 * time.Second}
)

func getJSON(ctx context.Context, rawURL string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := clientHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errHTTPStatus(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	return dec.Decode(out)
}

type httpStatusError int

func (e httpStatusError) Error() string { return "http status " + strconv.Itoa(int(e)) }
func errHTTPStatus(code int) error      { return httpStatusError(code) }

// LookupKugouByMeta finds the exact same recording on Kugou (same normalized
// title, same artist set, duration within 8s when both known) and reads its
// public climax_info. It is intentionally strict: no fuzzy title/artist match.
func LookupKugouByMeta(ctx context.Context, title, artist string, durationMs int64) (Point, bool) {
	title = strings.TrimSpace(title)
	artist = strings.TrimSpace(artist)
	if normalizeTitle(title) == "" || len(artistTokens(artist)) == 0 {
		return Point{}, false
	}
	mainArtist := artist
	if parts := strings.Split(artist, "/"); len(parts) > 0 {
		mainArtist = parts[0]
	}
	params := url.Values{}
	params.Set("keyword", title+" "+cleanHTMLText(mainArtist))
	params.Set("page", "1")
	params.Set("pagesize", "20")
	params.Set("userid", "-1")
	params.Set("clientver", "2000")
	params.Set("platform", "WebFilter")
	params.Set("tag", "em")
	params.Set("filter", "2")
	params.Set("iscorrection", "1")
	params.Set("privilege_filter", "0")
	params.Set("filter_ver", "2")
	params.Set("appid", "1014")
	searchURL := "https://songsearch.kugou.com/song_search_v2?" + params.Encode()
	var searchResp struct {
		Data struct {
			Lists []map[string]any `json:"lists"`
		} `json:"data"`
	}
	headers := map[string]string{
		"Referer":    "https://www.kugou.com/",
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36",
	}
	if err := getJSON(ctx, searchURL, headers, &searchResp); err != nil {
		return Point{}, false
	}
	bestHash := ""
	bestDiff := int64(math.MaxInt64)
	for _, item := range searchResp.Data.Lists {
		rawTitle, _ := item["SongName"].(string)
		rawArtist, _ := item["SingerName"].(string)
		if !sameTitle(rawTitle, title) || !sameArtistSet(rawArtist, artist) {
			continue
		}
		hash, _ := item["FileHash"].(string)
		hash = strings.TrimSpace(hash)
		if len(hash) != 32 {
			continue
		}
		durSec, _ := parseAnyInt64(item["Duration"])
		candMs := durSec * 1000
		diff := int64(9000)
		if durationMs > 0 && candMs > 0 {
			diff = candMs - durationMs
			if diff < 0 {
				diff = -diff
			}
			if diff > 8000 {
				continue
			}
		}
		if diff < bestDiff {
			bestDiff = diff
			bestHash = hash
		}
	}
	if bestHash == "" {
		return Point{}, false
	}
	infoURL := "https://m.kugou.com/app/i/getSongInfo.php?cmd=playInfo&hash=" + url.QueryEscape(bestHash)
	var infoResp struct {
		ClimaxInfo map[string]any `json:"climax_info"`
	}
	infoHeaders := map[string]string{
		"Referer":    "https://www.kugou.com/",
		"User-Agent": "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/124.0 Mobile Safari/537.36",
	}
	if err := getJSON(ctx, infoURL, infoHeaders, &infoResp); err != nil || infoResp.ClimaxInfo == nil {
		return Point{}, false
	}
	start, ok1 := parseAnyInt64(infoResp.ClimaxInfo["start_time"])
	end, ok2 := parseAnyInt64(infoResp.ClimaxInfo["end_time"])
	if !ok1 || !ok2 || start <= 0 || end <= start {
		return Point{}, false
	}
	return Point{StartMs: start, EndMs: end}, true
}
