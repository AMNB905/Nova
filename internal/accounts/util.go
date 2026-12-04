package accounts

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	isoSecondsLayout = "2006-01-02T15:04:05Z"
	isoOffsetLayout  = "2006-01-02T15:04:05+00:00"
)

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// nowISO mirrors PHP gmdate('c') (UTC with +00:00 offset).
func nowISO() string { return time.Now().UTC().Format(isoOffsetLayout) }

func isoSeconds(t time.Time) string { return t.UTC().Format(isoSecondsLayout) }

func unixNow() int64 { return time.Now().Unix() }

func runeLen(s string) int { return len([]rune(s)) }

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// str casts a JSON value to string the way PHP's (string) cast behaves for the
// scalar shapes found in request payloads.
func str(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return phpString(m[key])
}

func phpString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "1"
		}
		return ""
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	default:
		return ""
	}
}

func intVal(v any) int {
	switch t := v.(type) {
	case nil:
		return 0
	case bool:
		if t {
			return 1
		}
		return 0
	case float64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		i := 0
		if s[0] == '+' || s[0] == '-' {
			i = 1
		}
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i {
			return 0
		}
		n, err := strconv.Atoi(s[:j])
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

func intValOf(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	return intVal(m[key])
}

// boolVal mirrors PHP's (bool) cast for request payload scalars ("0" is false).
func boolVal(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case json.Number:
		f, _ := t.Float64()
		return f != 0
	case string:
		return t != "" && t != "0"
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return false
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asStringSlice(v any) []string {
	var out []string
	for _, item := range asSlice(v) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validURL(s string) bool {
	if s == "" {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return u.Scheme != "" && u.Host != ""
}

func parseLooseTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04",
		"2006-01-02",
		"02/01/2006 15:04:05",
		"01/02/2006 15:04:05",
	}
	for _, layout := range layouts {
		if strings.Contains(layout, "Z07:00") || strings.Contains(layout, "Z") {
			if t, err := time.Parse(layout, raw); err == nil {
				return t, true
			}
			continue
		}
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// normalizeTime mirrors PHP normalizeTime(): numeric input is a millisecond
// timestamp, everything else goes through strtotime; unparseable input is kept.
func normalizeTime(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if digitsOnly(raw) {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return raw
		}
		sec := int64(math.Round(float64(ms) / 1000))
		return time.Unix(sec, 0).UTC().Format(isoSecondsLayout)
	}
	if t, ok := parseLooseTime(raw); ok {
		return t.UTC().Format(isoSecondsLayout)
	}
	return raw
}

// jsonMap decodes a JSON document into a generic map (nil on failure).
func jsonMap(raw []byte) map[string]any {
	var m map[string]any
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func jsonBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
