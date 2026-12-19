package bd

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

const (
	bodianQRContentPrefix = "https://bodian-oia.kuwo.cn/bodian/download.html?pageName=login_pc&pt=3&id="
	bodianQRTTL           = 3 * time.Minute
	bodianQRLoginAttempts = 3
)

// ErrQRNotFound 表示二维码票据不存在或已过期。
var ErrQRNotFound = errors.New("二维码票据不存在或已过期，请重新获取")

type qrLoginTicket struct {
	TicketID  string `json:"ticket"`
	DevID     string `json:"-"`
	QRCode    string `json:"-"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"createdAt"`
	ExpiresAt int64  `json:"expiresAt"`
}

type QRLoginTicket = qrLoginTicket

type QRLoginStatus struct {
	Status  string   `json:"status"`
	Message string   `json:"message,omitempty"`
	Session *Session `json:"session,omitempty"`
}

type qrStore struct {
	mu    sync.Mutex
	items map[string]*qrLoginTicket
}

func newQRStore() *qrStore {
	return &qrStore{items: map[string]*qrLoginTicket{}}
}

func (st *qrStore) put(t *qrLoginTicket) {
	if st == nil || t == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.items == nil {
		st.items = map[string]*qrLoginTicket{}
	}
	now := time.Now().UnixMilli()
	for id, item := range st.items {
		if item.ExpiresAt > 0 && item.ExpiresAt < now {
			delete(st.items, id)
		}
	}
	st.items[t.TicketID] = t
}

func (st *qrStore) get(ticketID string) (*qrLoginTicket, bool) {
	if st == nil {
		return nil, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.items[ticketID]
	if !ok || t == nil {
		return nil, false
	}
	if t.ExpiresAt > 0 && time.Now().UnixMilli() > t.ExpiresAt {
		delete(st.items, ticketID)
		return nil, false
	}
	cp := *t
	return &cp, true
}

func (st *qrStore) delete(ticketID string) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.items, ticketID)
}

func (s *service) qrStore() *qrStore {
	if s.qr == nil {
		s.qr = newQRStore()
	}
	return s.qr
}

func (s *service) createBodianQR(ctx context.Context) (*qrLoginTicket, error) {
	devID := randomHex(16)
	data, err := s.winAPI(ctx, http.MethodGet, "ucenter/login/qrCode", nil, nil, nil, devID, nil)
	if err != nil {
		return nil, err
	}
	qrCode := jText(data, "qrCode", "qrcode", "code")
	if qrCode == "" {
		return nil, errors.New("波点登录服务未返回二维码内容")
	}
	now := time.Now().UnixMilli()
	ticket := &qrLoginTicket{
		TicketID:  randomHex(16),
		DevID:     devID,
		QRCode:    qrCode,
		Content:   bodianQRContentPrefix + qrCode,
		CreatedAt: now,
		ExpiresAt: now + bodianQRTTL.Milliseconds(),
	}
	s.qrStore().put(ticket)
	return ticket, nil
}

func (s *service) checkBodianQR(ctx context.Context, ticketID string) (*QRLoginStatus, error) {
	state, ok := s.qrStore().get(strings.TrimSpace(ticketID))
	if !ok {
		return nil, ErrQRNotFound
	}
	data, err := s.winAPI(ctx, http.MethodGet, "ucenter/login/qrCodeStatus", [][2]string{
		{"qrCode", state.QRCode},
	}, nil, nil, state.DevID, nil)
	if err != nil {
		return nil, err
	}
	status := jInt(data, "status")
	switch status {
	case 1:
		return &QRLoginStatus{Status: "waiting", Message: "等待扫码"}, nil
	case 2:
		s.qrStore().delete(state.TicketID)
		return &QRLoginStatus{Status: "expired", Message: "二维码已过期，请重新生成"}, nil
	case 3:
		return s.finishBodianQRLogin(ctx, state)
	default:
		return &QRLoginStatus{Status: "waiting", Message: "等待扫码"}, nil
	}
}

