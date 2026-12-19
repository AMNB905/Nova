package system

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"

	"ammusic/internal/cookie"
	"ammusic/internal/source/qq"
	"ammusic/internal/source/wy"
)

func qrContentDataURL(content string) (string, error) {
	png, err := qrcode.Encode(content, qrcode.Medium, 360)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

func (s *srv) qrSourceReady(w http.ResponseWriter) bool {
	if s.d == nil || s.d.Up == nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "上游服务尚未初始化")
		return false
	}
	return true
}

func (s *srv) qrPersistFailed(w http.ResponseWriter, key, raw string, err error, label string) {
	if errors.Is(err, cookie.ErrInvalid) {
		validation := cookie.Validate(key, raw)
		message := "扫码返回的 Cookie 缺少必要登录字段"
		if len(validation.MissingFields) > 0 {
			message += "：" + strings.Join(validation.MissingFields, "、")
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"code": 400, "message": message, "validation": validation,
		})
		return
	}
	writeCode(w, http.StatusServiceUnavailable, 503, "扫码登录成功，但"+label+"凭据保存失败；请检查存储权限和容量")
}

func qqAdminLoginType(r *http.Request, ticket string) (string, bool) {
	loginType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	if loginType == "" && ticket != "" {
		if values, err := url.ParseQuery(ticket); err == nil && strings.EqualFold(strings.TrimSpace(values.Get("type")), "wx") {
			loginType = "wx"
		}
	}
	switch loginType {
	case "", "qq":
		return "qq", true
	case "wx", "wechat":
		return "wx", true
	default:
		return "", false
	}
}

// actionQQQRCreate starts a QQ or WeChat QR login and returns the QR image.
func (s *srv) actionQQQRCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET 或 POST")
		return
	}
	loginType, ok := qqAdminLoginType(r, "")
	if !ok {
		writeCode(w, http.StatusBadRequest, 400, "不支持的登录方式，仅支持 qq 或 wx")
		return
	}
	if !s.qrSourceReady(w) {
		return
	}
	ticket, err := qq.QRCreateType(r.Context(), s.d, loginType)
	if err != nil {
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "type": loginType, "ticket": ticket.Key, "content": "",
		"expiresAt": ticket.ExpiresAt, "image": ticket.ImageURL,
	})
}

// actionQQQRCheck polls a QQ or WeChat QR login ticket and saves the cookie on success.
func (s *srv) actionQQQRCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET")
		return
	}
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket == "" {
		writeCode(w, http.StatusBadRequest, 400, "缺少 ticket 参数")
		return
	}
	loginType, ok := qqAdminLoginType(r, ticket)
	if !ok {
		writeCode(w, http.StatusBadRequest, 400, "不支持的登录方式，仅支持 qq 或 wx")
		return
	}
	if !s.qrSourceReady(w) {
		return
	}
	res, err := qq.QRCheckType(r.Context(), s.d, ticket, loginType)
	if err != nil {
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	if res.Status != "success" {
		writeJSON(w, http.StatusOK, map[string]any{
			"code": 0, "status": res.Status, "message": res.Message,
		})
		return
	}
	if s.d.Cookies == nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "凭据存储尚未初始化")
		return
	}
	out, err := s.d.Cookies.SaveDetailed(r.Context(), cookie.QQ, res.Cookie)
	if err != nil {
		s.qrPersistFailed(w, cookie.QQ, res.Cookie, err, "QQ 音乐")
		return
	}
	message := "扫码登录成功，已保存到「QQ音乐」"
	if len(out.Warnings) > 0 {
		message = "扫码登录成功，已保存到本机文件，但 Redis 同步未完成：" + strings.Join(out.Warnings, "；")
	}
	session := map[string]any{}
	if res.UIN != "" {
		session["uin"] = res.UIN
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "status": "success", "message": message,
		"session": session, "meta": out, "items": s.cookieList(r),
	})
}

// actionWYQRCreate starts a NetEase QR login and returns a PNG data URL.
func (s *srv) actionWYQRCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET 或 POST")
		return
	}
	if !s.qrSourceReady(w) {
		return
	}
	ticket, err := wy.QRCreate(r.Context(), s.d)
	if err != nil {
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	image, err := qrContentDataURL(ticket.URL)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, 500, "生成网易云登录二维码图片失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "ticket": ticket.Key, "content": ticket.URL,
		"channel": ticket.Channel, "expiresAt": time.Now().Add(5 * time.Minute).UnixMilli(),
		"image": image,
	})
}

// actionWYQRCheck polls a NetEase QR login ticket and saves the cookie to the
// selected global slot (wy or wy_qr) on success.
func (s *srv) actionWYQRCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET")
		return
	}
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket == "" {
		writeCode(w, http.StatusBadRequest, 400, "缺少 ticket 参数")
		return
	}
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	if target == "" {
		target = "wy"
	}
	storeKey := cookie.WY
	label := "网易云"
	switch target {
	case "wy":
	case "wy_qr":
		storeKey = cookie.WYQR
		label = "网易云(扫码)"
	default:
		writeCode(w, http.StatusBadRequest, 400, "未知的网易云凭据目标")
		return
	}
	if !s.qrSourceReady(w) {
		return
	}
	res, err := wy.QRCheck(r.Context(), s.d, ticket)
	if err != nil {
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	if res.Status != "success" {
		writeJSON(w, http.StatusOK, map[string]any{
			"code": 0, "status": res.Status, "message": res.Message,
			"session": map[string]any{
				"uid": res.UID, "nickname": res.Nickname, "avatarUrl": res.AvatarURL,
			},
		})
		return
	}
	if s.d.Cookies == nil {
		writeCode(w, http.StatusServiceUnavailable, 503, "凭据存储尚未初始化")
		return
	}
	out, err := s.d.Cookies.SaveDetailed(r.Context(), storeKey, res.Cookie)
	if err != nil {
		s.qrPersistFailed(w, storeKey, res.Cookie, err, label)
		return
	}
	message := "扫码登录成功，已保存到「" + label + "」"
	if len(out.Warnings) > 0 {
		message = "扫码登录成功，已保存到本机文件，但 Redis 同步未完成：" + strings.Join(out.Warnings, "；")
	}
	session := map[string]any{}
	if res.UID != "" {
		session["uid"] = res.UID
	}
	if res.Nickname != "" {
		session["nickname"] = res.Nickname
	}
	if res.AvatarURL != "" {
		session["avatarUrl"] = res.AvatarURL
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "status": "success", "message": message,
		"session": session, "meta": out, "items": s.cookieList(r),
	})
}
