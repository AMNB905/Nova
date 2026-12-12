package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ammusic/internal/netease/weapi"
)

// Config 客户端配置。
type Config struct {
	// BaseURL 形如 https://music.163.com
	BaseURL string
	// Cookie 原始 Cookie 头（MUSIC_U / __csrf / os=pc / appver 等）
	Cookie string
	// UserAgent / Referer
	UserAgent string
	Referer   string
	// Timeout 单次请求超时
	Timeout time.Duration
	// HTTPClient 可注入（代理、TLS、重试等）
	HTTPClient *http.Client
}

// DefaultUserAgent 与网页端一致的 UA，避免被风控降级。
const DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

// Client 是网易云 webapi 的调用器。
type Client struct {
	baseURL   string
	cookie    string
	csrf      string
	userAgent string
	referer   string
	http      *http.Client
}

// New 创建客户端。
func New(cfg Config) *Client {
	base := cfg.BaseURL
	if base == "" {
		base = "https://music.163.com"
	}
	base = strings.TrimRight(base, "/")
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	ua := cfg.UserAgent
	if ua == "" {
		ua = DefaultUserAgent
	}
	ref := cfg.Referer
	if ref == "" {
		ref = base + "/"
	}
	return &Client{
		baseURL:   base,
		cookie:    cfg.Cookie,
		csrf:      csrfFromCookie(cfg.Cookie),
		userAgent: ua,
		referer:   ref,
		http:      hc,
	}
}

// APIError 是网易云返回的业务错误。
type APIError struct {
	Path string
	Code int
	Msg  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("netease %s failed: code=%d msg=%s", e.Path, e.Code, e.Msg)
}

// envelope 兼容网易云两种响应外形：
//   - 业务错误: {"code":400,"msg":"参数错误"}
//   - 正常:     {"code":200,"songs":[...]} 或 {"data":{...}}
type envelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

// GetRaw 发起 GET，返回原始响应体。path 可带 query。
func (c *Client) GetRaw(ctx context.Context, path string) ([]byte, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	full := c.baseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, full, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Referer", c.referer)
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http status %d: %s", resp.StatusCode, snippet(body))
	}
	if len(body) == 0 {
		return nil, errors.New("empty response")
	}
	return body, nil
}

// GetJSON 发起 GET 并把响应解析到 out，同时做业务码校验。
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	body, err := c.GetRaw(ctx, path)
	if err != nil {
		return err
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("decode envelope (%d bytes): %w", len(body), err)
	}
	// 网易云正常响应 code 通常是 200；只有需要额外数据时才带 msg。
	if env.Code != 0 && env.Code != 200 {
		return &APIError{Path: path, Code: env.Code, Msg: env.Msg}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode body: %w", err)
	}
	return nil
}

// Query 构造带 query 的路径，自动 url encode。
func Query(path string, kv map[string]string) string {
	if len(kv) == 0 {
		return path
	}
	q := url.Values{}
	for k, v := range kv {
		q.Set(k, v)
	}
	return path + "?" + q.Encode()
}

// PostWeapi 走 /weapi 加密通道提交 POST。
//
// 部分接口（如 /api/song/enhance/player/url/v1）明文 GET 会返回 参数错误，
// 必须用 weapi 加密体；路径里的 /api/ 段要替换成 /weapi/。
func (c *Client) PostWeapi(ctx context.Context, path string, payload map[string]any) ([]byte, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	// cookie 里带 __csrf 时要补 csrf_token
	if c.csrf != "" {
		payload["csrf_token"] = c.csrf
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	enc, err := weapi.Encrypt(string(plain), "")
	if err != nil {
		return nil, fmt.Errorf("weapi encrypt: %w", err)
	}
	form := url.Values{}
	form.Set("params", enc.Params)
	form.Set("encSecKey", enc.EncSecKey)

	apiPath := path
	switch {
	case strings.HasPrefix(apiPath, "/api/"):
		apiPath = "/weapi/" + strings.TrimPrefix(apiPath, "/api/")
	case strings.HasPrefix(apiPath, "/weapi/"):
	default:
		apiPath = "/weapi/" + strings.TrimPrefix(apiPath, "/")
	}
	if c.csrf != "" {
		apiPath += "?csrf_token=" + url.QueryEscape(c.csrf)
	}

	full := c.baseURL + apiPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, full, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Referer", c.referer)
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http status %d: %s", resp.StatusCode, snippet(body))
	}
	if len(body) == 0 {
		return nil, errors.New("empty response")
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("invalid json from upstream (%d bytes): %s", len(body), snippet(body))
	}
	return body, nil
}

// csrfFromCookie 从 cookie 中提取 __csrf。
func csrfFromCookie(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "__csrf=") {
			return strings.TrimPrefix(part, "__csrf=")
		}
	}
	return ""
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
