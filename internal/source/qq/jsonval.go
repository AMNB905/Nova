package qq

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

// The QQ upstream is a PHP json_decode/json_encode pipeline. PHP preserves
// associative-array insertion order, so pass-through payloads (for example the
// MV categories) must keep the upstream key order to stay byte-compatible.
// OObj/OArr implement that ordered tree; primitives stay Go-native
// (string/bool/json.Number/nil).

// OObj is an insertion-ordered JSON object.
type OObj struct {
	keys []string
	vals map[string]any
}

func newOObj() *OObj { return &OObj{vals: make(map[string]any, 8)} }

// objOf builds an ordered object from alternating key/value arguments.
func objOf(pairs ...any) *OObj {
	o := newOObj()
	for i := 0; i+1 < len(pairs); i += 2 {
		k, ok := pairs[i].(string)
		if !ok {
			continue
		}
		o.set(k, pairs[i+1])
	}
	return o
}

func (o *OObj) set(k string, v any) *OObj {
	if o == nil {
		return nil
	}
	if o.vals == nil {
		o.vals = make(map[string]any, 8)
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

func (o *OObj) get(k string) any {
	if o == nil {
		return nil
	}
	return o.vals[k]
}

func (o *OObj) has(k string) bool {
	if o == nil {
		return false
	}
	_, ok := o.vals[k]
	return ok
}

func (o *OObj) length() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

func (o *OObj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSONString(&b, k)
		b.WriteByte(':')
		appendJSON(&b, o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// OArr is a JSON array of ordered values.
type OArr struct {
	items []any
}

func (a *OArr) length() int {
	if a == nil {
		return 0
	}
	return len(a.items)
}

func (a *OArr) append(v ...any) *OArr {
	a.items = append(a.items, v...)
	return a
}

func (a *OArr) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, it := range a.items {
		if i > 0 {
			b.WriteByte(',')
		}
		appendJSON(&b, it)
	}
	b.WriteByte(']')
	return b.Bytes(), nil
}

func arrOf(items ...any) *OArr { return &OArr{items: items} }

// maybeArr mirrors PHP json_encode of an empty array: [] instead of {}.
type maybeArr struct{ o *OObj }

func (m maybeArr) MarshalJSON() ([]byte, error) {
	if m.o == nil || m.o.length() == 0 {
		return []byte("[]"), nil
	}
	return m.o.MarshalJSON()
}

// phpFloat reproduces PHP's json_encode float formatting (8 -> 8.0).
type phpFloat float64

func (f phpFloat) MarshalJSON() ([]byte, error) {
	return []byte(phpFloatString(float64(f))), nil
}

func phpFloatString(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "0"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func writeJSONString(b *bytes.Buffer, s string) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		b.WriteString(`""`)
		return
	}
	b.Write(bytes.TrimRight(tmp.Bytes(), "\n"))
}

func marshalNoEscape(v any) ([]byte, error) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(tmp.Bytes(), "\n"), nil
}

func appendJSON(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case string:
		writeJSONString(b, x)
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(string(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int32:
		b.WriteString(strconv.FormatInt(int64(x), 10))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		b.WriteString(phpFloatString(x))
	case json.Marshaler:
		raw, err := x.MarshalJSON()
		if err != nil {
			b.WriteString("null")
			return
		}
		b.Write(raw)
	default:
		raw, err := marshalNoEscape(v)
		if err != nil {
			b.WriteString("null")
			return
		}
		b.Write(raw)
	}
}

// parseJSON decodes an upstream body preserving object key order. It only
// fails on malformed JSON, matching PHP json_decode returning null.
func parseJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := parseJSONValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after json value")
	}
	return v, nil
}

func parseJSONValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	switch delim {
	case '{':
		o := newOObj()
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, _ := kt.(string)
			v, err := parseJSONValue(dec)
			if err != nil {
				return nil, err
			}
			o.set(k, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return o, nil
	case '[':
		a := &OArr{}
		for dec.More() {
			v, err := parseJSONValue(dec)
			if err != nil {
				return nil, err
			}
			a.items = append(a.items, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return a, nil
	}
	return nil, errors.New("unexpected json delimiter")
}

/* ---------- PHP cast helpers ---------- */

func jstr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "1"
		}
		return ""
	case json.Number:
		s := string(x)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return strconv.FormatInt(i, 10)
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return strconv.FormatFloat(f, 'g', -1, 64)
		}
		return s
	default:
		return ""
	}
}

func jint(v any) int64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case json.Number:
		s := string(x)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(f)
		}
		return 0
	case string:
		return phpLeadingInt(x)
	default:
		return 0
	}
}

func jfloat(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case json.Number:
		f, _ := strconv.ParseFloat(string(x), 64)
		return f
	case string:
		return phpLeadingFloat(x)
	default:
		return 0
	}
}

func phpLeadingInt(s string) int64 {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0
	}
	if i, err := strconv.ParseInt(t, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		return int64(f)
	}
	// leading numeric prefix, e.g. "12abc"
	end := 0
	if end < len(t) && (t[end] == '+' || t[end] == '-') {
		end++
	}
	digits := end
	for end < len(t) && t[end] >= '0' && t[end] <= '9' {
		end++
	}
	if end == digits {
		return 0
	}
	n, err := strconv.ParseInt(t[:end], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func phpLeadingFloat(s string) float64 {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil {
		return f
	}
	end := 0
	if end < len(t) && (t[end] == '+' || t[end] == '-') {
		end++
	}
	for end < len(t) && ((t[end] >= '0' && t[end] <= '9') || t[end] == '.') {
		end++
	}
	if end > 0 {
		if f, err := strconv.ParseFloat(t[:end], 64); err == nil {
			return f
		}
	}
	return 0
}

// jempty mirrors PHP empty().
func jempty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case string:
		return x == "" || x == "0"
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return err == nil && f == 0
	case *OArr:
		return x.length() == 0
	case *OObj:
		return x.length() == 0
	}
	return false
}

func jisset(v any) bool { return v != nil }

func jissetDefault(v any, def any) any {
	if v == nil {
		return def
	}
	return v
}

// jloose1 is PHP's loose `== 1` comparison.
func jloose1(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case json.Number:
		f, _ := strconv.ParseFloat(string(x), 64)
		return f == 1
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return false
		}
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return f == 1
		}
		return false
	}
	return false
}

func jobj(v any) *OObj {
	if o, ok := v.(*OObj); ok {
		return o
	}
	return nil
}

func jarr(v any) []any {
	if a, ok := v.(*OArr); ok {
		return a.items
	}
	return nil
}

func jtrim(v any) string { return strings.TrimSpace(jstr(v)) }

// phpVarExport approximates PHP var_export output for scalar values (used in a
// few upstream error messages).
func phpVarExport(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return "'" + x + "'"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return string(x)
	}
	return jstr(v)
}
