package bd

import (
	"bytes"
	"context"
	"crypto/md5"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ammusic/internal/upstream"
)

const (
	// xorKey is the payload obfuscation key used by the Bodian client.
	xorKey = "bd2025@"
	// adWatchBody is byte-identical to the JS body; it is part of the
	// officialSign input, so it must never be re-marshalled.
	adWatchBody = `{"type":5,"subType":5,"musicId":0,"adToken":""}`
	// adUnlockTTL mirrors the 25 minute cache in bodian_parse.mjs.
	adUnlockTTL = 25 * time.Minute
)

func md5Hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func xorBytes(data, key []byte) []byte {
	out := make([]byte, len(data))
	for i := range data {
		out[i] = data[i] ^ key[i%len(key)]
	}
	return out
}

// buildPayload creates the base64(XOR(json)) "payload" header. JSON.stringify
// omits the devId key when the value is undefined, so an empty device id does
// the same here.
func buildPayload(devID string) string {
	var b strings.Builder
	b.WriteByte('{')
	if devID != "" {
		q, _ := json.Marshal(devID)
		b.WriteString(`"devId":`)
		b.Write(q)
		b.WriteByte(',')
	}
	b.WriteString(`"ver":"5.9.1","plat":"ar","net":"wifi","channel":"wenyu","qimei36":"","ultraHD":0,"h265supported":0,"svrVer":50,"currentOsVersion":35}`)
	return base64.StdEncoding.EncodeToString(xorBytes([]byte(b.String()), []byte(xorKey)))
}

// alnumSorted mirrors `s.replace(/[^a-zA-Z0-9]/g,"").split("").sort().join("")`.
func alnumSorted(s string) string {
	buf := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			buf = append(buf, c)
		}
	}
	sort.Slice(buf, func(i, j int) bool { return buf[i] < buf[j] })
	return string(buf)
}

// officialSign mirrors bodian_parse.mjs::officialSign:
//
//	MD5("kuwotest" + query-without-non-alnum-sorted + bodyHash + pathname)
//	bodyHash = body ? MD5(body + "kuwotest") : ""
func officialSign(rawURL, body string) string {
	query, path := "", ""
	if u, err := url.Parse(rawURL); err == nil {
		query, path = u.RawQuery, u.Path
	} else {
		rest := rawURL
		if i := strings.Index(rest, "://"); i >= 0 {
			rest = rest[i+3:]
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				rest = rest[j:]
			} else {
				rest = "/"
			}
		}
		if i := strings.IndexByte(rest, '?'); i >= 0 {
			path, query = rest[:i], rest[i+1:]
			if j := strings.IndexByte(query, '#'); j >= 0 {
				query = query[:j]
			}
		} else {
			path = rest
		}
	}
	bodyHash := ""
	if body != "" {
		bodyHash = md5Hex(body + "kuwotest")
	}
	return md5Hex("kuwotest" + alnumSorted(query) + bodyHash + path)
}

// legacySign mirrors bodian_parse.mjs::legacySign (header sign of the old
// playbasic gateway): MD5("kuwotest" + sorted full URL + full URL).
func legacySign(fullURL string) string {
	return md5Hex("kuwotest" + alnumSorted(fullURL) + fullURL)
}

// encodeURIComponent is a byte-exact reimplementation of the JS builtin (the
// escaping set matters: it feeds both the request URL and the signature).
func encodeURIComponent(s string) string {
	const upperhex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '!' || c == '~' ||
			c == '*' || c == '\'' || c == '(' || c == ')' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperhex[c>>4])
		b.WriteByte(upperhex[c&0x0f])
	}
	return b.String()
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := crand.Read(buf); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}

