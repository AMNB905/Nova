package kg

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	kugouLyricsMobileHost    = "https://lyrics.kugou.com"
	kugouLyricsMaxCandidates = 6
	kugouLyricsWebUA         = "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Mobile Safari/537.36"
)

var kugouLyricsHosts = []string{"https://krcs.kugou.com", "https://lyrics.kugou.com"}

// kugouLyricsHashes mirrors kugouLyricsHashes(song).
func kugouLyricsHashes(song *Song) []string {
	var raw []string
	raw = append(raw, song.RemoteID)
	for _, key := range []string{"hash", "file_hash", "hq_hash", "sq_hash", "res_hash", "ogg_320_hash", "ogg_128_hash"} {
		raw = append(raw, song.PlatformData[key])
	}
	seen := map[string]bool{}
	var out []string
	for _, h := range raw {
		h = strings.TrimSpace(h)
		if len(h) != 32 {
			continue
		}
		alnum := true
		for _, r := range h {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
				alnum = false
				break
			}
		}
		if !alnum {
			continue
		}
		upper := strings.ToUpper(h)
		if seen[upper] {
			continue
		}
		seen[upper] = true
		out = append(out, h)
	}
	return out
}

func kugouLyricsSearchURL(host string, song *Song, hash, albumAudioID string, mobile bool) string {
	client := "pc"
	duration := ""
	if mobile {
		client = "mobi"
	} else {
		sec := song.DurationMs / 1000
		if sec < 0 {
			sec = 0
		}
		duration = strconv.FormatInt(sec, 10)
	}
	params := map[string]string{
		"ver":      "1",
		"man":      "yes",
		"client":   client,
		"keyword":  "",
		"duration": duration,
		"hash":     hash,
	}
	if mobile || albumAudioID != "" {
		params["album_audio_id"] = albumAudioID
	}
	return buildURL(host+"/search", params)
}

var (
	krcHeader          = []byte("krc1")
	krcXORKey          = []byte{0x40, 0x47, 0x61, 0x77, 0x5e, 0x32, 0x74, 0x47, 0x51, 0x36, 0x31, 0x2d, 0xce, 0xd2, 0x6e, 0x69}
	krcTimedLine       = regexp.MustCompile(`^\[(\d+),(\d+)](.*)$`)
	krcWordTiming      = regexp.MustCompile(`<\d+,\d+,\d+>`)
	krcLanguage        = regexp.MustCompile(`^\[language:(.+)]$`)
	krcMetadataLine    = regexp.MustCompile(`(?i)^\[(ti|ar|al|by|offset):.*]$`)
	krcWordTimingG     = regexp.MustCompile(`<(\d+),(\d+),\d+>`)
	standardLrcLine    = regexp.MustCompile(`(?m)^\[\d{1,3}:\d{2}(?:[.:]\d{1,3})?]`)
	placeholderPunct   = regexp.MustCompile(`[\s，,。.!！·]+`)
	timedLineStart     = regexp.MustCompile(`^\s*\[(?:\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?|\d+,\d+)]`)
	platformTimingTag  = regexp.MustCompile(`\[(?:\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?|\d+,\d+)]`)
	platformWordTiming = regexp.MustCompile(`[<(]\d+,\d+,\d+[>)]`)
)

var placeholderLyrics = map[string]bool{
	"纯音乐请欣赏":   true,
	"暂无歌词":     true,
	"暂无歌词敬请期待": true,
	"此歌曲为没有填词的纯音乐请您欣赏": true,
	"instrumental": true,
}

func normalizePlaceholderLyric(value string) string {
	return placeholderPunct.ReplaceAllString(strings.ToLower(value), "")
}

