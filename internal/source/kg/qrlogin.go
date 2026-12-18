package kg

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	kugouQRCreate   = "https://login-user.kugou.com/v2/qrcode"
	kugouQRCheck    = "https://login-user.kugou.com/v2/get_userinfo_qrcode"
	kugouQRRegister = "https://userservice.kugou.com/risk/v2/r_register_dev"
	kugouQRTTL      = 4 * time.Minute
)

type qrPending struct {
	Edition   Edition
	Key       string
	Content   string
	Cookies   map[string]string
	ExpiresAt time.Time
}

type qrStore struct {
	mu    sync.Mutex
	items map[string]*qrPending
}

func newQRStore() *qrStore {
	return &qrStore{items: map[string]*qrPending{}}
}

func (q *qrStore) put(id string, p *qrPending) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	for k, v := range q.items {
		if now.After(v.ExpiresAt) {
			delete(q.items, k)
		}
	}
	q.items[id] = p
}

func (q *qrStore) get(id string) (*qrPending, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	p, ok := q.items[id]
	if !ok {
		return nil, false
	}
	if time.Now().After(p.ExpiresAt) {
		delete(q.items, id)
		return nil, false
	}
	return p, true
}

func (q *qrStore) remove(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.items, id)
}

// QRLoginTicket is returned by QR create.
type QRLoginTicket struct {
	Ticket    string `json:"ticket"`
	Content   string `json:"content"`
	Edition   string `json:"edition"`
	ExpiresAt int64  `json:"expiresAt"`
}

// QRLoginStatus is returned by QR polling.
type QRLoginStatus struct {
	Status  string   `json:"status"` // waiting | scanned | expired | success | failed
	Message string   `json:"message,omitempty"`
	Session *Session `json:"session,omitempty"`
}

func initKugouDevice() map[string]string {
	guid := strings.ToLower(randomUUIDv4())
	return map[string]string{
		"KUGOU_API_GUID": guid,
		"KUGOU_API_MID":  bigIntFromBytesDecimal(md5Bytes(guid)),
		"KUGOU_API_MAC":  randomKugouChars(12),
		"KUGOU_API_DEV":  randomKugouChars(16),
	}
}

func kugouLoginHeaders(params, cookies map[string]string) map[string]string {
	return map[string]string{
		"User-Agent": kugouAndroidUA,
		"dfid":       orDash(params["dfid"]),
		"clienttime": params["clienttime"],
		"mid":        orDash(params["mid"]),
		"kg-rc":      "1",
		"kg-thash":   "5d816a0",
		"kg-rec":     "1",
		"kg-rf":      "B9EDA08A64250DEFFBCADDEE00F8F25F",
		"Cookie":     kugouRequestCookieFromFields(cookies),
	}
}

// kugouLoginGet mirrors PlatformQrLoginRepository.kugouLoginGet (web signature).
func (s *service) kugouLoginGet(ctx context.Context, api string, extra map[string]string, cookies map[string]string, edition Edition) (map[string]any, error) {
	now := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"dfid":       orDash(cookies["dfid"]),
		"mid":        orDash(cookies["KUGOU_API_MID"]),
		"uuid":       "-",
		"appid":      edition.AppID,
		"clientver":  edition.ClientVersion,
		"clienttime": now,
	}
	for k, v := range extra {
		params[k] = v
	}
	params["signature"] = kugouWebSignature(params)
	rawURL := buildURL(api, params)
	status, _, raw, err := s.doHTTP(ctx, http.MethodGet, rawURL, kugouLoginHeaders(params, cookies), nil)
	if err != nil {
		return nil, fmt.Errorf("酷狗登录服务请求失败（%s）", err.Error())
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("酷狗登录服务 HTTP %d", status)
	}
	root, ok := decodeJSONObject(accountJSONText(raw))
	if !ok {
		return nil, errors.New("酷狗登录返回格式无效")
	}
	return root, nil
}

