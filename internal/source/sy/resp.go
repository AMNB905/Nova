package sy

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"ammusic/internal/httpx"
)

// encodePHP mirrors json_encode($v, JSON_UNESCAPED_UNICODE|JSON_UNESCAPED_SLASHES):
// UTF-8 stays raw, "/" stays raw, "<>&" stay raw.
func encodePHP(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// writeQQ is qq_render() in qq_recommend.php: only Content-Type is set and the
// HTTP status stays 200 for every business code.
func writeQQ(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encodePHP(v))
}

// writeNE is json_out() in netease_recommend.php: Content-Type + no-store.
func writeNE(w http.ResponseWriter, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encodePHP(v))
}

// writeCommon is common.php jsonOut(): CORS + no-store, HTTP 200.
func writeCommon(w http.ResponseWriter, v any) {
	httpx.JSON(w, http.StatusOK, v)
}

// ---- PHP-ish scalar casts over decoded JSON -------------------------------

func jmap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func jarr(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

// jstr is PHP's (string) cast for JSON values.
func jstr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "1"
		}
		return ""
	case nil:
		return ""
	}
	return ""
}

// jint is PHP's (int) cast for JSON values.
func jint(v any) int {
	switch t := v.(type) {
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return 0
		}
		return int(t)
	case string:
		s := strings.TrimSpace(t)
		n := 0
		sign := 1
		i := 0
		if strings.HasPrefix(s, "-") {
			sign = -1
			i = 1
		} else if strings.HasPrefix(s, "+") {
			i = 1
		}
		started := false
		for ; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				break
			}
			started = true
			n = n*10 + int(s[i]-'0')
			if n > 1<<53 {
				break
			}
		}
		if !started {
			return 0
		}
		return sign * n
	case bool:
		if t {
			return 1
		}
		return 0
	}
	return 0
}

// jbool is PHP's (bool) cast for JSON values.
func jbool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != "" && t != "0"
	case nil:
		return false
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

func getMap(m map[string]any, key string) map[string]any { return jmap(m[key]) }
func getArr(m map[string]any, key string) []any          { return jarr(m[key]) }
func getStr(m map[string]any, key string) string         { return jstr(m[key]) }
func getInt(m map[string]any, key string) int            { return jint(m[key]) }

// get returns m[key] with a default when absent.
func get(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

// httpGETError keeps the PHP wording "HTTP 401" / "HTTP 403" so qq_fail can map
// the status to code 401 like the original does.
type upstreamStatusError struct {
	status int
	msg    string
}

func (e *upstreamStatusError) Error() string { return e.msg }

func isAuthStatus(msg string) bool {
	return strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403")
}
