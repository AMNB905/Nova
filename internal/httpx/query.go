package httpx

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// Q returns the trimmed query parameter.
func Q(r *http.Request, name string) string {
	return strings.TrimSpace(r.URL.Query().Get(name))
}

// QDefault returns the trimmed query parameter or def when absent.
func QDefault(r *http.Request, name, def string) string {
	if v, ok := r.URL.Query()[name]; ok && len(v) > 0 {
		return strings.TrimSpace(v[0])
	}
	return def
}

// Int parses an integer query parameter, returning def on failure.
func Int(r *http.Request, name string, def int) int {
	v := Q(r, name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// Int64 parses an int64 query parameter, returning def on failure.
func Int64(r *http.Request, name string, def int64) int64 {
	v := Q(r, name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return n
}

// BoolInt reports whether an integer-like query parameter is non-zero.
func BoolInt(r *http.Request, name string) bool {
	return Int(r, name, 0) != 0
}

// Clamp bounds n into [lo, hi].
func Clamp(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// JSONBody decodes the cached request body into v. It returns false when the
// body is empty or not valid JSON (matching PHP's jsonBody returning []).
func JSONBody(r *http.Request, v any) bool {
	b := Body(r)
	if len(b) == 0 {
		return false
	}
	return json.Unmarshal(b, v) == nil
}

// RawBody returns the cached request body (empty if none).
func RawBody(r *http.Request) []byte {
	if b := Body(r); b != nil {
		return b
	}
	return []byte{}
}
