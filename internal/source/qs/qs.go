// Package qs implements the Qishui (汽水音乐) source: PC search / feed /
// track_v2 metadata / lyric plus signed playable URLs and decrypted, cached,
// Range-capable audio streaming. It is a behaviour-exact port of
// docroot/AMmusic/qs/index.php (the signing engine itself stays external).
package qs

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/cookie"
	"ammusic/internal/deps"
	"ammusic/internal/upstream"
)

const (
	qsUA          = "LunaPC/3.7.0(452316191)"
	qsVersionName = "3.7.0"
	qsVersionCode = "30070000"
	qsAPIBase     = "https://api.qishui.com"
	qsURLTTL      = 21600 // 6h, same as QishuiApi::URL_TTL_SEC
)

var (
	qualityRank = map[string]int{
		"hi_res": 110, "lossless": 100, "spatial": 88,
		"highest": 80, "higher": 70, "medium": 50,
	}
	qualityAlias = map[string]string{
		"flac": "lossless",
		"320":  "higher",
		"128":  "medium",
		"aac":  "medium",
	}
)

// client is the per-mount state; it is immutable after construction except for
// the single-flight group.
type client struct {
	cfg     *config.Config
	up      *upstream.Client
	raw     *http.Client
	cookies *cookie.Store

	signerURL     string
	signerToken   string
	deviceID      string
	streamToken   string
	cacheDir      string
	maxAudioBytes int64
	apiBase       string
	kv            cache.KV

	sf singleflight.Group
}

var decodeSlots = make(chan struct{}, 1)

// Register mounts the Qishui routes. It is the only exported symbol.
func Register(mux *http.ServeMux, d *deps.Deps) {
	c := newClient(d)
	mux.HandleFunc("/qs/api/health", c.handleHealth)
	mux.HandleFunc("/qs/api/search", c.handleSearch)
	mux.HandleFunc("/qs/api/feed", c.handleFeed)
	mux.HandleFunc("/qs/api/streaminfo", c.handleStreamInfo)
	mux.HandleFunc("/qs/api/url", c.handleURL)
	mux.HandleFunc("/qs/api/lyric", c.handleLyric)
	mux.HandleFunc("/qs/api/climax", c.handleClimax)
	mux.HandleFunc("/qs/api/encyclopedia", c.handleEncyclopedia)
	mux.HandleFunc("/qs/api/artist/search", c.handleArtistSearch)
	mux.HandleFunc("/qs/api/artist/page", c.handleArtistPage)
	mux.HandleFunc("/qs/api/artist/songs", c.handleArtistSongs)
	mux.HandleFunc("/qs/api/artist/albums", c.handleArtistAlbums)
	mux.HandleFunc("/qs/api/rank/list", c.handleRankList)
	mux.HandleFunc("/qs/api/rank/songs", c.handleRankSongs)
	mux.HandleFunc("/qs/api/stream", c.handleStream)
	mux.HandleFunc("/qs/api/", handleNotFound)
}

func newClient(d *deps.Deps) *client {
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.Default()
	}
	c := &client{
		cfg:           cfg,
		cookies:       d.Cookies,
		kv:            d.KV,
		up:            d.Up,
		raw:           d.RawHTTP,
		signerURL:     strings.TrimRight(cfg.Qishui.SignerURL, "/"),
		signerToken:   cfg.Qishui.SignerToken,
		deviceID:      cfg.Qishui.DeviceID,
		streamToken:   cfg.Qishui.StreamToken,
		maxAudioBytes: cfg.Qishui.MaxAudioBytes,
		apiBase:       qsAPIBase,
	}
	if c.signerURL == "" {
		c.signerURL = "http://127.0.0.1:8899"
	}
	if c.deviceID == "" {
		c.deviceID = "7232527872133272040"
	}
	cacheDir := cfg.Qishui.CacheDir
	if cacheDir == "" {
		cacheDir = filepath.Join(cfg.DataDir, "qishui", "cache")
	}
	c.cacheDir = strings.TrimRight(cacheDir, "/\\")

	if c.up == nil {
		c.up = upstream.New(cfg.Upstream)
	}
	if c.raw == nil {
		c.raw = c.up.HTTPClient()
	}
	if c.cookies != nil {
		c.cookies.SetFallback(cookie.QS, "deployment-file", c.readLegacyCookie)
	}
	return c
}

// cookiePath resolves QISHUI_COOKIE_FILE, defaulting to
// <DataDir>/qishui/cookie.txt. Env is consulted per call so a snapshot can be
// re-pointed without a restart.
func (c *client) cookiePath() string {
	if p := strings.TrimSpace(os.Getenv("QISHUI_COOKIE_FILE")); p != "" {
		return p
	}
	dataDir := c.cfg.DataDir
	if dataDir == "" {
		dataDir = "data"
	}
	return filepath.Join(dataDir, "qishui", "cookie.txt")
}

