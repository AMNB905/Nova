package system

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ammusic/internal/cookie"
)

//go:embed qs_qr_helper.mjs
var qsQRHelperSource []byte

const (
	qsQRHelperName     = "qs_qr_helper.mjs"
	qsQRTicketTTL      = 5 * time.Minute
	qsQRTicketIdleTTL  = 8 * time.Minute
	qsQRCreateTimeout  = 75 * time.Second
	qsQRCheckTimeout   = 45 * time.Second
	qsQRMaxStoredTix   = 8
	qsQRCreateAttempts = 1
)

type qsQRProc struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	out      *bufio.Reader
	done     chan struct{}
	mu       sync.Mutex
	nextID   int
	closed   bool
	stopOnce sync.Once
}

type qsQRTicket struct {
	id         string
	proc       *qsQRProc
	trace      string
	token      string
	isFrontier bool
	createdAt  time.Time
	expiresAt  time.Time
	lastSeen   time.Time
}

type qsQRManager struct {
	mu      sync.Mutex
	tickets map[string]*qsQRTicket
	once    sync.Once
}

var qsQRs = &qsQRManager{tickets: map[string]*qsQRTicket{}}

func (m *qsQRManager) cleanupLocked(now time.Time) {
	for id, t := range m.tickets {
		if now.After(t.expiresAt.Add(2*time.Minute)) || now.Sub(t.lastSeen) > qsQRTicketIdleTTL {
			delete(m.tickets, id)
			t.proc.stop()
		}
	}
}

func (m *qsQRManager) startJanitor() {
	m.once.Do(func() {
		go func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for now := range ticker.C {
				m.mu.Lock()
				m.cleanupLocked(now)
				m.mu.Unlock()
			}
		}()
	})
}

func (m *qsQRManager) put(t *qsQRTicket) {
	m.startJanitor()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.cleanupLocked(now)
	for len(m.tickets) >= qsQRMaxStoredTix {
		var oldestID string
		var oldest time.Time
		for id, existing := range m.tickets {
			if oldestID == "" || existing.createdAt.Before(oldest) {
				oldestID, oldest = id, existing.createdAt
			}
		}
		if oldestID == "" {
			break
		}
		old := m.tickets[oldestID]
		delete(m.tickets, oldestID)
		old.proc.stop()
	}
	m.tickets[t.id] = t
}

func (m *qsQRManager) get(id string) *qsQRTicket {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tickets[id]
	if t != nil {
		t.lastSeen = time.Now()
	}
	return t
}

func (m *qsQRManager) remove(id string, stop bool) *qsQRTicket {
	m.mu.Lock()
	t := m.tickets[id]
	if t != nil {
		delete(m.tickets, id)
	}
	m.mu.Unlock()
	if t != nil && stop {
		t.proc.stop()
	}
	return t
}

func (p *qsQRProc) call(cmd map[string]any, timeout time.Duration) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("汽水登录会话已结束")
	}
	p.nextID++
	cmd["id"] = p.nextID
	line, err := json.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		p.closed = true
		return nil, fmt.Errorf("汽水登录助手写入失败：%w", err)
	}
	type readResult struct {
		line []byte
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		b, err := p.out.ReadBytes('\n')
		ch <- readResult{line: b, err: err}
	}()
	select {
	case res := <-ch:
		if res.err != nil && len(bytes.TrimSpace(res.line)) == 0 {
			return nil, fmt.Errorf("汽水登录助手已退出：%w", res.err)
		}
		var reply map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(res.line), &reply); err != nil {
			return nil, fmt.Errorf("汽水登录助手响应异常：%w", err)
		}
		return reply, nil
	case <-time.After(timeout):
		p.closed = true
		go p.stop()
		return nil, errors.New("汽水登录处理超时，请重试")
	}
}

func (p *qsQRProc) stop() {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		if !p.closed {
			p.closed = true
			cmd := map[string]any{"id": p.nextID + 1, "cmd": "close"}
			if line, err := json.Marshal(cmd); err == nil {
				_, _ = p.stdin.Write(append(line, '\n'))
			}
		}
		p.mu.Unlock()
		select {
		case <-p.done:
			return
		case <-time.After(1500 * time.Millisecond):
		}
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		select {
		case <-p.done:
		case <-time.After(500 * time.Millisecond):
		}
		_ = p.stdin.Close()
	})
}

func (s *srv) qsHelperPath() (string, error) {
	dir := s.dir
	if strings.TrimSpace(dir) == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, qsQRHelperName)
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, qsQRHelperSource) {
		return path, nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, qsQRHelperSource, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			return "", err2
		}
	}
	return path, nil
}

func qsFindNode() (string, error) {
	if p := strings.TrimSpace(os.Getenv("NOVA_NODE")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	candidates := []string{
		`C:\Users\Administrator\qishui-signer\nodejs\node-v22.12.0-win-x64\node.exe`,
		`C:\Program Files\nodejs\node.exe`,
		`C:\Program Files (x86)\nodejs\node.exe`,
	}
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	if p, err := exec.LookPath("node"); err == nil {
		return p, nil
	}
	return "", errors.New("未找到 Node.js 运行环境，无法启动汽水扫码登录")
}

func (s *srv) startQSQRProc(ctx context.Context) (*qsQRProc, error) {
	script, err := s.qsHelperPath()
	if err != nil {
		return nil, fmt.Errorf("写入汽水登录组件失败：%w", err)
	}
	node, err := qsFindNode()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, node, script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动汽水登录助手失败：%w", err)
	}
	proc := &qsQRProc{
		cmd:   cmd,
		stdin: stdin,
		out:   bufio.NewReaderSize(stdout, 64*1024),
		done:  make(chan struct{}),
	}
	go func() {
		_ = cmd.Wait()
		close(proc.done)
	}()
	return proc, nil
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func asString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	return ""
}

func asBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true") || v == "1"
	default:
		return false
	}
}

func asInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	default:
		return 0
	}
}

// actionQSQRCreate creates a Qishui Passport Web QR login ticket. The official
// Passport Web security SDK runs in a hidden local browser, so the QR image and
// polling requests carry valid a_bogus/msToken and first-party cookies.
func (s *srv) actionQSQRCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET 或 POST")
		return
	}
	if s.d == nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "上游服务尚未初始化")
		return
	}
	var lastErr error
	for attempt := 0; attempt < qsQRCreateAttempts; attempt++ {
		proc, err := s.startQSQRProc(r.Context())
		if err != nil {
			lastErr = err
			continue
		}
		trace := randomToken(4)
		reply, err := proc.call(map[string]any{
			"cmd": "create", "trace": trace, "next": "https://api.qishui.com",
		}, qsQRCreateTimeout)
		if err != nil {
			proc.stop()
			lastErr = err
			continue
		}
		if ok, _ := reply["ok"].(bool); !ok {
			proc.stop()
			message := asString(reply, "message")
			if message == "" {
				message = "汽水二维码生成失败"
			}
			lastErr = errors.New(message)
			if asBool(reply, "verificationRequired") {
				break
			}
			continue
		}
		token := strings.TrimSpace(asString(reply, "token"))
		image := strings.TrimSpace(asString(reply, "qrcode"))
		if token == "" || image == "" {
			proc.stop()
			lastErr = errors.New("汽水二维码返回不完整")
			continue
		}
		now := time.Now()
		expiresAt := now.Add(qsQRTicketTTL)
		if ms := asInt64(reply, "expiresAt"); ms > now.UnixMilli() {
			expiresAt = time.UnixMilli(ms)
			if max := now.Add(qsQRTicketTTL); expiresAt.After(max) {
				expiresAt = max
			}
		}
		id := randomToken(16)
		ticket := &qsQRTicket{
			id: id, proc: proc, trace: trace, token: token,
			isFrontier: asBool(reply, "isFrontier"),
			createdAt:  now, expiresAt: expiresAt, lastSeen: now,
		}
		qsQRs.put(ticket)
		writeJSON(w, http.StatusOK, map[string]any{
			"code": 0, "ticket": id, "content": "",
			"expiresAt": expiresAt.UnixMilli(), "image": image,
		})
		return
	}
	if lastErr == nil {
		lastErr = errors.New("汽水二维码生成失败")
	}
	writeCode(w, http.StatusBadGateway, 502, lastErr.Error())
}

// actionQSQRCheck polls a Qishui QR login ticket and saves the qsCookie slot on success.
func (s *srv) actionQSQRCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET")
		return
	}
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket == "" {
		writeCode(w, http.StatusBadRequest, 400, "缺少 ticket 参数")
		return
	}
	t := qsQRs.get(ticket)
	if t == nil {
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": "expired", "message": "二维码已过期，请重新生成"})
		return
	}
	if time.Now().After(t.expiresAt) {
		qsQRs.remove(ticket, true)
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": "expired", "message": "二维码已过期，请重新生成"})
		return
	}
	reply, err := t.proc.call(map[string]any{"cmd": "check"}, qsQRCheckTimeout)
	if err != nil {
		qsQRs.remove(ticket, true)
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	status := strings.TrimSpace(asString(reply, "status"))
	ok, _ := reply["ok"].(bool)
	if !ok {
		qsQRs.remove(ticket, true)
		status = "failed"
		message := asString(reply, "message")
		if message == "" {
			message = "汽水扫码登录失败，请重新生成二维码"
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": status, "message": message})
		return
	}
	switch status {
	case "confirmed":
		cookieValue := strings.TrimSpace(asString(reply, "cookies"))
		qsQRs.remove(ticket, true)
		if cookieValue == "" {
			writeCode(w, http.StatusBadGateway, 502, "汽水登录成功，但未返回账号凭据")
			return
		}
		if s.d.Cookies == nil {
			writeCode(w, http.StatusServiceUnavailable, 503, "凭据存储尚未初始化")
			return
		}
		out, err := s.d.Cookies.SaveDetailed(r.Context(), cookie.QS, cookieValue)
		if err != nil {
			s.qrPersistFailed(w, cookie.QS, cookieValue, err, "汽水音乐")
			return
		}
		message := "扫码登录成功，已保存到「汽水音乐」"
		if len(out.Warnings) > 0 {
			message = "扫码登录成功，已保存到本机文件，但 Redis 同步未完成：" + strings.Join(out.Warnings, "；")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"code": 0, "status": "success", "message": message,
			"session": map[string]any{}, "meta": out, "items": s.cookieList(r),
		})
	case "waiting", "scanned":
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": status})
	case "expired":
		qsQRs.remove(ticket, true)
		message := asString(reply, "message")
		if message == "" {
			message = "二维码已过期，请重新生成"
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": "expired", "message": message})
	default:
		qsQRs.remove(ticket, true)
		message := asString(reply, "message")
		if message == "" {
			message = "汽水扫码登录失败，请重新生成二维码"
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": "failed", "message": message})
	}
}