// isUsableTimedLyrics rejects non-timed documents and exact placeholder lines.
func isUsableTimedLyrics(value string) bool {
	var contentLines []string
	for _, raw := range strings.Split(value, "\n") {
		if !timedLineStart.MatchString(raw) {
			continue
		}
		tags := platformTimingTag.FindAllStringIndex(raw, -1)
		if len(tags) == 0 {
			continue
		}
		tail := raw[tags[len(tags)-1][1]:]
		tail = platformWordTiming.ReplaceAllString(tail, "")
		tail = strings.TrimSpace(tail)
		if tail != "" {
			contentLines = append(contentLines, tail)
		}
	}
	if len(contentLines) == 0 {
		return false
	}
	distinct := map[string]bool{}
	for _, line := range contentLines {
		n := normalizePlaceholderLyric(line)
		if n == "" {
			continue
		}
		distinct[n] = true
	}
	if len(distinct) == 1 {
		for only := range distinct {
			if placeholderLyrics[only] {
				return false
			}
		}
	}
	return true
}

func isWordTimingLineBody(krcText string) bool {
	for _, raw := range strings.Split(krcText, "\n") {
		line := strings.TrimSpace(raw)
		m := krcTimedLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if krcWordTiming.MatchString(m[3]) {
			return true
		}
	}
	return false
}

func lrcTimestamp(timeMs int64) string {
	minutes := timeMs / 60_000
	seconds := (timeMs % 60_000) / 1_000
	milliseconds := timeMs % 1_000
	return fmt.Sprintf("[%02d:%02d.%03d]", minutes, seconds, milliseconds)
}

func parseKugouTranslations(encoded string) []string {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(decoded))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil
	}
	content := arrAt(root, "content")
	if content == nil {
		return nil
	}
	var translation map[string]any
	for _, item := range content {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := jLong(obj, "type"); ok && t == 1 {
			translation = obj
			break
		}
	}
	if translation == nil {
		return nil
	}
	rows := arrAt(translation, "lyricContent")
	if rows == nil {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		var b strings.Builder
		for _, part := range asArr(row) {
			if s, ok := scalarText(part); ok {
				b.WriteString(s)
			}
		}
		out = append(out, strings.TrimSpace(b.String()))
	}
	return out
}

type kugouTimedLine struct {
	timeMs int64
	text   string
}

// parseKugouKrcText mirrors parseKugouKrcText.
func parseKugouKrcText(krcText string) *Lyrics {
	var timedLines []kugouTimedLine
	var metadata []string
	languagePayload := ""
	for _, raw := range strings.Split(krcText, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if m := krcTimedLine.FindStringSubmatch(line); m != nil {
			timeMs, err := strconv.ParseInt(m[1], 10, 64)
			if err != nil {
				continue
			}
			text := strings.TrimSpace(krcWordTiming.ReplaceAllString(m[3], ""))
			timedLines = append(timedLines, kugouTimedLine{timeMs: timeMs, text: text})
			continue
		}
		if m := krcLanguage.FindStringSubmatch(line); m != nil {
			languagePayload = m[1]
		} else if krcMetadataLine.MatchString(line) {
			metadata = append(metadata, line)
		}
	}
	anyText := false
	for _, l := range timedLines {
		if l.text != "" {
			anyText = true
			break
		}
	}
	if !anyText {
		return nil
	}
	var orig strings.Builder
	for _, m := range metadata {
		orig.WriteString(m)
		orig.WriteByte('\n')
	}
	for _, l := range timedLines {
		orig.WriteString(lrcTimestamp(l.timeMs))
		orig.WriteString(l.text)
		orig.WriteByte('\n')
	}
	originalLrc := strings.TrimRight(orig.String(), " \t\r\n")

	translationLrc := ""
	if languagePayload != "" {
		if translations := parseKugouTranslations(languagePayload); translations != nil && len(translations) == len(timedLines) {
			var tb strings.Builder
			for i, line := range timedLines {
				tr := translations[i]
				if tr != "" && tr != "//" && line.text != "" {
					tb.WriteString(lrcTimestamp(line.timeMs))
					tb.WriteString(tr)
					tb.WriteByte('\n')
				}
			}
			translationLrc = strings.TrimSpace(tb.String())
		}
	}
	payload := &Lyrics{OriginalLrc: originalLrc, TranslationLrc: translationLrc}
	if isWordTimingLineBody(krcText) {
		payload.WordTimedLyrics = krcText
		payload.WordTimingFormat = "KRC"
	}
	return payload
}