// decodeObj decodes an upstream JSON object, preserving numeric literals.
func decodeObj(raw []byte) (obj, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m obj
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

type parser struct {
	svc     *service
	uid     string
	token   string
	devID   string
	headers map[string]string
}

func newParser(s *service, c *Credentials) *parser {
	uid, token, dev := "-1", "", ""
	if c != nil {
		if c.UID != "" {
			uid = c.UID
		}
		token = c.Token
		dev = c.DevID
	}
	p := &parser{svc: s, uid: uid, token: token, devID: dev}
	p.headers = map[string]string{
		"Accept":           "application/json",
		"client":           "android",
		"X-Requested-With": "cn.wenyu.bodian",
		"api-ver":          "2",
		"payload":          buildPayload(dev),
		"User-Agent":       "BoDianMusic/5.9.1 (Android; cn.wenyu.bodian)",
		"Content-Type":     "application/json",
	}
	return p
}

// devIDRaw mirrors `${this.devId}` / header coercion when credentials carry no
// device id: the JS client sends the literal string "undefined".
func (p *parser) devIDRaw() string {
	if p.devID == "" {
		return "undefined"
	}
	return p.devID
}

// bdGet calls an official gateway endpoint with the uid/token/timestamp query
// prefix, extra params in insertion order, and the official signature.
func (p *parser) bdGet(ctx context.Context, apiPath string, extras [][2]string) (obj, error) {
	var b strings.Builder
	b.WriteString(p.svc.base)
	b.WriteString(apiPath)
	b.WriteString("?uid=")
	b.WriteString(encodeURIComponent(p.uid))
	b.WriteString("&token=")
	b.WriteString(encodeURIComponent(p.token))
	b.WriteString("&timestamp=")
	b.WriteString(strconv.FormatInt(time.Now().Unix(), 10))
	for _, kv := range extras {
		b.WriteByte('&')
		b.WriteString(kv[0])
		b.WriteByte('=')
		b.WriteString(encodeURIComponent(kv[1]))
	}
	u := b.String()
	u += "&sign=" + officialSign(u, "")
	return p.getJSON(ctx, u, p.headers)
}

func (p *parser) getJSON(ctx context.Context, u string, h map[string]string) (obj, error) {
	resp, err := p.svc.up.Do(ctx, upstream.Request{Method: http.MethodGet, URL: u, Headers: h})
	if err != nil {
		return nil, err
	}
	m, derr := decodeObj(resp.Body)
	if derr != nil {
		return nil, fmt.Errorf("upstream status %d: %v", resp.Status, derr)
	}
	return m, nil
}

// adCache keeps the server-side "watched an ad" unlock state per device id. The
// state is recorded by devid on the Bodian backend, so it is shared across
// requests (and guarded by a per-device mutex to avoid an unlock stampede).
type adCache struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	at    map[string]time.Time
}

func newAdCache() *adCache {
	return &adCache{locks: map[string]*sync.Mutex{}, at: map[string]time.Time{}}
}

func (a *adCache) deviceLock(devID string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.locks[devID]
	if m == nil {
		m = &sync.Mutex{}
		a.locks[devID] = m
	}
	return m
}

func (a *adCache) ensure(ctx context.Context, up *upstream.Client, base, devID string, force bool) error {
	l := a.deviceLock(devID)
	l.Lock()
	defer l.Unlock()
	if !force {
		a.mu.Lock()
		at, ok := a.at[devID]
		a.mu.Unlock()
		if ok && time.Since(at) < adUnlockTTL {
			return nil
		}
	}
	if err := postAdWatch(ctx, up, base, devID); err != nil {
		return err
	}
	a.mu.Lock()
	a.at[devID] = time.Now()
	a.mu.Unlock()
	return nil
}

// postAdWatch performs the Pay3 unlock handshake. The response is ignored (as
// in the JS client); only transport errors are propagated.
func postAdWatch(ctx context.Context, up *upstream.Client, base, devID string) error {
	u := base + "service/advert/watch?uid=-1&token=&timestamp=" +
		strconv.FormatInt(time.Now().UnixMilli(), 10)
	u += "&sign=" + officialSign(u, adWatchBody)
	if devID == "" {
		devID = "undefined"
	}
	h := map[string]string{
		"user-agent":   "Dart/3.3 (dart:io)",
		"plat":         "ar",
		"channel":      "aliopen",
		"ver":          "3.9.0",
		"devid":        devID,
		"qimei36":      devID,
		"content-type": "application/json",
	}
	_, err := up.Do(ctx, upstream.Request{
		Method:  http.MethodPost,
		URL:     u,
		Body:    []byte(adWatchBody),
		Headers: h,
	})
	return err
}

func (p *parser) unlockAd(ctx context.Context, force bool) error {
	return p.svc.ad.ensure(ctx, p.svc.up, p.svc.base, p.devIDRaw(), force)
}