// ---------------- cookie ----------------

var (
	cookiePrefixRe = regexp.MustCompile(`(?i)^cookie\s*:`)
	cookieStripRe  = regexp.MustCompile(`(?i)^cookie\s*:\s*`)
	cookieKVLineRe = regexp.MustCompile(`^[0-9A-Za-z_-]+\s*=`)
)

func trimPHPSpace(s string) string {
	return strings.Trim(s, " \t\n\r\x00\x0b")
}

// readCookie uses managed credentials first and the deployment snapshot as its
// fallback; a reset returns to the snapshot without resurrecting stale KV data.
type qsCookieContextKey struct{}

func withQSCookie(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, qsCookieContextKey{}, value)
}

func (c *client) readCookie() string {
	return c.readCookieFor(context.Background())
}

func (c *client) readCookieFor(ctx context.Context) string {
	if value, ok := ctx.Value(qsCookieContextKey{}).(string); ok {
		return value
	}
	if c.cookies != nil {
		return c.cookies.Get(ctx, cookie.QS)
	}
	value, _ := c.readLegacyCookie()
	return value
}

func (c *client) readLegacyCookie() (string, error) {
	raw, err := cookie.ReadBoundedFile(c.cookiePath())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", nil
	}
	if len(raw) > cookie.MaxSecretBytes {
		return "", cookie.ErrInvalid
	}
	for _, ch := range string(raw) {
		if (ch < 32 && ch != '\r' && ch != '\n' && ch != '\t') || ch == 127 {
			return "", cookie.ErrInvalid
		}
	}
	if value, err := cookie.NormalizeFor(cookie.QS, text); err == nil {
		return value, nil
	}
	// Legacy qs_cookie.php snapshots can include a PHP wrapper. Only accept a
	// complete cookie/header line containing an exact non-empty session key.
	for _, line := range strings.Split(string(raw), "\n") {
		line = trimPHPSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if cookiePrefixRe.MatchString(line) {
			line = trimPHPSpace(cookieStripRe.ReplaceAllString(line, ""))
		} else if !cookieKVLineRe.MatchString(line) {
			continue
		}
		if value, err := cookie.NormalizeFor(cookie.QS, line); err == nil {
			return value, nil
		}
	}
	return "", cookie.ErrInvalid
}

// ---------------- request construction ----------------

type qsParam struct {
	k string
	v string
}

// pcParams returns the PC client query parameters in the exact wire order.
func (c *client) pcParams() []qsParam {
	return []qsParam{
		{"aid", "386088"},
		{"app_name", "luna_pc"},
		{"region", "cn"},
		{"geo_region", "cn"},
		{"os_region", "cn"},
		{"sim_region", ""},
		{"device_id", c.deviceID},
		{"cdid", ""},
		{"iid", c.deviceID},
		{"version_name", qsVersionName},
		{"version_code", qsVersionCode},
		{"channel", "official"},
		{"build_mode", "master"},
		{"network_carrier", ""},
		{"ac", "wifi"},
		{"tz_name", "Asia/Shanghai"},
		{"resolution", ""},
		{"device_platform", "windows"},
		{"device_type", "Windows"},
		{"os_version", "Windows 11"},
		{"fp", c.deviceID},
	}
}

// withParams appends only keys that are not present yet (PHP `$a += $b`).
func withParams(base []qsParam, extra ...qsParam) []qsParam {
	out := base
	for _, e := range extra {
		found := false
		for _, p := range out {
			if p.k == e.k {
				found = true
				break
			}
		}
		if !found {
			out = append(out, e)
		}
	}
	return out
}

// rawURLEncode mirrors PHP rawurlencode (spaces as %20, "~" kept).
func rawURLEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '~' {
			b.WriteByte(ch)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[ch>>4])
		b.WriteByte(hexDigits[ch&0x0F])
	}
	return b.String()
}

func buildQuery(params []qsParam) string {
	var b strings.Builder
	for i, p := range params {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(rawURLEncode(p.k))
		b.WriteByte('=')
		b.WriteString(rawURLEncode(p.v))
	}
	return b.String()
}

type headerKV struct {
	k string
	v string
}

type headerList []headerKV

func (h headerList) clone() headerList {
	out := make(headerList, len(h))
	copy(out, h)
	return out
}

func (h headerList) set(k, v string) headerList {
	for i := range h {
		if h[i].k == k {
			h[i].v = v
			return h
		}
	}
	return append(h, headerKV{k: k, v: v})
}

