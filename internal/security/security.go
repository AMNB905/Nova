package security

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/cache"
	"ammusic/internal/config"
	"ammusic/internal/httpx"
)

// Ticket mirrors the record stored by security/Security.php::sec_issue_ticket.
type Ticket struct {
	DeviceHash string `json:"deviceHash"`
	KeyID      string `json:"keyId"`
	SessionKey string `json:"sessionKey"`
	Scope      string `json:"scope"`
	BindIP     string `json:"bindIp"`
	BindUA     string `json:"bindUa"`
	RoomID     string `json:"roomId"`
	IssuedAt   int64  `json:"issuedAt"`
	ExpiresAt  int64  `json:"expiresAt"`
	LastSeen   int64  `json:"lastSeen"`
	Hits       int64  `json:"hits"`
	UA         string `json:"ua"`
	IP         string `json:"ip"`
}

type Ctx struct {
	IP         string
	Ticket     string
	DeviceHash string
	KeyID      string
	Scope      string
	RoomID     string
	Account    *Account
	Legacy     bool
}

type Account struct {
	Token  string
	UserID string
}

type Result struct {
	OK   bool
	Code int
	Msg  string
	Ctx  Ctx
}

type Options struct {
	// Require is "device", "account" or "none".
	Require  string
	Bucket   string
	Scope    string
	SkipRate bool
}

type Guard struct {
	cfg config.SecurityConfig
	kv  cache.KV
}

func NewGuard(cfg config.SecurityConfig, kv cache.KV) *Guard {
	return &Guard{cfg: cfg, kv: kv}
}

type stateKey struct{}

type requestState struct {
	verifiedRank int
	result       *Result
}

// WithState installs a per-request verification cache. The HTTP middleware
// calls this once per request.
func WithState(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), stateKey{}, &requestState{}))
}

func state(r *http.Request) *requestState {
	if s, ok := r.Context().Value(stateKey{}).(*requestState); ok {
		return s
	}
	return nil
}

func rank(req string) int {
	switch req {
	case "none":
		return 0
	case "account":
		return 2
	default:
		return 1
	}
}

