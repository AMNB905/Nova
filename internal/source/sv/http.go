package sv

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ammusic/internal/upstream"
)

const (
	// UA strings are byte-identical to SvParser::UA_MOBILE / UA_PC.
	uaMobile = "Mozilla/5.0 (iPhone; CPU iPhone OS 16_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.6 Mobile/15E148 Safari/604.1 Edg/122.0.0.0"
	uaPC     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_14_6) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/94.0.4606.81 Safari/537.36"

	maxRedirects = 8
)

// httpResp is the Go equivalent of the [status, body, headers] tuple the PHP
// helper returns. cookies accumulates every Set-Cookie line seen while
// following redirects (PHP's header callback keeps the last one).
type httpResp struct {
	status  int
	body    string
	header  http.Header
	cookies []string
}

func (r *httpResp) location() string {
	if r == nil || r.header == nil {
		return ""
	}
	return r.header.Get("Location")
}

// fetch ports SvParser::http: default mobile UA + Accept, redirects followed
// manually (headers and cookies are carried across hops like curl does),
// insecure TLS and a per-attempt timeout. A transport error is reported as an
// empty status-0 response (like curl_exec returning false); only cancellation
// of the caller's context is returned as an error.
func (p *parser) fetch(ctx context.Context, rawURL string, headers map[string]string, follow bool, timeout time.Duration, postBody []byte) (*httpResp, error) {
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	fctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	method := http.MethodGet
	var body []byte
	hdr := make(map[string]string, len(headers)+3)
	hdr["User-Agent"] = uaMobile
	hdr["Accept"] = "*/*"
	if postBody != nil {
		method = http.MethodPost
		body = postBody
		hdr["Content-Type"] = "application/json"
	}
	for k, v := range headers {
		hdr[k] = v
	}

	last := &httpResp{status: 0, body: "", header: http.Header{}}
	if p.up == nil {
		return last, nil
	}

	cur := rawURL
	var cookies []string
	for hop := 0; hop <= maxRedirects; hop++ {
		base, err := url.Parse(cur)
		if err != nil {
			return last, nil
		}
		res, err := p.up.Do(fctx, upstream.Request{
			Method:     method,
			URL:        cur,
			Body:       body,
			Headers:    hdr,
			NoRedirect: true,
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return last, nil
		}
		cookies = append(cookies, res.Header.Values("Set-Cookie")...)
		last = &httpResp{
			status:  res.Status,
			body:    string(res.Body),
			header:  res.Header,
			cookies: append([]string(nil), cookies...),
		}
		if !follow || res.Status < 300 || res.Status > 308 {
			return last, nil
		}
		loc := strings.TrimSpace(res.Header.Get("Location"))
		if loc == "" {
			return last, nil
		}
		next, err := base.Parse(loc)
		if err != nil {
			return last, nil
		}
		cur = next.String()
		if (res.Status == http.StatusMovedPermanently || res.Status == http.StatusFound || res.Status == http.StatusSeeOther) &&
			method != http.MethodGet && method != http.MethodHead {
			method = http.MethodGet
			body = nil
			delete(hdr, "Content-Type")
		}
	}
	return last, nil
}
