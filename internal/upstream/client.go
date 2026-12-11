package upstream

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"ammusic/internal/config"
)

// Client is a shared, pooled upstream HTTP client. One instance is reused for
// all requests so keep-alive connections are actually reused under load.
type Client struct {
	hc               *http.Client
	timeout          time.Duration
	maxResponseBytes int64
}

var ErrResponseTooLarge = fmt.Errorf("upstream response exceeds configured limit")

func New(cfg config.UpstreamConfig) *Client {
	connect := cfg.ConnectTimeout
	if connect <= 0 {
		connect = 5 * time.Second
	}
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	maxIdle := cfg.MaxIdlePerHost
	if maxIdle <= 0 {
		maxIdle = 8
	}
	if maxIdle > 64 {
		maxIdle = 64
	}
	maxConns := cfg.MaxConnsPerHost
	if maxConns <= 0 {
		maxConns = 16
	}
	if maxConns > 128 {
		maxConns = 128
	}
	if maxIdle > maxConns {
		maxIdle = maxConns
	}
	maxResponseBytes := cfg.MaxResponseBytes
	if maxResponseBytes <= 0 {
		maxResponseBytes = 16 << 20
	}
	if maxResponseBytes > 128<<20 {
		maxResponseBytes = 128 << 20
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   connect,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          min(maxIdle*4, 64),
		MaxIdleConnsPerHost:   maxIdle,
		MaxConnsPerHost:       maxConns,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: timeout,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
	}
	return &Client{
		hc: &http.Client{
			Transport: tr,
			Timeout:   timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
		timeout:          timeout,
		maxResponseBytes: maxResponseBytes,
	}
}

func (c *Client) HTTPClient() *http.Client { return c.hc }

type Request struct {
	Method  string
	URL     string
	Body    []byte
	Headers map[string]string
	// Timeout overrides the client default for this request.
	Timeout time.Duration
	// NoRedirect disables following redirects.
	NoRedirect bool
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do executes the request and returns the response. Non-2xx statuses are
// returned to the caller rather than turned into errors so endpoints can map
// upstream codes precisely.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.URL, body)
	if err != nil {
		return nil, err
	}
	for k, v := range r.Headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	hc := c.hc
	if r.Timeout > 0 || r.NoRedirect {
		cp := *c.hc
		if r.Timeout > 0 {
			cp.Timeout = r.Timeout
		}
		if r.NoRedirect {
			cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		}
		hc = &cp
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > c.maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > c.maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

// DoRetry runs Do and repeats the attempt once when the request fails at the
// transport level (dial/TLS/read). Data-centre egress to music.163.com and
// u.y.qq.com drops handshakes intermittently — a single fresh-connection retry
// hides that jitter instead of surfacing it as "搜索失败/无法播放". HTTP status
// errors are never retried: those are answered by the upstream, not the wire.
func (c *Client) DoRetry(ctx context.Context, r Request) (*Response, error) {
	resp, err := c.Do(ctx, r)
	if err == nil {
		return resp, nil
	}
	if ctx.Err() != nil {
		// Caller's deadline or cancellation is gone; another try cannot help.
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, err
	case <-time.After(200 * time.Millisecond):
	}
	return c.Do(ctx, r)
}

// GetJSON GETs url and decodes JSON. It returns an error for non-200.
func (c *Client) GetJSON(ctx context.Context, url string, headers map[string]string, out any) error {
	resp, err := c.Do(ctx, Request{Method: http.MethodGet, URL: url, Headers: headers})
	if err != nil {
		return err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return fmt.Errorf("upstream status %d", resp.Status)
	}
	return json.Unmarshal(resp.Body, out)
}

// PostJSON POSTs raw body and decodes JSON. It returns an error for non-200.
func (c *Client) PostJSON(ctx context.Context, url string, body []byte, headers map[string]string, out any) error {
	resp, err := c.Do(ctx, Request{Method: http.MethodPost, URL: url, Body: body, Headers: headers})
	if err != nil {
		return err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return fmt.Errorf("upstream status %d", resp.Status)
	}
	return json.Unmarshal(resp.Body, out)
}
