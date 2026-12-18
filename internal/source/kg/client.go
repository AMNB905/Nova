package kg

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxKugouResponseBytes = 8 << 20

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// accountJSONText mirrors accountJsonText(): tolerate JSONP/prefix noise by
// slicing between the first '{' and the last '}'.
func accountJSONText(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return trimmed
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return trimmed
	}
	start := bytes.IndexByte(trimmed, '{')
	end := bytes.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return trimmed[start : end+1]
	}
	return trimmed
}

func decodeJSONObject(raw []byte) (map[string]any, bool) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func decodeJSONObjectText(text string) (map[string]any, bool) {
	return decodeJSONObject(accountJSONText([]byte(text)))
}

func decodeJSONAny(raw []byte) (any, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

func (s *service) doHTTP(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, http.Header, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		if v == "" {
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxKugouResponseBytes+1))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	if len(raw) > maxKugouResponseBytes {
		return resp.StatusCode, resp.Header, nil, errors.New("酷狗响应过大")
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// kugouCallJSON performs a Kugou account-style request: HTTP status, ssa-code
// security verification and JSON object body are all validated.
func (s *service) kugouCallJSON(ctx context.Context, method, rawURL string, headers map[string]string, body []byte, failureMessage string) (map[string]any, error) {
	status, hdr, raw, err := s.doHTTP(ctx, method, rawURL, headers, body)
	if err != nil {
		return nil, fmt.Errorf("%s：网络请求失败（%s）", failureMessage, err.Error())
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("%s（HTTP %d）", failureMessage, status)
	}
	if ssa := strings.TrimSpace(hdr.Get("ssa-code")); ssa != "" {
		if len(ssa) > 32 {
			ssa = ssa[:32]
		}
		return nil, fmt.Errorf("%s：酷狗要求安全验证（ssa-code=%s），请重新登录酷狗后重试", failureMessage, ssa)
	}
	root, ok := decodeJSONObject(accountJSONText(raw))
	if !ok {
		return nil, fmt.Errorf("%s：酷狗返回格式无效", failureMessage)
	}
	return root, nil
}

// kugouPublicJSON reads a public (unsigned) JSON endpoint.
func (s *service) kugouPublicJSON(ctx context.Context, rawURL string, headers map[string]string, failureMessage string) (map[string]any, error) {
	status, _, raw, err := s.doHTTP(ctx, http.MethodGet, rawURL, headers, nil)
	if err != nil {
		return nil, fmt.Errorf("%s：网络请求失败（%s）", failureMessage, err.Error())
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("%s（HTTP %d）", failureMessage, status)
	}
	root, ok := decodeJSONObject(accountJSONText(raw))
	if !ok {
		return nil, fmt.Errorf("%s：酷狗返回格式无效", failureMessage)
	}
	return root, nil
}

func buildURL(endpoint string, params map[string]string) string {
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	return endpoint + sep + encodeQuery(params)
}

// encodeQuery encodes params in sorted-key order (Go's url.Values.Encode).
func encodeQuery(params map[string]string) string {
	values := url.Values{}
	for k, v := range params {
		values.Set(k, v)
	}
	return values.Encode()
}

func nullableLongText(root map[string]any, keys ...string) string {
	if n, ok := jFirstLong(root, keys...); ok {
		return strconv.FormatInt(n, 10)
	}
	return "null"
}

// kugouAPISucceeded mirrors kugouApiResponseSucceeded.
func kugouAPISucceeded(root map[string]any) bool {
	data := objAt(root, "data")
	status, hasStatus := jLong(root, "status")
	var dataStatus int64
	hasDataStatus := false
	if data != nil {
		dataStatus, hasDataStatus = jLong(data, "status")
	}
	var errorCode int64
	hasError := false
	for _, key := range []string{"error_code", "errcode", "errorCode"} {
		if n, ok := jLong(root, key); ok {
			errorCode, hasError = n, true
			break
		}
		if data != nil {
			if n, ok := jLong(data, key); ok {
				errorCode, hasError = n, true
				break
			}
		}
	}
	explicitSuccess := (hasStatus && (status == 1 || status == 200)) ||
		(hasDataStatus && (dataStatus == 1 || dataStatus == 200))
	return explicitSuccess && (!hasError || errorCode == 0)
}

// checkKugouAPISuccess mirrors checkKugouApiSuccess and returns a safe message.
func checkKugouAPISuccess(root map[string]any, message string) error {
	if kugouAPISucceeded(root) {
		return nil
	}
	data := objAt(root, "data")
	detail := firstNonEmpty(
		jFirstText(root, "error", "msg", "message"),
		func() string {
			if data != nil {
				return jFirstText(data, "error", "msg", "message")
			}
			return ""
		}(),
	)
	if detail != "" {
		return errors.New(message + "：" + detail)
	}
	status := nullableLongText(root, "status")
	code := nullableLongText(root, "error_code", "errcode", "errorCode")
	if data != nil {
		if status == "null" {
			status = nullableLongText(data, "status")
		}
		if code == "null" {
			code = nullableLongText(data, "error_code", "errcode", "errorCode")
		}
	}
	return fmt.Errorf("%s（status=%s, code=%s）", message, status, code)
}

var sensitiveKV = regexp.MustCompile(`(?i)(token|signature|cookie)=[^&;\s]+`)

// kugouResponseSummary produces a safe receipt without URL/token/cookie/body.
func kugouResponseSummary(root map[string]any) string {
	data := objAt(root, "data")
	status := nullableLongText(root, "status")
	if status == "null" && data != nil {
		status = nullableLongText(data, "status")
	}
	code := nullableLongText(root, "error_code", "errcode", "errorCode")
	if code == "null" && data != nil {
		code = nullableLongText(data, "error_code", "errcode", "errorCode")
	}
	message := jFirstText(root, "error", "msg", "message")
	if message == "" && data != nil {
		message = jFirstText(data, "error", "msg", "message")
	}
	if message != "" {
		message = sensitiveKV.ReplaceAllString(message, "$1=***")
		if len(message) > 120 {
			message = message[:120]
		}
	}
	var parts []string
	if status != "null" {
		parts = append(parts, "status="+status)
	}
	if code != "null" {
		parts = append(parts, "code="+code)
	}
	if message != "" {
		parts = append(parts, message)
	}
	if len(parts) == 0 {
		return "酷狗未返回业务状态码"
	}
	return strings.Join(parts, ", ")
}

func androidHeaders(cookie, mid, dfid, clienttime, router string) map[string]string {
	h := map[string]string{
		"User-Agent": kugouAndroidUA,
		"dfid":       orDash(dfid),
		"mid":        orDash(mid),
		"clienttime": clienttime,
		"kg-rc":      "1",
		"kg-thash":   "5d816a0",
		"kg-rec":     "1",
		"kg-rf":      "B9EDA08A64250DEFFBCADDEE00F8F25F",
	}
	if router != "" {
		h["x-router"] = router
	}
	if c := kugouRequestCookie(cookie); c != "" {
		h["Cookie"] = c
	}
	return h
}

func orDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

func mergeHeaders(base map[string]string, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// kugouAndroidPost mirrors kugouAndroidPost: signed JSON POST with query auth params.
func (s *service) kugouAndroidPost(
	ctx context.Context,
	endpoint, router string,
	body map[string]any,
	cookie string,
	extraParams map[string]string,
	extraHeaders map[string]string,
	failureMessage string,
	readOnly bool,
) (map[string]any, error) {
	auth, err := kugouAuth(cookie)
	if err != nil {
		return nil, err
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"dfid":       auth.Dfid,
		"mid":        auth.Mid,
		"uuid":       "-",
		"appid":      auth.Edition.AppID,
		"clientver":  auth.Edition.ClientVersion,
		"clienttime": now,
		"token":      auth.Token,
		"userid":     auth.UserID,
	}
	for k, v := range extraParams {
		params[k] = v
	}
	bodyBytes, err := marshalJSONNoEscape(body)
	if err != nil {
		return nil, err
	}
	params["signature"] = kugouAndroidSignature(params, string(bodyBytes), auth.Edition.AndroidSalt)
	rawURL := buildURL(endpoint, params)
	headers := androidHeaders(cookie, auth.Mid, auth.Dfid, now, router)
	headers["Content-Type"] = "application/json; charset=utf-8"
	for k, v := range extraHeaders {
		headers[k] = v
	}
	root, err := s.kugouCallJSON(ctx, http.MethodPost, rawURL, headers, bodyBytes, failureMessage)
	if err != nil {
		return nil, err
	}
	if err := checkKugouAPISuccess(root, failureMessage); err != nil {
		return root, err
	}
	return root, nil
}

// ---------------------------------------------------------------------------
// response cache (SuspendingLruCache(80, 5min) equivalent)
// ---------------------------------------------------------------------------

type cacheEntry struct {
	key     string
	value   map[string]any
	expires time.Time
}

type responseCache struct {
	mu      sync.Mutex
	max     int
	ttl     time.Duration
	entries map[string]*list.Element
	order   *list.List
}

func newResponseCache(max int, ttl time.Duration) *responseCache {
	return &responseCache{max: max, ttl: ttl, entries: map[string]*list.Element{}, order: list.New()}
}

func (c *responseCache) get(key string) (map[string]any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	entry := el.Value.(*cacheEntry)
	if time.Now().After(entry.expires) {
		c.order.Remove(el)
		delete(c.entries, key)
		return nil, false
	}
	c.order.MoveToFront(el)
	return entry.value, true
}

func (c *responseCache) put(key string, value map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		el.Value.(*cacheEntry).value = value
		el.Value.(*cacheEntry).expires = time.Now().Add(c.ttl)
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(&cacheEntry{key: key, value: value, expires: time.Now().Add(c.ttl)})
	c.entries[key] = el
	for c.order.Len() > c.max {
		last := c.order.Back()
		if last == nil {
			break
		}
		c.order.Remove(last)
		delete(c.entries, last.Value.(*cacheEntry).key)
	}
}
