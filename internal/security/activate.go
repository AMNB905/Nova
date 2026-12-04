package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ammusic/internal/config"
	"ammusic/internal/httpx"
)

const defaultAppSecret = "9f2c7a41d8e35b60c1f4a7d92e6b8035f1c8a4d7e2b9063f5a8c1d4e7b2093f6"

type activateOut struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

func activateReply(w http.ResponseWriter, status, code int, msg string, data any, warn bool) {
	if data != nil {
		if m, ok := data.(map[string]any); ok && warn {
			m["securityWarning"] = "服务端仍在使用内置默认密钥，请按 security/config.example.php 的说明替换并轮换"
		}
	}
	httpx.JSON(w, status, activateOut{Code: code, Msg: msg, Data: data})
}

// ActivateHandler implements /security/activate.php (activate + refresh).
func (g *Guard) ActivateHandler(cfg config.SecurityConfig) http.Handler {
	defaultKey := false
	if s, ok := cfg.Keyring["k1"]; ok && s == defaultAppSecret {
		defaultKey = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		action := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("action")))
		if action == "" {
			action = "activate"
		}
		if action == "refresh" {
			g.activateRefresh(w, r, defaultKey)
			return
		}
		g.activate(w, r, cfg, defaultKey)
	})
}

func (g *Guard) activateRefresh(w http.ResponseWriter, r *http.Request, warn bool) {
	res := g.Verify(r, Options{Require: "device", Bucket: "activate"})
	if !res.OK {
		activateReply(w, 401, res.Code, res.Msg, nil, warn)
		return
	}
	var body struct {
		FP map[string]any `json:"fp"`
	}
	_ = json.Unmarshal(httpx.Body(r), &body)
	hash := deviceHash(body.FP)
	if hash == "" || hash != res.Ctx.DeviceHash {
		g.RevokeTicket(r.Context(), res.Ctx.Ticket)
		activateReply(w, 401, 401, "设备指纹不一致，凭证已吊销", nil, warn)
		return
	}
	g.RevokeTicket(r.Context(), res.Ctx.Ticket)
	ticket, session, expires := g.IssueTicket(r.Context(), hash, res.Ctx.KeyID, Ticket{
		UA: r.Header.Get("User-Agent"), IP: httpx.ClientIP(r), Scope: "app",
	})
	activateReply(w, 200, 0, "ok", map[string]any{
		"ticket": ticket, "sessionKey": session, "keyId": res.Ctx.KeyID,
		"expiresAt": expires, "serverTime": time.Now().Unix(),
	}, warn)
}