// Verify implements the equivalent of sec_guard.
func (g *Guard) Verify(r *http.Request, opts Options) *Result {
	require := opts.Require
	if require == "" {
		require = "device"
	}
	rankWant := rank(require)
	if st := state(r); st != nil && st.verifiedRank >= rankWant && st.result != nil {
		if extra := g.extras(r, st.result.Ctx, opts); extra != nil {
			return extra
		}
		return st.result
	}

	ip := httpx.ClientIP(r)
	method := strings.ToUpper(r.Method)
	path := RequestPath(r)
	query := r.URL.RawQuery
	body := httpx.Body(r)
	ts := r.Header.Get("X-Am-Ts")
	nonce := r.Header.Get("X-Am-Nonce")
	sign := r.Header.Get("X-Am-Sign")
	ticket := r.Header.Get("X-Am-Ticket")
	reqApp := r.Header.Get("X-Am-App")

	enforce := g.cfg.Enforce

	if remain := g.banRemaining(r.Context(), "ip:"+ip); remain > 0 {
		return fail(429, fmt.Sprintf("请求被拒绝（%d 秒后重试）", remain))
	}

	if !opts.SkipRate {
		bucket := opts.Bucket
		if bucket == "" {
			bucket = method + ":" + path
		}
		limit := g.cfg.RatePerIP
		if limit <= 0 {
			limit = 150
		}
		count := g.rateHit(r.Context(), "ip", bucket+"|"+ip, g.cfg.RateWindow)
		if count > int64(limit) {
			banSec := g.strike(r.Context(), "ip:"+ip)
			if enforce {
				msg := "请求过于频繁，请稍后再试"
				if banSec > 0 {
					msg += "（已临时限制）"
				}
				return fail(429, msg)
			}
		}
	}

	if require == "none" {
		return ok(Ctx{IP: ip})
	}

	noSignAtAll := ts == "" && sign == "" && ticket == "" && nonce == ""
	if noSignAtAll && g.cfg.LegacyGraceUnix > 0 && time.Now().Unix() < g.cfg.LegacyGraceUnix {
		limit := g.cfg.LegacyRatePerIP
		if limit <= 0 {
			limit = 30
		}
		count := g.rateHit(r.Context(), "legacy", "ip|"+ip, g.cfg.RateWindow)
		if count > int64(limit) && enforce {
			g.strike(r.Context(), "ip:"+ip)
			return fail(429, "请求过于频繁，请稍后再试")
		}
		ctx := Ctx{IP: ip, Legacy: true, Scope: "app"}
		if extra := g.extras(r, ctx, opts); extra != nil {
			return extra
		}
		res := ok(ctx)
		stash(r, rankWant, res)
		return res
	}

	if ts == "" || !isDigits(ts) {
		return fail(401, "缺少签名时间戳")
	}
	skew := g.cfg.SignSkew
	if skew <= 0 {
		skew = 300
	}
	tsN, _ := strconv.ParseInt(ts, 10, 64)
	diff := time.Now().Unix() - tsN
	if diff < 0 {
		diff = -diff
	}
	if diff > int64(skew) {
		return fail(401, "签名时间戳超出允许范围")
	}

	if nonce == "" || !isHexLen(nonce, 16, 64) {
		return fail(401, "缺少签名随机数")
	}
	if reqApp != "" && reqApp != g.cfg.AppID {
		return fail(401, "应用标识无效")
	}
	if ticket == "" {
		return fail(401, "缺少设备凭证")
	}
	rec := g.loadTicket(r.Context(), ticket)
	if rec == nil {
		return fail(401, "设备凭证无效或已过期")
	}

	canonical := Canonical(method, path, query, body, ts, nonce)
	if !verifySign(rec.SessionKey, canonical, sign) {
		g.strike(r.Context(), "dev:"+rec.DeviceHash)
		return fail(401, "签名校验失败")
	}
	if !g.nonceAccept(r.Context(), nonce) {
		return fail(401, "请求已过期（重复的随机数）")
	}

	scope := rec.Scope
	if scope == "" {
		scope = "app"
	}
	if opts.Scope != "" && scope != opts.Scope {
		return fail(403, "当前凭证无权访问该接口")
	}
	if scope == "web" && rec.BindIP != "" && rec.BindIP != ip {
		g.strike(r.Context(), "dev:"+rec.DeviceHash)
		return fail(401, "凭证与来源不匹配，请刷新页面")
	}

	if rec.DeviceHash != "" && !opts.SkipRate {
		bucket := opts.Bucket
		if bucket == "" {
			bucket = method + ":" + path
		}
		limit := g.cfg.RatePerDevice
		if scope == "web" {
			limit = g.cfg.RatePerWeb
		}
		if limit <= 0 {
			limit = 60
		}
		count := g.rateHit(r.Context(), "dev", bucket+"|"+rec.DeviceHash, g.cfg.RateWindow)
		if count > int64(limit) {
			banSec := g.strike(r.Context(), "dev:"+rec.DeviceHash)
			if enforce {
				msg := "请求过于频繁，请稍后再试"
				if banSec > 0 {
					msg += "（已临时限制）"
				}
				return fail(429, msg)
			}
		}
	}
	if rec.DeviceHash != "" && g.banRemaining(r.Context(), "dev:"+rec.DeviceHash) > 0 {
		return fail(429, "设备已被临时限制，请稍后再试")
	}

	g.touchTicket(r.Context(), ticket, rec)

	ctx := Ctx{IP: ip, Ticket: ticket, DeviceHash: rec.DeviceHash, KeyID: rec.KeyID, Scope: scope, RoomID: rec.RoomID}
	res := ok(ctx)
	if extra := g.extras(r, ctx, opts); extra != nil {
		return extra
	}
	stash(r, rankWant, res)
	return res
}

func (g *Guard) extras(r *http.Request, ctx Ctx, opts Options) *Result {
	if opts.Scope != "" && ctx.Scope != opts.Scope {
		return fail(403, "当前凭证无权访问该接口")
	}
	if opts.Require == "account" {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			return fail(401, "需要登录")
		}
		token := strings.TrimSpace(auth[len("Bearer "):])
		if token == "" {
			return fail(401, "需要登录")
		}
		ctx.Account = &Account{Token: token}
	}
	return nil
}

func stash(r *http.Request, rk int, res *Result) {
	if st := state(r); st != nil {
		st.verifiedRank = rk
		st.result = res
	}
}

func (g *Guard) rateHit(ctx context.Context, bucket, id string, windowSec int) int64 {
	if windowSec <= 0 {
		windowSec = 10
	}
	n, err := g.kv.SlidingWindow(ctx, "sec:rate:"+bucket+":"+id, time.Now(), time.Duration(windowSec)*time.Second)
	if err != nil {
		return 0
	}
	return n
}

func (g *Guard) strike(ctx context.Context, id string) int {
	ttl := time.Hour
	n, err := g.kv.Incr(ctx, "sec:strike:"+id, ttl)
	if err != nil {
		return 0
	}
	strikes := g.cfg.RateStrikes
	if strikes <= 0 {
		strikes = 5
	}
	if n >= int64(strikes) {
		ban := g.cfg.BanSeconds
		if ban <= 0 {
			ban = 900
		}
		_ = g.kv.Set(ctx, "sec:ban:"+id, strconv.FormatInt(time.Now().Unix()+int64(ban), 10), time.Duration(ban)*time.Second)
		return ban
	}
	return 0
}

func (g *Guard) banRemaining(ctx context.Context, id string) int64 {
	v, err := g.kv.Get(ctx, "sec:ban:"+id)
	if err != nil {
		return 0
	}
	until, _ := strconv.ParseInt(v, 10, 64)
	remain := until - time.Now().Unix()
	if remain < 0 {
		return 0
	}
	return remain
}