// decodeKugouKrcPayload mirrors decodeKugouKrcPayload: base64 -> XOR -> zlib -> KRC text.
func decodeKugouKrcPayload(encodedContent string) *Lyrics {
	raw := strings.TrimSpace(strings.TrimPrefix(encodedContent, "\uFEFF"))
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		return parseKugouKrcText(raw)
	}
	var cleaned strings.Builder
	for _, r := range raw {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		cleaned.WriteRune(r)
	}
	encrypted, err := base64.StdEncoding.DecodeString(cleaned.String())
	if err != nil {
		return nil
	}
	if len(encrypted) <= len(krcHeader) || !bytes.HasPrefix(encrypted, krcHeader) {
		return parseKugouKrcText(strings.TrimPrefix(string(encrypted), "\uFEFF"))
	}
	decoded := make([]byte, len(encrypted))
	copy(decoded, encrypted)
	for i := len(krcHeader); i < len(decoded); i++ {
		decoded[i] ^= krcXORKey[(i-len(krcHeader))%len(krcXORKey)]
	}
	zr, err := zlib.NewReader(bytes.NewReader(decoded[len(krcHeader):]))
	if err != nil {
		return nil
	}
	defer zr.Close()
	text, err := io.ReadAll(io.LimitReader(zr, 8<<20))
	if err != nil {
		return nil
	}
	return parseKugouKrcText(string(text))
}

// decodeKugouLrcPayload mirrors decodeKugouLrcPayload: base64 or plain standard LRC.
func decodeKugouLrcPayload(encodedContent string) *Lyrics {
	raw := strings.TrimSpace(encodedContent)
	if raw == "" {
		return nil
	}
	candidates := []string{}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil {
		candidates = append(candidates, string(decoded))
	}
	candidates = append(candidates, raw)
	for _, c := range candidates {
		lyric := strings.TrimSpace(strings.TrimPrefix(c, "\uFEFF"))
		if standardLrcLine.MatchString(lyric) {
			return &Lyrics{OriginalLrc: lyric}
		}
	}
	return nil
}

// kugouCandidateLess mirrors kugouCandidateComparator.
func kugouCandidateLess(candidates []map[string]any, songDurationMs int64) func(i, j int) bool {
	return func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		durationDiff := func(c map[string]any) int64 {
			if songDurationMs <= 0 {
				return 0
			}
			raw, ok := jLong(c, "duration")
			if !ok {
				return int64(1<<62 - 1)
			}
			ms := raw
			if raw >= 1 && raw <= 9_999 {
				ms = raw * 1000
			}
			d := ms - songDurationMs
			if d < 0 {
				d = -d
			}
			return d
		}
		da, db := durationDiff(a), durationDiff(b)
		if da != db {
			return da < db
		}
		la := strings.TrimSpace(jText(a, "language")) != ""
		lb := strings.TrimSpace(jText(b, "language")) != ""
		if la != lb {
			return la
		}
		pa := strings.Contains(jText(a, "product_from"), "官方")
		pb := strings.Contains(jText(b, "product_from"), "官方")
		if pa != pb {
			return pa
		}
		sa, _ := jLong(a, "score")
		sb, _ := jLong(b, "score")
		return sa > sb
	}
}

func (s *service) lyricsJSON(ctx context.Context, rawURL string) map[string]any {
	headers := map[string]string{
		"User-Agent": kugouLyricsWebUA,
		"Referer":    "https://www.kugou.com/",
	}
	root, err := s.kugouPublicRaw(ctx, rawURL, headers)
	if err != nil {
		return nil
	}
	return root
}