func kugouURIEncode(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

// createKugouQR mirrors createKugou.
func (s *service) createKugouQR(ctx context.Context, edition Edition) (*QRLoginTicket, error) {
	device := initKugouDevice()
	root, err := s.kugouLoginGet(ctx, kugouQRCreate, map[string]string{
		"appid":      "1001",
		"type":       "1",
		"plat":       "4",
		"qrcode_txt": "https://h5.kugou.com/apps/loginQRCode/html/index.html?appid=" + edition.AppID + "&",
		"srcappid":   kugouH5SrcAppID,
	}, device, edition)
	if err != nil {
		return nil, err
	}
	data := objAt(root, "data")
	if data == nil {
		data = root
	}
	key := firstNonEmpty(jFirstText(data, "qrcode"), jFirstText(data, "key"))
	if key == "" {
		msg := firstNonEmpty(jFirstText(root, "error"), "酷狗二维码创建失败")
		return nil, errors.New(msg)
	}
	content := "https://h5.kugou.com/apps/loginQRCode/html/index.html?qrcode=" + kugouURIEncode(key)
	id := randomUUIDv4()
	expires := time.Now().Add(kugouQRTTL)
	s.qr.put(id, &qrPending{Edition: edition, Key: key, Content: content, Cookies: device, ExpiresAt: expires})
	return &QRLoginTicket{
		Ticket:    id,
		Content:   content,
		Edition:   edition.StoredValue,
		ExpiresAt: expires.UnixMilli(),
	}, nil
}

// checkKugouQR mirrors checkKugou.
func (s *service) checkKugouQR(ctx context.Context, ticketID string) (*QRLoginStatus, error) {
	state, ok := s.qr.get(ticketID)
	if !ok {
		return &QRLoginStatus{Status: "expired", Message: "酷狗二维码已过期，请重新获取"}, nil
	}
	root, err := s.kugouLoginGet(ctx, kugouQRCheck, map[string]string{
		"plat":     "4",
		"srcappid": kugouH5SrcAppID,
		"qrcode":   state.Key,
		"dev":      orDash(state.Cookies["KUGOU_API_MID"]),
	}, state.Cookies, state.Edition)
	if err != nil {
		return nil, err
	}
	data := objAt(root, "data")
	if data == nil {
		data = root
	}
	status, _ := jLong(data, "status")
	switch status {
	case 1:
		return &QRLoginStatus{Status: "waiting", Message: "等待扫码"}, nil
	case 2, 3:
		return &QRLoginStatus{Status: "scanned", Message: "已扫码，请在手机上确认登录"}, nil
	case -1, 0, 5, 6:
		s.qr.remove(ticketID)
		return &QRLoginStatus{Status: "expired", Message: "酷狗二维码已过期，请重新获取"}, nil
	case 4:
		token, _ := scalarText(data["token"])
		userID, _ := scalarText(data["userid"])
		if strings.TrimSpace(token) == "" || strings.TrimSpace(userID) == "" || userID == "0" {
			s.qr.remove(ticketID)
			return &QRLoginStatus{Status: "failed", Message: "酷狗扫码成功，但账号票据不完整"}, nil
		}
		for k, v := range data {
			if s, ok := scalarText(v); ok && strings.TrimSpace(s) != "" {
				state.Cookies[k] = s
			}
		}
		state.Cookies["token"] = token
		state.Cookies["userid"] = userID
		state.Cookies["kg_mid"] = state.Cookies["KUGOU_API_MID"]
		_ = s.registerKugouDevice(ctx, state.Cookies, state.Edition)
		state.Cookies["kg_dfid"] = state.Cookies["dfid"]
		state.Cookies[cookieKeyEdition] = state.Edition.StoredValue
		cookie := kugouQrSessionCookie(state.Cookies)
		if _, err := kugouAuth(cookie); err != nil {
			s.qr.remove(ticketID)
			return &QRLoginStatus{Status: "failed", Message: "酷狗扫码成功，但账号票据不完整"}, nil
		}
		if err := s.creds.Save(cookie); err != nil {
			return nil, fmt.Errorf("酷狗登录信息保存失败：%s", err.Error())
		}
		s.resetCheckInState()
		s.notifyCheckIn()
		s.qr.remove(ticketID)
		sess := s.sessionInfo()
		return &QRLoginStatus{Status: "success", Session: &sess}, nil
	default:
		msg := firstNonEmpty(jFirstText(root, "error"), "酷狗登录状态异常")
		return &QRLoginStatus{Status: "failed", Message: msg}, nil
	}
}

// registerKugouDevice mirrors registerKugouDevice (no-op failures are tolerated).
func (s *service) registerKugouDevice(ctx context.Context, cookies map[string]string, edition Edition) error {
	seed := randomLowerAlpha(6)
	digest := md5HexText(seed)
	key := digest[:16]
	iv := digest[16:32]
	guid := cookies["KUGOU_API_GUID"]
	deviceJSON := fmt.Sprintf(`{"availableRamSize":4983533568,"availableRomSize":48114719,"availableSDSize":48114717,"basebandVer":"","batteryLevel":100,"batteryStatus":3,"brand":"Redmi","buildSerial":"unknown","device":"marble","imei":"%s","imsi":"","manufacturer":"Xiaomi","uuid":"%s","accelerometer":false,"accelerometerValue":"","gravity":false,"gravityValue":"","gyroscope":false,"gyroscopeValue":"","light":false,"lightValue":"","magnetic":false,"magneticValue":"","orientation":false,"orientationValue":"","pressure":false,"pressureValue":"","step_counter":false,"step_counterValue":"","temperature":false,"temperatureValue":""}`,
		strings.ReplaceAll(guid, `"`, ""), strings.ReplaceAll(guid, `"`, ""))
	encrypted, err := aesCBCEncryptStringKeyIV(deviceJSON, key, iv)
	if err != nil {
		return err
	}
	data := base64.StdEncoding.EncodeToString(encrypted)
	rsaPayload := fmt.Sprintf(`{"aes":"%s","token":"%s","uid":"%s"}`,
		seed, strings.ReplaceAll(cookies["token"], `"`, `\"`), strings.ReplaceAll(cookies["userid"], `"`, `\"`))
	pub, err := editionDevicePublicKey(edition)
	if err != nil {
		return err
	}
	pBytes, err := rsaEncryptPKCS1([]byte(rsaPayload), pub)
	if err != nil {
		return err
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"dfid":       orDash(cookies["dfid"]),
		"mid":        orDash(cookies["KUGOU_API_MID"]),
		"uuid":       "-",
		"appid":      edition.AppID,
		"clientver":  edition.ClientVersion,
		"clienttime": now,
		"token":      cookies["token"],
		"userid":     cookies["userid"],
		"part":       "1",
		"platid":     "1",
		"p":          hexUpperString(pBytes),
	}
	params["signature"] = kugouAndroidSignature(params, data, edition.AndroidSalt)
	rawURL := buildURL(kugouQRRegister, params)
	headers := kugouLoginHeaders(params, cookies)
	status, _, raw, err := s.doHTTP(ctx, http.MethodPost, rawURL, headers, []byte(data))
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("酷狗设备注册 HTTP %d", status)
	}
	body := raw
	if !strings.HasPrefix(strings.TrimLeft(string(body), " \t\r\n"), "{") {
		decrypted, err := aesCBCDecryptStringKeyIV(body, key, iv)
		if err != nil {
			return errors.New("酷狗设备注册返回格式无效")
		}
		body = decrypted
	}
	root, ok := decodeJSONObject(accountJSONText(body))
	if !ok {
		return errors.New("酷狗设备注册返回格式无效")
	}
	if st, _ := jLong(root, "status"); st != 1 {
		return errors.New(firstNonEmpty(jFirstText(root, "error"), "酷狗设备注册失败"))
	}
	if dfid := jFirstText(objAt(root, "data"), "dfid"); dfid != "" {
		cookies["dfid"] = dfid
	}
	return nil
}

// sessionInfo derives the current account/session view.
func (s *service) sessionInfo() Session {
	cookie := s.creds.Cookie()
	edition := s.edition
	values := cookieMap(cookie)
	auth, err := kugouIdentity(values, true)
	if err != nil {
		return Session{LoggedIn: false, Edition: edition.StoredValue}
	}
	vipType := 0
	vipKnown := false
	if rawVIP := firstNonEmpty(values["vip_type"], values["vipType"]); rawVIP != "" {
		if n, ok := parseIntLoose(rawVIP); ok {
			vipKnown = true
			if n > 0 {
				vipType = n
			}
		}
	}
	return Session{
		LoggedIn: true,
		UserID:   auth.UserID,
		Nickname: decodeKugouCookieValue(firstNonEmpty(values["nickname"], values["user_name"])),
		Edition:  edition.StoredValue,
		VIPType:  vipType,
		VIPKnown: vipKnown,
	}
}
