package kg

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func md5Bytes(value string) []byte {
	sum := md5.Sum([]byte(value))
	return sum[:]
}

func md5HexText(value string) string {
	return hex.EncodeToString(md5Bytes(value))
}

// stablePlatformID mirrors stablePlatformId(value) = md5(value).take(15) as a decimal long.
func stablePlatformID(value string) string {
	h := md5HexText(value)
	if len(h) > 15 {
		h = h[:15]
	}
	n, err := strconv.ParseUint(h, 16, 64)
	if err != nil {
		return "0"
	}
	return strconv.FormatUint(n, 10)
}

// stableSha256ID mirrors stableSha256Id: first 8 bytes big-endian masked to positive int64.
func stableSha256ID(value string) string {
	sum := sha256.Sum256([]byte(value))
	n := binary.BigEndian.Uint64(sum[:8]) & 0x7fffffffffffffff
	return strconv.FormatUint(n, 10)
}

func asObj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asArr(v any) []any {
	a, _ := v.([]any)
	return a
}

func objAt(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	return asObj(m[key])
}

func arrAt(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	return asArr(m[key])
}

// scalarText converts a decoded JSON primitive to its string form, mirroring
// JsonPrimitive.contentOrNull. JSON null is absent.
func scalarText(v any) (string, bool) {
	switch t := v.(type) {
	case nil:
		return "", false
	case string:
		return t, true
	case float64:
		if t == float64(int64(t)) && t < 1e15 && t > -1e15 {
			return strconv.FormatInt(int64(t), 10), true
		}
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case json.Number:
		return t.String(), true
	case bool:
		if t {
			return "true", true
		}
		return "false", true
	default:
		return "", false
	}
}

// jText mirrors JsonObject.text(key): raw content or "".
func jText(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := scalarText(m[key])
	return s
}

// jFirstText mirrors firstText(vararg keys): trimmed, first non-blank.
func jFirstText(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := scalarText(m[k]); ok {
			s = strings.TrimSpace(s)
			if s != "" {
				return s
			}
		}
	}
	return ""
}

// jLong mirrors JsonPrimitive.longOrNull: numeric value or numeric string.
func jLong(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	return scalarLong(m[key])
}

func scalarLong(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int64:
		return t, true
	case int:
		return int64(t), true
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n, true
		}
		if f, err := t.Float64(); err == nil {
			return int64(f), true
		}
		return 0, false
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(f), true
		}
		return 0, false
	default:
		return 0, false
	}
}

// jFirstLong mirrors firstLong(vararg keys).
func jFirstLong(m map[string]any, keys ...string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range keys {
		if n, ok := scalarLong(m[k]); ok {
			return n, true
		}
	}
	return 0, false
}

// jInt mirrors kgInt/toIntOrNull on firstText.
func jInt(m map[string]any, keys ...string) (int, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range keys {
		if s, ok := scalarText(m[k]); ok {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if n, err := strconv.Atoi(s); err == nil {
				return n, true
			}
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return int(f), true
			}
		}
	}
	return 0, false
}

// jNumberOf mirrors numberOf(vararg keys): first int or 0.
func jNumberOf(m map[string]any, keys ...string) int {
	if n, ok := jInt(m, keys...); ok {
		return n
	}
	return 0
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// findTextIn mirrors findText(element, keys): depth-first search for first
// non-blank primitive value under any of keys.
func findTextIn(el any, keys ...string) string {
	switch t := el.(type) {
	case map[string]any:
		for _, key := range keys {
			if s, ok := scalarText(t[key]); ok && s != "" {
				return s
			}
		}
		for _, k := range sortedKeys(t) {
			if s := findTextIn(t[k], keys...); s != "" {
				return s
			}
		}
	case []any:
		for _, child := range t {
			if s := findTextIn(child, keys...); s != "" {
				return s
			}
		}
	}
	return ""
}

// findLongIn mirrors findLong(element, keys).
func findLongIn(el any, keys ...string) (int64, bool) {
	switch t := el.(type) {
	case map[string]any:
		for _, key := range keys {
			if n, ok := scalarLong(t[key]); ok {
				return n, true
			}
		}
		for _, k := range sortedKeys(t) {
			if n, ok := findLongIn(t[k], keys...); ok {
				return n, true
			}
		}
	case []any:
		for _, child := range t {
			if n, ok := findLongIn(child, keys...); ok {
				return n, true
			}
		}
	}
	return 0, false
}

// findMaxLongIn mirrors findMaxLong(element, keys).
func findMaxLongIn(el any, keys ...string) (int64, bool) {
	var values []int64
	var visit func(v any)
	visit = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for _, key := range keys {
				if n, ok := scalarLong(t[key]); ok {
					values = append(values, n)
				}
			}
			for _, k := range sortedKeys(t) {
				visit(t[k])
			}
		case []any:
			for _, child := range t {
				visit(child)
			}
		}
	}
	visit(el)
	if len(values) == 0 {
		return 0, false
	}
	max := values[0]
	for _, n := range values[1:] {
		if n > max {
			max = n
		}
	}
	return max, true
}

