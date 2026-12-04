package httpx

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
)

const (
	// HeaderCachePolicy mirrors common.php's jsonOut: dynamic responses must
	// never be cached by CDNs.
	corsHeaders = "Content-Type, X-Token, Authorization, X-Upload-Token, X-Am-App, X-Am-Ticket, X-Am-Ts, X-Am-Nonce, X-Am-Sign"
)

func setCommon(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", corsHeaders)
	h.Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
}

// JSON writes v as JSON with the given HTTP status.
func JSON(w http.ResponseWriter, status int, v any) {
	setCommon(w)
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// RawJSON writes pre-encoded JSON.
func RawJSON(w http.ResponseWriter, status int, body []byte) {
	setCommon(w)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// Envelope matches the two response styles used by the PHP modules:
//
//	{"code":0,"data":...}    (qq, wy, sy, accounts)
//	{"code":200,"data":...}  (qs, bd)
type Envelope struct {
	Code int `json:"code"`
	Data any `json:"data"`
}

// ExtraEnvelope is for responses such as recognize that carry an optional msg
// alongside data.
type ExtraEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg,omitempty"`
	Data any    `json:"data"`
}

// ErrEnvelope is the {"code":code,"msg":msg} error shape.
type ErrEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

func OK0(w http.ResponseWriter, data any) {
	JSON(w, http.StatusOK, Envelope{Code: 0, Data: data})
}

func OK200(w http.ResponseWriter, data any) {
	JSON(w, http.StatusOK, Envelope{Code: 200, Data: data})
}

// Fail writes {"code":code,"msg":msg}. HTTP status follows the PHP behaviour
// (code == 200 stays 200, everything else uses the code itself).
func Fail(w http.ResponseWriter, code int, msg string) {
	status := code
	if code == 0 || status < 100 || status > 599 {
		status = http.StatusBadRequest
	}
	JSON(w, status, ErrEnvelope{Code: code, Msg: msg})
}

func FailStatus(w http.ResponseWriter, status, code int, msg string) {
	JSON(w, status, ErrEnvelope{Code: code, Msg: msg})
}

type bodyKey struct{}

// WithBodyValue stores the raw body in a context.
func WithBodyValue(ctx context.Context, body []byte) context.Context {
	return context.WithValue(ctx, bodyKey{}, body)
}

// WithBody stores the request body for later handlers/middlewares.
func WithBody(r *http.Request, body []byte) *http.Request {
	return r.WithContext(WithBodyValue(r.Context(), body))
}

func Body(r *http.Request) []byte {
	if b, ok := r.Context().Value(bodyKey{}).([]byte); ok {
		return b
	}
	return nil
}

// ReadAndCacheBody reads up to max bytes and returns a request whose body is
// still readable via Body(r) and r.Body.
func ReadAndCacheBody(r *http.Request, max int64) (*http.Request, []byte, error) {
	if b := Body(r); b != nil {
		return r, b, nil
	}
	defer r.Body.Close()
	var rd io.Reader = r.Body
	if max > 0 {
		rd = io.LimitReader(r.Body, max+1)
	}
	b, err := io.ReadAll(rd)
	if err != nil {
		return r, nil, err
	}
	if max > 0 && int64(len(b)) > max {
		return r, nil, ErrBodyTooLarge
	}
	return WithBody(r, b), b, nil
}

var ErrBodyTooLarge = &bodyTooLargeError{}

type bodyTooLargeError struct{}

func (*bodyTooLargeError) Error() string { return "request body too large" }

// ClientIP follows security/Security.php::sec_ip.
func ClientIP(r *http.Request) string {
	candidates := make([]string, 0, 3)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		candidates = append(candidates, strings.TrimSpace(strings.Split(xff, ",")[0]))
	}
	if xr := r.Header.Get("X-Real-IP"); xr != "" {
		candidates = append(candidates, strings.TrimSpace(xr))
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if host != "" {
		candidates = append(candidates, host)
	}
	for _, ip := range candidates {
		if ip != "" && net.ParseIP(ip) != nil {
			return ip
		}
	}
	return "0.0.0.0"
}

// IsPrefixPath reports whether path equals prefix or starts with prefix+"/".
func IsPrefixPath(path, prefix string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}