func (s *service) finishBodianQRLogin(ctx context.Context, state *qrLoginTicket) (*QRLoginStatus, error) {
	var lastErr error
	for attempt := 0; attempt < bodianQRLoginAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		data, err := s.winAPI(ctx, http.MethodPost, "ucenter/users/login", nil, map[string]any{
			"authType": 10,
			"qrCode":   state.QRCode,
		}, nil, state.DevID, nil)
		if err != nil {
			lastErr = err
			if bdIsSignedOut(err) {
				break
			}
			continue
		}
		userInfo := jObj(data, "userInfo", "userinfo")
		uid := rawIDText(data, "id", "userId", "uid")
		if uid == "" && userInfo != nil {
			uid = rawIDText(userInfo, "id", "userId", "uid")
		}
		token := jText(data, "token")
		if token == "" && userInfo != nil {
			token = jText(userInfo, "token")
		}
		if !positiveDigits(uid) || token == "" {
			lastErr = errors.New("波点登录响应缺少 uid/token")
			continue
		}
		now := time.Now()
		cred := &Credentials{
			UID:       uid,
			Token:     token,
			DevID:     state.DevID,
			UpdatedAt: now.UTC().Format(time.RFC3339),
		}
		if err := s.creds.Save(cred, now); err != nil {
			return &QRLoginStatus{Status: "failed", Message: "保存波点登录凭证失败：" + err.Error()}, nil
		}
		nickname := jText(userInfo, "nickname", "name")
		if nickname == "" {
			nickname = jText(data, "nickname", "name")
		}
		headImg := ""
		if userInfo != nil {
			headImg = jText(userInfo, "headImg", "headImgUrl", "avatar", "pic")
		}
		if headImg == "" {
			headImg = jText(data, "headImg", "headImgUrl", "avatar", "pic")
		}
		profile := accountProfile{
			UID:       uid,
			Nickname:  nickname,
			AvatarURL: bdArtworkURL(headImg),
			UpdatedAt: now.UnixMilli(),
		}
		s.storeProfile(profile)
		s.qrStore().delete(state.TicketID)
		s.clearCommentsCache()
		s.notifyCheckIn()
		sess := s.sessionFor(ctx, cred, true)
		return &QRLoginStatus{Status: "success", Message: "登录成功", Session: &sess}, nil
	}
	s.qrStore().delete(state.TicketID)
	msg := "波点登录失败，请重新生成二维码"
	if lastErr != nil {
		msg = "波点登录失败：" + lastErr.Error()
	}
	return &QRLoginStatus{Status: "failed", Message: msg}, nil
}

func (s *service) qrPNG(ticketID string) ([]byte, error) {
	state, ok := s.qrStore().get(ticketID)
	if !ok || state.Content == "" {
		return nil, ErrQRNotFound
	}
	return qrcode.Encode(state.Content, qrcode.Medium, 360)
}

func (s *service) qrDataURL(ticketID string) (string, error) {
	raw, err := s.qrPNG(ticketID)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// QRCreate 供后台管理面板调用：创建波点扫码登录并返回票据与二维码 data URL。
func QRCreate(ctx context.Context) (*QRLoginTicket, string, error) {
	s := defaultService()
	if s == nil {
		return nil, "", errors.New("波点服务未初始化")
	}
	ticket, err := s.createBodianQR(ctx)
	if err != nil {
		return nil, "", err
	}
	image, err := s.qrDataURL(ticket.TicketID)
	if err != nil {
		return nil, "", err
	}
	return ticket, image, nil
}

// QRCheck 供后台管理面板轮询波点扫码登录状态。
func QRCheck(ctx context.Context, ticketID string) (*QRLoginStatus, error) {
	s := defaultService()
	if s == nil {
		return nil, errors.New("波点服务未初始化")
	}
	return s.checkBodianQR(ctx, ticketID)
}