func (g *Guard) nonceAccept(ctx context.Context, nonce string) bool {
	ttl := g.cfg.NonceTTL
	if ttl <= 0 {
		ttl = 600
	}
	ok, err := g.kv.SetNX(ctx, "sec:nonce:"+strings.ToLower(nonce), "1", time.Duration(ttl)*time.Second)
	if err != nil {
		return true // fail-open like PHP when the shard cannot be written
	}
	return ok
}

func (g *Guard) loadTicket(ctx context.Context, ticket string) *Ticket {
	if !isHexLen(ticket, 48, 48) {
		return nil
	}
	raw, err := g.kv.Get(ctx, "sec:ticket:"+ticket)
	if err != nil {
		return nil
	}
	var t Ticket
	if json.Unmarshal([]byte(raw), &t) != nil {
		return nil
	}
	if t.ExpiresAt < time.Now().Unix() {
		return nil
	}
	return &t
}

// IssueTicket creates a device or web ticket.
func (g *Guard) IssueTicket(ctx context.Context, deviceHash, keyID string, meta Ticket) (ticket string, sessionKey string, expiresAt int64) {
	ttl := meta.ExpiresAt
	if ttl <= 0 || ttl > time.Now().Unix()+31536000 {
		ttl = int64(g.cfg.TicketTTL)
		if ttl <= 0 {
			ttl = 604800
		}
	} else {
		ttl = ttl - time.Now().Unix()
	}
	ticket = randomHex(24)
	sessionKey = randomHex(32)
	now := time.Now().Unix()
	meta.DeviceHash = deviceHash
	meta.KeyID = keyID
	meta.SessionKey = sessionKey
	if meta.Scope == "" {
		meta.Scope = "app"
	}
	meta.IssuedAt = now
	meta.ExpiresAt = now + ttl
	meta.LastSeen = now
	raw, _ := json.Marshal(meta)
	_ = g.kv.Set(ctx, "sec:ticket:"+ticket, string(raw), time.Duration(ttl)*time.Second)
	return ticket, sessionKey, meta.ExpiresAt
}

func (g *Guard) RevokeTicket(ctx context.Context, ticket string) {
	_ = g.kv.Del(ctx, "sec:ticket:"+ticket)
}

func (g *Guard) touchTicket(ctx context.Context, ticket string, t *Ticket) {
	now := time.Now().Unix()
	if now-t.LastSeen < 300 {
		return
	}
	t.LastSeen = now
	t.Hits++
	raw, _ := json.Marshal(t)
	ttl := time.Duration(t.ExpiresAt-now) * time.Second
	if ttl > 0 {
		_ = g.kv.Set(ctx, "sec:ticket:"+ticket, string(raw), ttl)
	}
}

// Reject writes the module-style rejection body.
func Reject(w http.ResponseWriter, res *Result) {
	status := res.Code
	if status != 401 {
		status = 429
	}
	httpx.JSON(w, status, map[string]any{"code": res.Code, "msg": res.Msg})
}

func fail(code int, msg string) *Result { return &Result{OK: false, Code: code, Msg: msg} }
func ok(ctx Ctx) *Result                { return &Result{OK: true, Code: 0, Ctx: ctx} }

// Canonical builds METHOD\nPATH\nSORTED_QUERY\nSHA256(BODY)\nTS\nNONCE.
func Canonical(method, path, query string, body []byte, ts, nonce string) string {
	sum := sha256.Sum256(body)
	return strings.Join([]string{
		strings.ToUpper(method),
		path,
		SortedQuery(query),
		hex.EncodeToString(sum[:]),
		ts,
		nonce,
	}, "\n")
}

func SortedQuery(query string) string {
	if query == "" {
		return ""
	}
	parts := strings.Split(query, "&")
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

func verifySign(secret, canonical, sign string) bool {
	if !isHexLen(sign, 64, 64) {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(canonical))
	want := hex.EncodeToString(m.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(sign))) == 1
}

func RequestPath(r *http.Request) string {
	uri := r.RequestURI
	if i := strings.IndexByte(uri, '?'); i >= 0 {
		uri = uri[:i]
	}
	if uri == "" {
		uri = r.URL.EscapedPath()
	}
	if uri == "" {
		uri = "/"
	}
	return uri
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isHexLen(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

var errGuard = errors.New("security guard rejected")

// GuardMiddleware reads and caches the body, installs per-request state and
// makes Body available to handlers. It does not enforce auth by itself.
func GuardMiddleware(maxBody int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = WithState(r)
		if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) {
			nr, b, err := httpx.ReadAndCacheBody(r, maxBody)
			if err != nil {
				httpx.Fail(w, http.StatusRequestEntityTooLarge, "请求体过大")
				return
			}
			r = nr
			r.Body = io.NopCloser(bytes.NewReader(b))
			r.ContentLength = int64(len(b))
		}
		next.ServeHTTP(w, r)
	})
}