func (s *service) downloadLyricsContent(ctx context.Context, host string, candidate map[string]any, format string, mobile bool) string {
	id, ok := scalarText(candidate["id"])
	if !ok || id == "" {
		id, ok = scalarText(candidate["download_id"])
		if !ok || id == "" {
			return ""
		}
	}
	accessKey, ok := scalarText(candidate["accesskey"])
	if !ok {
		return ""
	}
	client := "pc"
	if mobile {
		client = "android"
	}
	params := map[string]string{
		"ver":       "1",
		"client":    client,
		"id":        id,
		"accesskey": accessKey,
		"fmt":       format,
		"charset":   "utf8",
	}
	root := s.lyricsJSON(ctx, buildURL(host+"/download", params))
	if root == nil {
		return ""
	}
	content, _ := scalarText(root["content"])
	return content
}

func (s *service) lookupLyrics(ctx context.Context, host string, song *Song, hash, albumAudioID string, mobile bool) *Lyrics {
	root := s.lyricsJSON(ctx, kugouLyricsSearchURL(host, song, hash, albumAudioID, mobile))
	if root == nil {
		return nil
	}
	var candidates []map[string]any
	for _, raw := range arrAt(root, "candidates") {
		if obj := asObj(raw); obj != nil {
			candidates = append(candidates, obj)
		}
	}
	sort.SliceStable(candidates, kugouCandidateLess(candidates, song.DurationMs))
	if len(candidates) > kugouLyricsMaxCandidates {
		candidates = candidates[:kugouLyricsMaxCandidates]
	}
	var plainFallback *Lyrics
	for _, candidate := range candidates {
		content := s.downloadLyricsContent(ctx, host, candidate, "krc", mobile)
		if content == "" {
			continue
		}
		payload := decodeKugouKrcPayload(content)
		if payload == nil {
			payload = decodeKugouLrcPayload(content)
		}
		if payload == nil || !isUsableTimedLyrics(payload.OriginalLrc) {
			continue
		}
		if payload.WordTimedLyrics != "" {
			return payload
		}
		if plainFallback == nil {
			plainFallback = payload
		}
	}
	if plainFallback != nil {
		return plainFallback
	}
	for _, candidate := range candidates {
		content := s.downloadLyricsContent(ctx, host, candidate, "lrc", mobile)
		if content == "" {
			continue
		}
		if payload := decodeKugouLrcPayload(content); payload != nil && isUsableTimedLyrics(payload.OriginalLrc) {
			return payload
		}
	}
	return nil
}

// fetchKugouLyrics mirrors KugouLyricsProvider.fetch.
func (s *service) fetchKugouLyrics(ctx context.Context, song *Song) *Lyrics {
	hashes := kugouLyricsHashes(song)
	if len(hashes) == 0 {
		return nil
	}
	var albumAudioIDs []string
	seen := map[string]bool{}
	addAlbumID := func(v string) {
		if seen[v] {
			return
		}
		seen[v] = true
		albumAudioIDs = append(albumAudioIDs, v)
	}
	if v := strings.TrimSpace(song.PlatformData["album_audio_id"]); v != "" {
		addAlbumID(v)
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(song.ID), 10, 64); err == nil && n > 0 {
		addAlbumID(strconv.FormatInt(n, 10))
	}
	addAlbumID("")
	firstAlbumID := albumAudioIDs[0]
	for _, hash := range hashes {
		if payload := s.lookupLyrics(ctx, kugouLyricsMobileHost, song, hash, firstAlbumID, true); payload != nil {
			return payload
		}
		for _, host := range kugouLyricsHosts {
			for _, albumID := range albumAudioIDs {
				if payload := s.lookupLyrics(ctx, host, song, hash, albumID, false); payload != nil {
					return payload
				}
			}
		}
	}
	return nil
}

var _ = time.Now
