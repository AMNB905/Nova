package qq

import (
	"context"
	"errors"
	"strings"

	"ammusic/internal/deps"
)

// QRLoginTicket is the admin panel view of a QQ QR login session.
type QRLoginTicket struct {
	Key       string `json:"key"`
	ImageURL  string `json:"imageUrl"`
	ExpiresAt int64  `json:"expiresAt"`
}

// QRLoginStatus is the admin panel view of a QQ QR login poll result.
type QRLoginStatus struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
	Cookie  string `json:"cookie,omitempty"`
	UIN     string `json:"uin,omitempty"`
}

// QRCreate starts a QQ Music QR login for the admin panel. It reuses the
// existing device QR implementation and returns the PNG data URL directly.
func QRCreate(ctx context.Context, d *deps.Deps) (*QRLoginTicket, error) {
	if d == nil || d.Up == nil {
		return nil, errors.New("QQ 上游客户端未配置")
	}
	s := &server{d: d}
	data, err := s.createQRLogin(ctx)
	if err != nil {
		return nil, err
	}
	key := jstr(data.get("key"))
	imageURL := jstr(data.get("image_url"))
	if key == "" || imageURL == "" {
		return nil, errors.New("QQ 登录二维码数据不完整")
	}
	expiresAt, _ := data.get("expires_at").(int64)
	if expiresAt == 0 {
		expiresAt = jint(data.get("expires_at"))
	}
	return &QRLoginTicket{
		Key:       key,
		ImageURL:  imageURL,
		ExpiresAt: expiresAt,
	}, nil
}

// QRCheck polls a QQ QR login session. On success it returns the normalized
// personal login cookie; persisting it to the global slot is left to the
// explicit admin flow.
func QRCheck(ctx context.Context, d *deps.Deps, key string) (*QRLoginStatus, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("缺少 QQ 扫码票据")
	}
	if d == nil || d.Up == nil {
		return nil, errors.New("QQ 上游客户端未配置")
	}
	s := &server{d: d}
	res, err := s.checkQRLogin(ctx, key)
	if err != nil {
		return nil, err
	}
	status := jstr(res.get("status"))
	out := &QRLoginStatus{Status: status}
	switch status {
	case "success":
		out.Cookie = strings.TrimSpace(jstr(res.get("cookie")))
		if cookies := jobj(res.get("cookies")); cookies != nil {
			out.UIN = firstNonEmptyStr(
				jstr(cookies.get("uin")), jstr(cookies.get("wxuin")),
				jstr(cookies.get("ptui_loginuin")), jstr(cookies.get("luin")),
			)
		}
		if out.Cookie == "" {
			out.Status = "failed"
			out.Message = "QQ 扫码成功，但登录票据不完整"
			return out, nil
		}
		out.Message = "登录成功"
	case "waiting":
		out.Message = "等待扫码"
	case "scanned":
		out.Message = "已扫码，请在手机上确认登录"
	case "expired":
		out.Message = "二维码已过期，请重新生成"
	default:
		out.Status = "failed"
		out.Message = strings.TrimSpace(jstr(res.get("message")))
		if out.Message == "" {
			out.Message = "扫码状态异常，请重新生成二维码"
		}
	}
	return out, nil
}
