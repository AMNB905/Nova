package qq

import (
	"context"
	"errors"
	"strings"

	"ammusic/internal/deps"
)

// QRLoginTicket is the admin panel view of a QQ Music QR login session.
type QRLoginTicket struct {
	Key       string `json:"key"`
	ImageURL  string `json:"imageUrl"`
	ExpiresAt int64  `json:"expiresAt"`
}

// QRLoginStatus is the admin panel view of a QQ Music QR login poll result.
type QRLoginStatus struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
	Cookie  string `json:"cookie,omitempty"`
	UIN     string `json:"uin,omitempty"`
}

func normalizeAdminQRLoginType(loginType string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(loginType)) {
	case "", "qq":
		return "qq", nil
	case "wx", "wechat":
		return "wx", nil
	default:
		return "", errors.New("不支持的 QQ 登录方式，仅支持 qq 或 wx")
	}
}

// QRCreate starts a QQ Music QR login for the admin panel.
func QRCreate(ctx context.Context, d *deps.Deps) (*QRLoginTicket, error) {
	return QRCreateType(ctx, d, "qq")
}

// QRCreateType starts a QQ Music QR login for the admin panel. loginType is
// "qq" for mobile QQ or "wx" for WeChat.
func QRCreateType(ctx context.Context, d *deps.Deps, loginType string) (*QRLoginTicket, error) {
	kind, err := normalizeAdminQRLoginType(loginType)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Up == nil {
		return nil, errors.New("QQ 上游客户端未配置")
	}
	s := &server{d: d}
	var data *OObj
	if kind == "wx" {
		data, err = s.createWXQRLogin(ctx)
	} else {
		data, err = s.createQRLogin(ctx)
	}
	if err != nil {
		return nil, err
	}
	key := jstr(data.get("key"))
	imageURL := jstr(data.get("image_url"))
	if key == "" || imageURL == "" {
		if kind == "wx" {
			return nil, errors.New("微信登录二维码数据不完整")
		}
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

// QRCheck polls a mobile QQ QR login session.
func QRCheck(ctx context.Context, d *deps.Deps, key string) (*QRLoginStatus, error) {
	return QRCheckType(ctx, d, key, "qq")
}

// QRCheckType polls a QQ Music QR login session. loginType is "qq" for mobile
// QQ or "wx" for WeChat. On success it returns the normalized personal login
// cookie; persisting it to the global slot is left to the explicit admin flow.
func QRCheckType(ctx context.Context, d *deps.Deps, key, loginType string) (*QRLoginStatus, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("缺少扫码票据")
	}
	kind, err := normalizeAdminQRLoginType(loginType)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Up == nil {
		return nil, errors.New("QQ 上游客户端未配置")
	}
	s := &server{d: d}
	var res *OObj
	if kind == "wx" {
		res, err = s.checkWXQRLogin(ctx, key)
	} else {
		res, err = s.checkQRLogin(ctx, key)
	}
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
				jstr(cookies.get("musicid")),
			)
		}
		if out.Cookie == "" {
			out.Status = "failed"
			if kind == "wx" {
				out.Message = "微信扫码成功，但登录票据不完整"
			} else {
				out.Message = "QQ 扫码成功，但登录票据不完整"
			}
			return out, nil
		}
		out.Message = "登录成功"
	case "waiting":
		out.Message = "等待扫码"
	case "scanned":
		if kind == "wx" {
			out.Message = "已扫码，请在微信中确认登录"
		} else {
			out.Message = "已扫码，请在手机上确认登录"
		}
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
