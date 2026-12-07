package cache

import (
	"bytes"
	"context"
	"mime"
	"net/http"
	"strings"
	"time"
)

// Capture up to 1 MiB for uncached responses while limiting peak memory. Results
// above the normal 64 KiB cache limit are returned to callers but never stored.
const maxCapturedResponseBytes = 1 << 20

const uncacheableHeader = "X-Internal-Result-Cache"

// DisableResultCache marks a JSON response to be returned normally but not stored.
func DisableResultCache(w http.ResponseWriter) {
	w.Header().Set(uncacheableHeader, "no")
}

type cachedHTTPResult struct {
	Status    int         `json:"status"`
	Header    http.Header `json:"header"`
	Body      []byte      `json:"body"`
	Cacheable bool        `json:"cacheable"`
	Overflow  bool        `json:"overflow,omitempty"`
}

// ServeJSONResult executes load on a miss and stores only successful JSON
// responses. The captured response is bounded; large responses are returned to
// the caller without caching when they fit the bounded capture.
func ServeJSONResult(ctx context.Context, kv KV, key string, ttl time.Duration, w http.ResponseWriter, load func(context.Context, http.ResponseWriter)) {
	var leaderCapture *responseCapture
	result, err := DoJSON(ctx, kv, key, ttl, func(loadCtx context.Context) (cachedHTTPResult, error) {
		capture := &responseCapture{header: make(http.Header), parent: w, requestCtx: ctx}
		leaderCapture = capture
		load(loadCtx, capture)
		if capture.overflow {
			return cachedHTTPResult{Overflow: true}, nil
		}
		status := capture.status
		if status == 0 {
			status = http.StatusOK
		}
		headers := selectedHeaders(capture.header)
		body := capture.body.Bytes()
		_, explicitlyUncacheable := capture.header[http.CanonicalHeaderKey(uncacheableHeader)]
		return cachedHTTPResult{
			Status:    status,
			Header:    headers,
			Body:      append([]byte(nil), body...),
			Cacheable: status == http.StatusOK && !explicitlyUncacheable && len(body) > 0 && len(body) <= maxResultBytes && isJSON(capture.header.Get("Content-Type")),
			Overflow:  false,
		}, nil
	}, func(value cachedHTTPResult) bool {
		return value.Cacheable && !value.Overflow
	})
	if err != nil {
		if ctx.Err() == nil {
			http.Error(w, "cache response failed", http.StatusInternalServerError)
		}
		return
	}
	if result.Overflow {
		if leaderCapture != nil && leaderCapture.streamed || ctx.Err() != nil {
			return
		}
		load(ctx, w)
		return
	}
	copyResponse(w, result.Status, result.Header, result.Body)
}

type responseCapture struct {
	header     http.Header
	body       bytes.Buffer
	status     int
	overflow   bool
	parent     http.ResponseWriter
	requestCtx context.Context
	streamed   bool
}

func (c *responseCapture) Header() http.Header { return c.header }

func (c *responseCapture) WriteHeader(status int) {
	if c.status != 0 {
		return
	}
	c.status = status
	if c.overflow && c.parent != nil {
		copyHeaders(c.parent.Header(), c.header)
		c.parent.WriteHeader(status)
	}
}

func (c *responseCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.overflow {
		if c.parent != nil {
			return c.parent.Write(p)
		}
		return len(p), nil
	}
	remaining := maxCapturedResponseBytes - c.body.Len()
	if len(p) > remaining {
		c.overflow = true
		if c.parent != nil && c.requestCtx != nil && c.requestCtx.Err() == nil {
			copyHeaders(c.parent.Header(), c.header)
			c.parent.WriteHeader(c.status)
			if _, err := c.parent.Write(c.body.Bytes()); err != nil {
				return 0, err
			}
			c.body.Reset()
			c.streamed = true
			return c.parent.Write(p)
		}
		return len(p), nil
	}
	return c.body.Write(p)
}

func isJSON(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"))
}

func selectedHeaders(source http.Header) http.Header {
	headers := make(http.Header)
	for _, name := range []string{"Content-Type", "Cache-Control", "Pragma", "X-Content-Type-Options", "Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers", "Access-Control-Allow-Credentials", "Vary"} {
		for _, value := range source.Values(name) {
			headers.Add(name, value)
		}
	}
	return headers
}

func copyHeaders(target, source http.Header) {
	for name, values := range source {
		target.Del(name)
		for _, value := range values {
			target.Add(name, value)
		}
	}
}

func copyResponse(w http.ResponseWriter, status int, headers http.Header, body []byte) {
	for name, values := range selectedHeaders(headers) {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
