package qq

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

const (
	uaIPhone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 9_1 like Mac OS X) AppleWebKit/601.1.46 (KHTML, like Gecko) Version/9.0 Mobile/13B143 Safari/601.1"
	uaPC      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36"
	uaDefault = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36"
)

// server holds the shared dependencies; one instance serves every request and
// is safe for concurrent use. Immutable data (the player page) is read once.
type server struct {
	d *deps.Deps

	pageOnce sync.Once
	pageHTML []byte
	pageOK   bool

	// mediaMid 缓存 songmid → file.media_mid（legacy vkey 的 filename 必须用它）。
	mediaMid sync.Map
}

// chinaIPPrefixes mirrors Http::randomChinaIP prefixes.
var chinaIPPrefixes = [][2]int{
	{116, 255}, {116, 228}, {218, 192}, {124, 0}, {14, 132},
	{183, 14}, {58, 14}, {113, 116}, {120, 230},
}

func randomChinaIP() string {
	p := chinaIPPrefixes[rand.Intn(len(chinaIPPrefixes))]
	return fmt.Sprintf("%d.%d.%d.%d", p[0], p[1], rand.Intn(254)+1, rand.Intn(254)+1)
}

// rawURLEncode is PHP rawurlencode (space as %20, not +).
func rawURLEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// urlEnc builds a query string from alternating key/value args in PHP order.
func urlEnc(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(rawURLEncode(pairs[i]))
		b.WriteByte('=')
		b.WriteString(rawURLEncode(pairs[i+1]))
	}
	return b.String()
}

// do performs the upstream call and returns the response even for non-2xx
// statuses (login flows need the headers/body of those).
func (s *server) do(ctx context.Context, method, target string, body []byte, headers map[string]string, noRandomIP bool, timeout time.Duration, noRedirect bool) (*upstream.Response, error) {
	hdr := make(map[string]string, len(headers)+3)
	for k, v := range headers {
		hdr[k] = v
	}
	if _, ok := hdr["User-Agent"]; !ok {
		hdr["User-Agent"] = uaDefault
	}
	if !noRandomIP {
		ip := randomChinaIP()
		hdr["X-Forwarded-For"] = ip
		hdr["X-Real-IP"] = ip
	}
	resp, err := s.d.Up.DoRetry(ctx, upstream.Request{
		Method:     method,
		URL:        target,
		Body:       body,
		Headers:    hdr,
		Timeout:    timeout,
		NoRedirect: noRedirect,
	})
	if err != nil {
		return nil, fmt.Errorf("http request failed: %v", err)
	}
	return resp, nil
}

// fetch mirrors Http::get / Http::post: it requires HTTP 200 and returns the
// body, otherwise a "http request failed: status N" error like PHP.
func (s *server) fetch(ctx context.Context, method, target string, body []byte, headers map[string]string, noRandomIP bool) ([]byte, error) {
	resp, err := s.do(ctx, method, target, body, headers, noRandomIP, 0, false)
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 {
		return nil, fmt.Errorf("http request failed: status %d", resp.Status)
	}
	return resp.Body, nil
}

func (s *server) get(ctx context.Context, target string, headers map[string]string) ([]byte, error) {
	return s.fetch(ctx, "GET", target, nil, headers, false)
}

func (s *server) post(ctx context.Context, target string, body []byte, headers map[string]string) ([]byte, error) {
	return s.fetch(ctx, "POST", target, body, headers, false)
}

// cookieText returns the configured QQ cookie for this request.
func (s *server) cookieText(ctx context.Context) string {
	if snapshot, ok := ctx.Value(cachedCookieKey{}).(string); ok {
		return snapshot
	}
	if s.d.Cookies == nil {
		return ""
	}
	return s.d.Cookies.Get(ctx, cookie.QQ)
}

// decodeObj parses a body; ok is false only for malformed JSON (PHP null).
func decodeObj(body []byte) (*OObj, bool) {
	v, err := parseJSON(body)
	if err != nil {
		return nil, false
	}
	if o := jobj(v); o != nil {
		return o, true
	}
	return newOObj(), true
}

func jsonBody(v any) []byte {
	b, err := marshalNoEscape(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}