// audioURL is the high-quality official gateway link (aac/mp3/ogg, ff for real
// FLAC). On upstream code 20018 it re-runs the ad unlock once and retries.
func (p *parser) audioURL(ctx context.Context, musicID float64, format, br, freeSign string) (any, error) {
	if err := p.unlockAd(ctx, false); err != nil {
		return nil, err
	}
	j, err := p.audioOnce(ctx, musicID, format, br, freeSign)
	if err != nil {
		return nil, err
	}
	if codeIs(j, 20018) {
		if err := p.unlockAd(ctx, true); err != nil {
			return nil, err
		}
		j, err = p.audioOnce(ctx, musicID, format, br, freeSign)
		if err != nil {
			return nil, err
		}
	}
	return j, nil
}

func (p *parser) audioOnce(ctx context.Context, musicID float64, format, br, freeSign string) (any, error) {
	var b strings.Builder
	b.WriteString(p.svc.base)
	b.WriteString("play/music/v2/audioUrl?uid=")
	b.WriteString(encodeURIComponent(p.uid))
	b.WriteString("&token=")
	b.WriteString(encodeURIComponent(p.token))
	b.WriteString("&timestamp=")
	b.WriteString(strconv.FormatInt(time.Now().Unix(), 10))
	b.WriteString("&devId=")
	b.WriteString(encodeURIComponent(p.devIDRaw()))
	b.WriteString("&musicId=")
	b.WriteString(jsNum(musicID))
	b.WriteString("&format=")
	b.WriteString(encodeURIComponent(format))
	b.WriteString("&br=")
	b.WriteString(encodeURIComponent(br))
	b.WriteString("&freeSign=")
	b.WriteString(encodeURIComponent(freeSign))
	u := b.String()
	u += "&sign=" + officialSign(u, "")

	j, err := p.getJSON(ctx, u, p.headers)
	if err != nil {
		return nil, err
	}
	if !codeIs(j, 200) {
		le := LinkError{OK: false}
		if v, ok := j["code"]; ok {
			le.Code = v
		}
		le.Msg = asString(j["msg"])
		return le, nil
	}
	return linkFrom(asObj(j["data"])), nil
}

// losslessURL is the legacy playbasic gateway (real FLAC uses zp/20000).
func (p *parser) losslessURL(ctx context.Context, musicID float64, format, br string) (any, error) {
	if err := p.unlockAd(ctx, false); err != nil {
		return nil, err
	}
	j, err := p.losslessOnce(ctx, musicID, format, br)
	if err != nil {
		return nil, err
	}
	if codeIs(j, 20018) {
		if err := p.unlockAd(ctx, true); err != nil {
			return nil, err
		}
		j, err = p.losslessOnce(ctx, musicID, format, br)
		if err != nil {
			return nil, err
		}
	}
	return j, nil
}

func (p *parser) losslessOnce(ctx context.Context, musicID float64, format, br string) (any, error) {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	fullURL := p.svc.base + "playbasic/music/v2/audioUrl" +
		"?musicId=" + jsNum(musicID) +
		"&format=" + encodeURIComponent(format) +
		"&br=" + encodeURIComponent(br) +
		"&uid=" + encodeURIComponent(p.uid) +
		"&token=" + encodeURIComponent(p.token) +
		"&timestamp=" + ts
	h := map[string]string{
		"appid":        "100005",
		"api-ver":      "2",
		"User-Agent":   "okhttp/3.12.2",
		"Accept":       "application/json",
		"Origin":       "https://h5app.kuwo.cn",
		"Referer":      "https://h5app.kuwo.cn/",
		"Content-Type": "application/json",
		"uid":          p.uid,
		"token":        p.token,
		"ts":           ts,
		"nc":           randomHex(8),
		"devid":        p.devIDRaw(),
		"sign":         legacySign(fullURL),
	}

	j, err := p.getJSON(ctx, fullURL, h)
	if err != nil {
		return nil, err
	}
	if !codeIs(j, 200) {
		le := LinkError{OK: false}
		if v, ok := j["code"]; ok {
			le.Code = v
		}
		le.Msg = asString(j["msg"])
		return le, nil
	}
	return linkFrom(asObj(j["data"])), nil
}

// jsRound mirrors Math.round (half rounds towards +Infinity).
func jsRound(x float64) int64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return 0
	}
	return int64(math.Floor(x + 0.5))
}
