package wy

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"ammusic/internal/cookie"
	"ammusic/internal/deps"
)

// QRLoginTicket is the admin panel view of a NetEase QR login session.
type QRLoginTicket struct {
	Key     string `json:"key"`
	URL     string `json:"url"`
	Channel string `json:"channel,omitempty"`
}

// QRLoginStatus is the admin panel view of a NetEase QR login poll result.
type QRLoginStatus struct {
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	UID       string `json:"uid,omitempty"`
	Nickname  string `json:"nickname,omitempty"`
	AvatarURL string `json:"avatarUrl,omitempty"`
	Cookie    string `json:"cookie,omitempty"`
}

// QRCreate starts a NetEase Cloud Music QR login for the admin panel.
func QRCreate(ctx context.Context, d *deps.Deps) (*QRLoginTicket, error) {
	if d == nil || d.Up == nil {
		return nil, errors.New("网易云上游客户端未配置")
	}
	serviceCookie := ""
	if d.Cookies != nil {
		serviceCookie = d.Cookies.Get(ctx, cookie.WY)
	}
	c := newClient(ctx, d, serviceCookie)
	qr, err := c.loginQrUnikey()
	if err != nil {
		return nil, err
	}
	if qr.unikey == "" || qr.qrurl == "" {
		return nil, errors.New("网易云登录二维码数据不完整")
	}
	return &QRLoginTicket{Key: qr.unikey, URL: qr.qrurl, Channel: qr.channel}, nil
}

// QRCheck polls a NetEase QR login session. On success it returns the
// personal login cookie; persisting it to the global slot is left to the
// explicit admin flow.
func QRCheck(ctx context.Context, d *deps.Deps, key string) (*QRLoginStatus, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("缺少网易云扫码票据")
	}
	if d == nil || d.Up == nil {
		return nil, errors.New("网易云上游客户端未配置")
	}
	serviceCookie := ""
	if d.Cookies != nil {
		serviceCookie = d.Cookies.Get(ctx, cookie.WY)
	}
	c := newClient(ctx, d, serviceCookie)
	j, err := c.loginQrCheck(key)
	if err != nil {
		return nil, err
	}
	code := int(intVal(j["code"]))
	switch code {
	case 800:
		return &QRLoginStatus{Status: "expired", Message: "二维码已过期，请重新生成"}, nil
	case 801:
		return &QRLoginStatus{Status: "waiting", Message: "等待扫码"}, nil
	case 802:
		return &QRLoginStatus{Status: "scanned", Message: "已扫码，请在手机上确认登录"}, nil
	case 803:
		raw := cookieStringFromLines(cookieLines(j["cookie"]))
		if raw == "" {
			return &QRLoginStatus{Status: "failed", Message: "网易云扫码成功，但登录票据不完整"}, nil
		}
		return &QRLoginStatus{
			Status:    "success",
			Message:   "登录成功",
			UID:       strings.TrimSpace(sget(j, "uid")),
			Nickname:  strings.TrimSpace(sget(j, "nickname")),
			AvatarURL: forceHTTPS(strings.TrimSpace(sget(j, "avatarUrl"))),
			Cookie:    raw,
		}, nil
	default:
		msg := strings.TrimSpace(sget(j, "message"))
		if msg == "" {
			msg = fmt.Sprintf("网易云登录状态异常（%d）", code)
		}
		return &QRLoginStatus{Status: "failed", Message: msg}, nil
	}
}