// findFirstArrayIn mirrors findFirstArray(element, keys): first non-empty array
// under any of keys in value order; recursion visits children in stable order.
func findFirstArrayIn(el any, keys ...string) []any {
	switch t := el.(type) {
	case map[string]any:
		for _, key := range keys {
			if arr := asArr(t[key]); len(arr) > 0 {
				return arr
			}
		}
		for _, k := range sortedKeys(t) {
			if arr := findFirstArrayIn(t[k], keys...); len(arr) > 0 {
				return arr
			}
		}
	case []any:
		for _, child := range t {
			if arr := findFirstArrayIn(child, keys...); len(arr) > 0 {
				return arr
			}
		}
	}
	return nil
}

func containsExactText(el any, target string) bool {
	if target == "" {
		return false
	}
	switch t := el.(type) {
	case map[string]any:
		for k, v := range t {
			if k == target || containsExactText(v, target) {
				return true
			}
		}
	case []any:
		for _, v := range t {
			if containsExactText(v, target) {
				return true
			}
		}
	default:
		if s, ok := scalarText(t); ok && s == target {
			return true
		}
	}
	return false
}

var audioFileExtension = regexp.MustCompile(`(?i)\.(mp3|flac|wav|aac|m4a|ogg|opus|ape|wma)\s*$`)

// stripAudioFileExtension removes trailing audio extensions from file-name titles.
func stripAudioFileExtension(value string) string {
	trimmed := strings.TrimSpace(value)
	out := strings.TrimSpace(audioFileExtension.ReplaceAllString(trimmed, ""))
	if out == "" {
		return trimmed
	}
	return out
}

var (
	kgMusicArtworkSizeRe = regexp.MustCompile(`(/(?:stdmusic|custom|mcommon)/)\d+(/)`)
	kgIconArtworkSizeRe  = regexp.MustCompile(`(/kugouicon/)\d+(/)`)
)

// kugouHDArtwork normalizes a Kugou artwork URL to its highest usable
// resolution. Kugou music image buckets accept 1500px, while the icon bucket
// caps out at 400px (larger sizes return 404).
func kugouHDArtwork(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(v, "//"):
		v = "https:" + v
	case strings.HasPrefix(v, "http://"):
		v = "https://" + strings.TrimPrefix(v, "http://")
	}
	v = strings.ReplaceAll(v, "{size}", "1500")
	v = kgIconArtworkSizeRe.ReplaceAllString(v, "${1}400${2}")
	v = kgMusicArtworkSizeRe.ReplaceAllString(v, "${1}1500${2}")
	return v
}

// normalizeArtwork mirrors normalizeArtwork(value).
func normalizeArtwork(value string) string {
	return kugouHDArtwork(value)
}

var (
	kgLineBreakRegex = regexp.MustCompile(`(?i)<br\s*/?>|</p>`)
	kgHTMLTagRegex   = regexp.MustCompile(`<[^>]*>`)
	kgHashRegex      = regexp.MustCompile(`(?i)^[a-f0-9]{32}$`)
)

// kgClean mirrors kgClean(value): HTML line breaks to newlines, strip tags, decode entities.
func kgClean(value string) string {
	v := kgLineBreakRegex.ReplaceAllString(value, "\n")
	v = kgHTMLTagRegex.ReplaceAllString(v, "")
	replacer := strings.NewReplacer(
		"&amp;", "&", "&quot;", `"`, "&lt;", "<", "&gt;", ">", "&#39;", "'", "&nbsp;", " ",
	)
	v = replacer.Replace(v)
	return strings.TrimSpace(v)
}

// kgNumericID mirrors kgNumericId: positive decimal integer or "".
func kgNumericID(value string) string {
	s := strings.TrimSpace(value)
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

func isValidKugouHash(value string) bool {
	return kgHashRegex.MatchString(value)
}

// kgArtwork mirrors kgArtwork: replace size, upgrade http to https, require https.
func kgArtwork(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	v := kugouHDArtwork(value)
	if strings.HasPrefix(v, "https://") {
		return v
	}
	return ""
}

// cleanKugouText mirrors the search page helper: strip tags and decode &amp; &quot;.
func cleanKugouText(value string) string {
	v := kgHTMLTagRegex.ReplaceAllString(value, "")
	v = strings.ReplaceAll(v, "&amp;", "&")
	v = strings.ReplaceAll(v, "&quot;", `"`)
	return strings.TrimSpace(v)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func splitLimit2(value, sep string) []string {
	parts := strings.SplitN(value, sep, 2)
	return parts
}

func prettyJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func joinComma(values []string) string {
	return strings.Join(values, ",")
}

func jIntOrZero(m map[string]any, keys ...string) int {
	if n, ok := jFirstLong(m, keys...); ok {
		return int(n)
	}
	return 0
}

func jFirstLongOrZero(m map[string]any, keys ...string) int64 {
	if n, ok := jFirstLong(m, keys...); ok {
		return n
	}
	return 0
}
