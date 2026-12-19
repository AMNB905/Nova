package bd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ammusic/internal/upstream"
)

// bdAPIError 表示波点业务错误（HTTP 成功但 code 非 200）。
type bdAPIError struct {
	Code        int64
	Msg         string
	HTTPStatus  int
	SignedOut   bool
	Unavailable bool
}

func (e *bdAPIError) Error() string {
	msg := strings.TrimSpace(e.Msg)
	if msg == "" {
		msg = "波点服务请求失败"
	}
	if e.Code != 0 && e.Code != 200 {
		return fmt.Sprintf("%s（code %d）", msg, e.Code)
	}
	return msg
}

func newBDAPIError(root obj, status int) *bdAPIError {
	code := jIntVal(root, "code")
	msg := jText(root, "msg", "message")
	ae := &bdAPIError{Code: code, Msg: msg, HTTPStatus: status}
	switch code {
	case -101, 11012:
		ae.SignedOut = true
	case 20012, 20018, 20019:
		ae.Unavailable = true
	}
	return ae
}

func bdIsSignedOut(err error) bool {
	var ae *bdAPIError
	return errors.As(err, &ae) && ae.SignedOut
}

func bdIsUnavailable(err error) bool {
	var ae *bdAPIError
	return errors.As(err, &ae) && ae.Unavailable
}

func (s *service) deviceFor(c *Credentials, override string) string {
	if v := strings.TrimSpace(override); v != "" {
		return v
	}
	if c != nil && strings.TrimSpace(c.DevID) != "" {
		return strings.TrimSpace(c.DevID)
	}
	if strings.TrimSpace(s.fallbackDeviceID) != "" {
		return strings.TrimSpace(s.fallbackDeviceID)
	}
	return "undefined"
}

func bdAuthValid(c *Credentials) bool {
	return c != nil && positiveDigits(c.UID) && strings.TrimSpace(c.Token) != ""
}

// buildWinURL 拼接 Windows/桌面客户端请求地址。新接口不计算旧版 sign，
// 与 Songguo 的波点协议保持一致。
func buildWinURL(baseURL, apiPath string, params [][2]string, auth *Credentials) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	apiPath = strings.TrimLeft(strings.TrimSpace(apiPath), "/")
	var b strings.Builder
	b.WriteString(baseURL)
	b.WriteByte('/')
	b.WriteString(apiPath)
	b.WriteByte('?')
	first := true
	seen := map[string]bool{}
	add := func(k, v string) {
		if seen[k] {
			return
		}
		if !first {
			b.WriteByte('&')
		}
		first = false
		seen[k] = true
		b.WriteString(encodeQueryValue(k))
		b.WriteByte('=')
		b.WriteString(encodeQueryValue(v))
	}
	for _, kv := range params {
		add(kv[0], kv[1])
	}
	if bdAuthValid(auth) {
		if !seen["uid"] {
			add("uid", strings.TrimSpace(auth.UID))
		}
		if !seen["token"] {
			add("token", strings.TrimSpace(auth.Token))
		}
	}
	return b.String()
}

func winHeaders(auth *Credentials, devID string, extra map[string]string, hasBody bool, method string) map[string]string {
	if devID == "" {
		devID = "undefined"
	}
	h := map[string]string{
		"User-Agent": "Dart/3.3 (dart:io)",
		"Accept":     "application/json",
		"plat":       "win",
		"channel":    "W1",
		"ver":        "1.1.7",
		"svrver":     "13",
		"api-ver":    "application/json",
		"brand":      "Windows",
		"net":        "wifi",
		"devid":      devID,
		"qimei36":    devID,
	}
	if bdAuthValid(auth) {
		h["uid"] = strings.TrimSpace(auth.UID)
		h["token"] = strings.TrimSpace(auth.Token)
	}
	if hasBody || method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete {
		h["Content-Type"] = "application/json; charset=utf-8"
	}
	for k, v := range extra {
		if strings.TrimSpace(k) != "" {
			h[k] = v
		}
	}
	return h
}

