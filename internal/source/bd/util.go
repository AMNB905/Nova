package bd

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// obj is the loosely typed JSON object used for upstream payloads. Bodies are
// decoded with json.Decoder.UseNumber so that raw pass-through fields keep
// their original JSON representation (matching the Node port, which forwards
// values untouched).
type obj = map[string]any

func asObj(v any) obj {
	m, _ := v.(map[string]any)
	return m
}

func asArr(v any) []any {
	a, _ := v.([]any)
	return a
}

// asString mirrors String(value) for the value kinds produced by encoding/json.
func asString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return string(x)
	case float64:
		return jsNum(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// jsNum formats a number the way JavaScript's String(number) does for the
// ordinary integral values used by the API.
func jsNum(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// jsText mirrors the template-literal stringification used in error messages
// (`${j.msg}`), where a missing value becomes "undefined".
func jsText(v any) string {
	if v == nil {
		return "undefined"
	}
	return asString(v)
}

// jsParseNumber mirrors Number(string): surrounding whitespace is ignored, the
// empty string is zero, and non-finite results are rejected.
func jsParseNumber(s string) (float64, bool) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "\ufeff"))
	if s == "" {
		return 0, true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// jsonNumber mirrors Number(value) for decoded JSON values.
func jsonNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		return jsParseNumber(x)
	}
	return 0, false
}

// jsNumOr0 mirrors `Number(v) || 0`.
func jsNumOr0(v any) float64 {
	if f, ok := jsonNumber(v); ok {
		return f
	}
	return 0
}

// jsNumberAny mirrors `Number(v)`, returning nil (JSON null) for NaN.
func jsNumberAny(v any) any {
	if f, ok := jsonNumber(v); ok {
		return f
	}
	return nil
}

// truthy mirrors JavaScript boolean coercion for decoded JSON values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return true
		}
		return f != 0 && !math.IsNaN(f)
	case float64:
		return x != 0 && !math.IsNaN(x)
	case []any:
		return true
	case map[string]any:
		return true
	}
	return true
}

// firstTruthy mirrors `a || b || fallback`; the last argument is the fallback.
func firstTruthy(vals ...any) any {
	if len(vals) == 0 {
		return nil
	}
	for i := 0; i < len(vals)-1; i++ {
		if truthy(vals[i]) {
			return vals[i]
		}
	}
	return vals[len(vals)-1]
}

// fixHTTPS mirrors `.replace(/^http:/, "https:")`.
func fixHTTPS(s string) string {
	if strings.HasPrefix(s, "http:") {
		return "https:" + s[len("http:"):]
	}
	return s
}

// coverURL mirrors `x?.replace(/^http:/, "https:")`: absent/null yields nil
// (the key disappears from the JSON), while an empty string is preserved.
func coverURL(v any) any {
	if v == nil {
		return nil
	}
	return fixHTTPS(asString(v))
}

// hdCoverURL keeps the absent/null semantics of coverURL while upgrading the
// returned artwork URL to the highest resolution the CDN supports.
func hdCoverURL(v any) any {
	if v == nil {
		return nil
	}
	return bdArtworkURL(asString(v))
}