func (h headerList) toMap() map[string]string {
	m := make(map[string]string, len(h))
	for _, kv := range h {
		m[kv.k] = kv.v
	}
	return m
}

// baseHeaders mirrors QishuiApi::baseHeaders.
func (c *client) baseHeaders(cookie string) headerList {
	h := headerList{
		{"user-agent", qsUA},
		{"accept", "application/json"},
		{"accept-encoding", "identity"},
		{"content-type", "application/json; charset=utf-8"},
		{"x-luna-background-type", "foreground"},
		{"x-luna-is-background-req", "0"},
		{"x-luna-is-local-user", "1"},
	}
	if cookie != "" {
		h = h.set("cookie", cookie)
	}
	return h
}

// ---------------- signer (external bdms engine) ----------------

func jsonStr(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

func signerPayload(url string, headers headerList) string {
	var b strings.Builder
	b.WriteString(`{"url":`)
	b.WriteString(jsonStr(url))
	b.WriteString(`,"headers":{`)
	for i, kv := range headers {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(jsonStr(kv.k))
		b.WriteByte(':')
		b.WriteString(jsonStr(kv.v))
	}
	b.WriteString("}}")
	return b.String()
}

// sign POSTs {url, headers} to <SignerURL>/sign and returns X-Helios/X-Medusa.
func (c *client) sign(ctx context.Context, url string, headers headerList) (headerList, error) {
	payload := signerPayload(url, headers)
	hdrs := map[string]string{"Content-Type": "application/json"}
	if c.signerToken != "" {
		hdrs["Authorization"] = "Bearer " + c.signerToken
	}
	resp, err := c.up.Do(ctx, upstream.Request{
		Method:  http.MethodPost,
		URL:     c.signerURL + "/sign",
		Body:    []byte(payload),
		Headers: hdrs,
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("signer error (http=0): %v", err)
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("signer error (http=%d): %s", resp.Status, string(resp.Body))
	}
	dec := json.NewDecoder(bytes.NewReader(resp.Body))
	dec.UseNumber()
	var out struct {
		Headers map[string]any `json:"headers"`
	}
	if err := dec.Decode(&out); err != nil || out.Headers == nil {
		return nil, errors.New("signer returned incomplete headers")
	}
	helios, ok1 := out.Headers["X-Helios"]
	medusa, ok2 := out.Headers["X-Medusa"]
	if !ok1 || !ok2 || helios == nil || medusa == nil {
		return nil, errors.New("signer returned incomplete headers")
	}
	keys := make([]string, 0, len(out.Headers))
	for k := range out.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	signed := make(headerList, 0, len(keys))
	for _, k := range keys {
		signed = append(signed, headerKV{k: k, v: jsonValueString(out.Headers[k])})
	}
	return signed, nil
}

// signedGet signs the URL+headers then issues the GET (30s, like PHP).
func (c *client) signedGet(ctx context.Context, url string, headers headerList) (string, error) {
	signed, err := c.sign(ctx, url, headers)
	if err != nil {
		return "", err
	}
	merged := headers.clone()
	for _, kv := range signed {
		merged = merged.set(kv.k, kv.v)
	}
	resp, err := c.up.Do(ctx, upstream.Request{
		Method:  http.MethodGet,
		URL:     url,
		Headers: merged.toMap(),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return "", errors.New("request failed")
	}
	return string(resp.Body), nil
}

// signedPost adds x-ss-stub (uppercase MD5 of the body) then signs and POSTs.
func (c *client) signedPost(ctx context.Context, url string, headers headerList, bodyJSON []byte) (string, error) {
	sum := md5.Sum(bodyJSON)
	h := headers.clone()
	h = h.set("x-ss-stub", strings.ToUpper(hex.EncodeToString(sum[:])))
	signed, err := c.sign(ctx, url, h)
	if err != nil {
		return "", err
	}
	merged := h.clone()
	for _, kv := range signed {
		merged = merged.set(kv.k, kv.v)
	}
	resp, err := c.up.Do(ctx, upstream.Request{
		Method:  http.MethodPost,
		URL:     url,
		Body:    bodyJSON,
		Headers: merged.toMap(),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return "", errors.New("request failed")
	}
	return string(resp.Body), nil
}

// ---------------- misc helpers ----------------

func uuidV4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// marshalJSON encodes without HTML escaping and without the trailing newline,
// so x-ss-stub matches PHP's md5(json_encode(...)).
func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// phpInt mirrors PHP's (int) cast on a query string.
func phpInt(s string) int {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start {
		return 0
	}
	n, err := strconv.Atoi(s[start:i])
	if err != nil {
		return 0
	}
	if neg {
		return -n
	}
	return n
}