// winRawRequest 发起一次桌面端协议请求，返回 HTTP 状态码与 JSON 根对象。
func (s *service) winRawRequest(ctx context.Context, method, apiPath string, params [][2]string, body any, auth *Credentials, devIDOverride string, extraHeaders map[string]string) (int, obj, error) {
	return s.winRawRequestWith(ctx, s.up, 0, method, apiPath, params, body, auth, devIDOverride, extraHeaders)
}

func (s *service) winRawRequestWith(ctx context.Context, client *upstream.Client, timeout time.Duration, method, apiPath string, params [][2]string, body any, auth *Credentials, devIDOverride string, extraHeaders map[string]string) (int, obj, error) {
	if s == nil || client == nil {
		return 0, nil, errors.New("波点上游客户端未初始化")
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = http.MethodGet
	}
	devID := s.deviceFor(auth, devIDOverride)
	rawURL := buildWinURL(s.base, apiPath, params, auth)
	var rawBody []byte
	if body != nil {
		switch b := body.(type) {
		case []byte:
			rawBody = b
		case string:
			rawBody = []byte(b)
		default:
			var err error
			rawBody, err = json.Marshal(body)
			if err != nil {
				return 0, nil, fmt.Errorf("编码波点请求失败：%w", err)
			}
		}
	} else if method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete {
		rawBody = []byte("{}")
	}
	headers := winHeaders(auth, devID, extraHeaders, len(rawBody) > 0, method)
	resp, err := client.Do(ctx, upstream.Request{Method: method, URL: rawURL, Body: rawBody, Headers: headers, Timeout: timeout})
	if err != nil {
		return 0, nil, err
	}
	status := resp.Status
	root, decErr := decodeObj(resp.Body)
	if decErr != nil {
		if status < 200 || status >= 300 {
			return status, nil, fmt.Errorf("波点接口响应异常（HTTP %d）", status)
		}
		text := strings.TrimSpace(string(resp.Body))
		if len(text) > 120 {
			text = text[:120]
		}
		if text == "" {
			text = "空响应"
		}
		return status, nil, fmt.Errorf("波点接口返回非 JSON 内容：%s", text)
	}
	return status, root, nil
}

// winAPI 发起请求并校验 code=200，返回 data 对象（可能为空对象）。
func (s *service) winAPI(ctx context.Context, method, apiPath string, params [][2]string, body any, auth *Credentials, devIDOverride string, extraHeaders map[string]string) (obj, error) {
	return s.winAPIWith(ctx, s.up, 0, method, apiPath, params, body, auth, devIDOverride, extraHeaders)
}

func (s *service) winAPIWith(ctx context.Context, client *upstream.Client, timeout time.Duration, method, apiPath string, params [][2]string, body any, auth *Credentials, devIDOverride string, extraHeaders map[string]string) (obj, error) {
	status, root, err := s.winRawRequestWith(ctx, client, timeout, method, apiPath, params, body, auth, devIDOverride, extraHeaders)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("波点接口响应异常（HTTP %d）", status)
	}
	if root == nil {
		return nil, errors.New("波点接口返回空响应")
	}
	code := jInt64(root, "code")
	if code != nil && *code != 200 {
		return nil, newBDAPIError(root, status)
	}
	data := jObj(root, "data")
	if data == nil {
		if code == nil {
			return nil, fmt.Errorf("波点接口返回异常：缺少 code/data")
		}
		return obj{}, nil
	}
	return data, nil
}

func encodeQueryValue(v string) string {
	return encodeURIComponent(v)
}

// 兼容旧调用命名：对新的桌面端客户端做一次 GET。
func (s *service) winGet(ctx context.Context, apiPath string, params [][2]string, auth *Credentials, extraHeaders map[string]string) (obj, error) {
	return s.winAPI(ctx, http.MethodGet, apiPath, params, nil, auth, "", extraHeaders)
}
