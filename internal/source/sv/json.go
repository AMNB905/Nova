package sv

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// The PHP parser works on json_decode($s, true) results, i.e. associative
// arrays with dynamic access. This port keeps the same model: upstream JSON is
// decoded into map[string]any / []any with json.Number so ids, cids and
// durations survive a round-trip without float formatting drift.

// decodeStrict decodes s as JSON, accepting only objects and arrays (the PHP
// code treats any scalar as "not an array"). Trailing garbage is rejected like
// json_decode does.
func decodeStrict(s string) any {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil
	}
	switch v.(type) {
	case map[string]any, []any:
		return v
	}
	return nil
}

// jsonDecode mirrors SvParser::jsonDecode: trim, decode, then fall back to the
// first "{" .. last "}" slice.
func jsonDecode(b []byte) any {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	if v := decodeStrict(s); v != nil {
		return v
	}
	if i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}'); i >= 0 && j > i {
		if v := decodeStrict(s[i : j+1]); v != nil {
			return v
		}
	}
	return nil
}

// truthy is PHP's empty() inverted.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != "" && x != "0"
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// asString is PHP's (string) cast for the scalar types that show up here.
func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "1"
		}
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case nil:
		return ""
	}
	return ""
}

// asFloat mirrors is_numeric() + (float) cast.
func asFloat(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0
		}
		return f
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		return f
	}
	return 0
}

// asInt64 mirrors PHP's (int) cast (truncation toward zero).
func asInt64(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
		return 0
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		return int64(f)
	}
	return 0
}

// mget walks nested objects: mget(root, "a", "b") == root['a']['b'].
func mget(root any, path ...string) any {
	cur := root
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[key]
	}
	return cur
}

// mobj returns the nested object or nil.
func mobj(root any, path ...string) map[string]any {
	m, _ := mget(root, path...).(map[string]any)
	return m
}

// mlist returns the nested list or nil.
func mlist(root any, path ...string) []any {
	l, _ := mget(root, path...).([]any)
	return l
}

// firstString returns the first element of a JSON array as a string ("" when
// the array is missing or empty).
func firstString(v any) string {
	l, ok := v.([]any)
	if !ok || len(l) == 0 {
		return ""
	}
	return asString(l[0])
}

// decodeOrderedObject decodes a JSON object keeping the source key order, so
// iteration matches PHP's foreach over an associative array.
func decodeOrderedObject(s string) (map[string]any, []string, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, false
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, nil, false
	}
	out := make(map[string]any, 8)
	order := make([]string, 0, 8)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, ok := kt.(string)
		if !ok {
			return nil, nil, false
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, nil, false
		}
		out[key] = v
		order = append(order, key)
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return nil, nil, false
	}
	return out, order, true
}

// memberObject returns the named member of a top-level JSON object with its key
// order preserved. found is false only when s is not a parseable JSON object;
// when the member is missing or not an object the result is (nil, nil, true).
func memberObject(s, member string) (map[string]any, []string, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, false
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return nil, nil, true
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, _ := kt.(string)
		// InputOffset after a key token points at the ':' that follows it.
		start := dec.InputOffset()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, nil, false
		}
		end := dec.InputOffset()
		if key != member {
			continue
		}
		for start < end && (s[start] == ':' || s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
			start++
		}
		sub := strings.TrimSpace(s[start:end])
		if m, order, ok := decodeOrderedObject(sub); ok {
			return m, order, true
		}
		return nil, nil, true
	}
	return nil, nil, true
}

// orderedOrEmpty decodes s as an ordered object; valid non-object JSON yields
// an empty object, matching the PHP code that only ever inspects string keys.
func orderedOrEmpty(s string) (map[string]any, []string, bool) {
	if m, order, ok := decodeOrderedObject(s); ok {
		return m, order, true
	}
	if jsonDecode([]byte(s)) != nil {
		return map[string]any{}, nil, true
	}
	return nil, nil, false
}

// loaderDataOf reproduces "_ROUTER_DATA 解析失败" vs "item_list 为空":
// the third return is false when the captured text is not valid JSON at all.
func loaderDataOf(text string) (map[string]any, []string, bool) {
	t := strings.TrimSpace(text)
	cands := []string{t}
	if i, j := strings.IndexByte(t, '{'), strings.LastIndexByte(t, '}'); i >= 0 && j > i {
		cands = append(cands, t[i:j+1])
	}
	for _, c := range cands {
		if c == "" || !json.Valid([]byte(c)) {
			continue
		}
		m, order, isObj := memberObject(c, "loaderData")
		if !isObj {
			continue
		}
		if m == nil {
			return map[string]any{}, nil, true
		}
		return m, order, true
	}
	return nil, nil, false
}

// stripslashes mirrors PHP's stripslashes for the escapes it actually handles.
func stripslashes(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			switch n := s[i+1]; n {
			case '\'', '"', '\\':
				b.WriteByte(n)
				i++
				continue
			case '0':
				b.WriteByte(0)
				i++
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

const hexUpper = "0123456789ABCDEF"

// rawurlencode matches PHP's rawurlencode (RFC 3986).
func rawurlencode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexUpper[c>>4])
		b.WriteByte(hexUpper[c&0x0f])
	}
	return b.String()
}