func (g *Guard) activate(w http.ResponseWriter, r *http.Request, cfg config.SecurityConfig, warn bool) {
	if r.Method != http.MethodPost {
		activateReply(w, 405, 405, "请使用 POST", nil, warn)
		return
	}
	ctx := r.Context()
	ip := httpx.ClientIP(r)
	if remain := g.banRemaining(ctx, "ip:"+ip); remain > 0 {
		activateReply(w, 429, 429, "请求被拒绝，请稍后再试", nil, warn)
		return
	}
	limit := g.cfg.RatePerIP
	if limit < 30 {
		limit = 30
	}
	window := g.cfg.RateWindow
	if window <= 0 {
		window = 10
	}
	if n, err := g.kv.SlidingWindow(ctx, "sec:rate:activate:"+ip, time.Now(), time.Duration(window)*time.Second); err == nil && n > int64(limit) {
		if g.cfg.Enforce {
			g.strike(ctx, "ip:"+ip)
			activateReply(w, 429, 429, "激活过于频繁，请稍后再试", nil, warn)
			return
		}
	}
	raw := httpx.Body(r)
	if len(raw) == 0 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		raw = b
	}
	var body struct {
		KeyID string          `json:"keyId"`
		TS    json.RawMessage `json:"ts"`
		Nonce string          `json:"nonce"`
		FP    map[string]any  `json:"fp"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		activateReply(w, 400, 400, "请求体必须是 JSON", nil, warn)
		return
	}
	ts := strings.Trim(string(body.TS), "\" ")
	if body.KeyID == "" || ts == "" || body.Nonce == "" {
		activateReply(w, 400, 400, "缺少 keyId / ts / nonce", nil, warn)
		return
	}
	secret, ok := cfg.Keyring[body.KeyID]
	if body.KeyID == "k1" && cfg.Keyring == nil {
		secret, ok = defaultAppSecret, true
	}
	if !ok {
		activateReply(w, 401, 401, "该版本已停止支持，请更新应用", nil, warn)
		return
	}
	tsN, err := strconv.ParseInt(ts, 10, 64)
	skew := g.cfg.SignSkew
	if skew <= 0 {
		skew = 300
	}
	diff := time.Now().Unix() - tsN
	if err != nil || diff < -int64(skew) || diff > int64(skew) {
		activateReply(w, 401, 401, "时间戳超出允许范围，请检查设备时间", nil, warn)
		return
	}
	canonical := Canonical(r.Method, RequestPath(r), r.URL.RawQuery, raw, ts, body.Nonce)
	if !verifySign(secret, canonical, r.Header.Get("X-Am-Sign")) {
		g.strike(ctx, "ip:"+ip)
		activateReply(w, 401, 401, "激活签名校验失败", nil, warn)
		return
	}
	if !g.nonceAccept(ctx, body.Nonce) {
		activateReply(w, 401, 401, "请求已过期（重复的随机数）", nil, warn)
		return
	}
	hash := deviceHash(body.FP)
	if hash == "" {
		activateReply(w, 400, 400, "设备信息不完整", nil, warn)
		return
	}
	if msg := g.actGate(ctx, body.KeyID, hash, ip, cfg); msg != "" {
		activateReply(w, 429, 429, msg, nil, warn)
		return
	}
	ticket, session, expires := g.IssueTicket(ctx, hash, body.KeyID, Ticket{
		UA: r.Header.Get("User-Agent"), IP: ip, Scope: "app",
	})
	activateReply(w, 200, 0, "ok", map[string]any{
		"ticket": ticket, "sessionKey": session, "keyId": body.KeyID,
		"expiresAt": expires, "serverTime": time.Now().Unix(),
	}, warn)
}

func (g *Guard) actGate(ctx context.Context, keyID, fp, ip string, cfg config.SecurityConfig) string {
	day := time.Now().In(shanghai()).Format("20060102")
	check := func(kind, id string, limit int) bool {
		if limit <= 0 {
			return true
		}
		n, err := g.kv.Incr(ctx, "sec:act:"+day+":"+kind+":"+id, 25*time.Hour)
		if err != nil {
			return true
		}
		return n <= int64(limit)
	}
	keyLimit, ipLimit, fpLimit := cfg.ActKeyDaily, cfg.ActIPDaily, cfg.ActFPDaily
	if keyLimit <= 0 {
		keyLimit = 600
	}
	if ipLimit <= 0 {
		ipLimit = 8
	}
	if fpLimit <= 0 {
		fpLimit = 3
	}
	if !check("key", keyID, keyLimit) {
		return "本版本今日激活额度已用完，请明天再试"
	}
	if !check("ip", ip, ipLimit) {
		g.strike(ctx, "ip:"+ip)
		return "激活过于频繁（今日上限 " + strconv.Itoa(ipLimit) + " 次）"
	}
	if !check("fp", fp[:minInt(32, len(fp))], fpLimit) {
		return "该设备今日激活次数过多，请明天再试"
	}
	return ""
}

func shanghai() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func deviceHash(fp map[string]any) string {
	keys := []string{"androidId", "serial", "model", "brand", "manufacturer", "device", "board", "appId", "package"}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if v, ok := fp[k].(string); ok && v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
