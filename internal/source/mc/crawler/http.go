package crawler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Request is the transport-neutral request used by Source implementations.
type Request struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
}

type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	URL        string
}

type HTTPError struct {
	URL        string
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("http %d: %s", e.StatusCode, e.URL)
	}
	return fmt.Sprintf("http %d: %s: %s", e.StatusCode, e.URL, e.Body)
}

type HTTPClientOptions struct {
	Client      *http.Client
	UserAgent   string
	MinInterval time.Duration
	Retries     int
	MaxBody     int64
	Timeout     time.Duration
}

// HTTPClient adds polite per-host pacing, retries for transient failures, and
// a hard response size cap. It is safe to share between all sources.
type HTTPClient struct {
	client      *http.Client
	userAgent   string
	minInterval time.Duration
	retries     int
	maxBody     int64
	limiter     *hostLimiter
}

func NewHTTPClient(opts HTTPClientOptions) *HTTPClient {
	client := opts.Client
	if client == nil {
		jar, _ := cookiejar.New(nil)
		transport := http.DefaultTransport.(*http.Transport).Clone()
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		client = &http.Client{
			Transport: transport,
			Jar:       jar,
			Timeout:   timeout,
		}
	}
	ua := opts.UserAgent
	if strings.TrimSpace(ua) == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
			"(KHTML, like Gecko) Chrome/131.0 Safari/537.36 MediaCrawler/0.1"
	}
	maxBody := opts.MaxBody
	if maxBody <= 0 {
		maxBody = 16 << 20
	}
	retries := opts.Retries
	if retries < 0 {
		retries = 0
	}
	return &HTTPClient{
		client:      client,
		userAgent:   ua,
		minInterval: opts.MinInterval,
		retries:     retries,
		maxBody:     maxBody,
		limiter:     newHostLimiter(opts.MinInterval),
	}
}

// Fetch performs one request with retries and returns the complete body.
// maxBody <= 0 uses the client's MaxBody.
func (c *HTTPClient) Fetch(ctx context.Context, req Request, maxBody int64) (*Response, error) {
	if err := validateHTTPURL(req.URL); err != nil {
		return nil, err
	}
	if maxBody <= 0 {
		maxBody = c.maxBody
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}

	for attempt := 0; ; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, method, req.URL, bytes.NewReader(req.Body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("User-Agent", c.userAgent)
		httpReq.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
		httpReq.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.7")
		for k, v := range req.Headers {
			httpReq.Header.Set(k, v)
		}

		u, _ := url.Parse(req.URL)
		if err := c.limiter.wait(ctx, u.Host); err != nil {
			return nil, err
		}

		resp, err := c.client.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if attempt < c.retries && isTemporaryError(err) {
				if err := sleepContext(ctx, backoff(attempt, nil)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, err
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			if attempt < c.retries {
				delay := backoff(attempt, resp)
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				if err := sleepContext(ctx, delay); err != nil {
					return nil, err
				}
				continue
			}
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return nil, &HTTPError{
				URL:        req.URL,
				StatusCode: resp.StatusCode,
				Body:       truncateString(strings.TrimSpace(string(body)), 512),
			}
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		closeErr := resp.Body.Close()
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if attempt < c.retries && isTemporaryError(readErr) {
				if err := sleepContext(ctx, backoff(attempt, nil)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if int64(len(body)) > maxBody {
			return nil, fmt.Errorf("response body exceeds %d bytes: %s", maxBody, req.URL)
		}
		finalURL := req.URL
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL.String()
		}
		return &Response{
			StatusCode: resp.StatusCode,
			Header:     resp.Header.Clone(),
			Body:       body,
			URL:        finalURL,
		}, nil
	}
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%w: invalid url %q: %v", ErrInvalidArgument, raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: only absolute http(s) urls are supported: %q", ErrInvalidArgument, raw)
	}
	return nil
}

func isTemporaryError(err error) bool {
	// A client-level timeout or socket reset (not the caller's context, which
	// Fetch checks before calling this) is transient and may be retried.
	return !errors.Is(err, context.Canceled)
}

func backoff(attempt int, resp *http.Response) time.Duration {
	if resp != nil {
		if raw := strings.TrimSpace(resp.Header.Get("Retry-After")); raw != "" {
			if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
				return time.Duration(seconds) * time.Second
			}
		}
	}
	delay := 200 * time.Millisecond << minInt(attempt, 4)
	if delay > 5*time.Second {
		delay = 5 * time.Second
	}
	return delay
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func truncateString(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

type hostLimiter struct {
	interval time.Duration
	mu       sync.Mutex
	next     map[string]time.Time
}

func newHostLimiter(interval time.Duration) *hostLimiter {
	return &hostLimiter{interval: interval, next: make(map[string]time.Time)}
}

func (l *hostLimiter) wait(ctx context.Context, host string) error {
	if l.interval <= 0 {
		return nil
	}
	l.mu.Lock()
	now := time.Now()
	at := l.next[host]
	if at.Before(now) {
		at = now
	}
	l.next[host] = at.Add(l.interval)
	delay := at.Sub(now)
	l.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	return sleepContext(ctx, delay)
}
