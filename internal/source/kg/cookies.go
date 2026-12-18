package kg

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// kugouRequestFields is the wire whitelist for Cookie headers. QR responses also
// carry profile text, and only these session fields belong on the wire.
var kugouRequestFields = map[string]bool{
	"userid": true, "kugooid": true, "kugouid": true, "token": true, "t": true,
	"kugoo": true, "kugou": true, "kg_mid": true, "mid": true, "kg_dfid": true,
	"dfid": true, "kugou_api_mid": true, "kugou_api_guid": true, "kugou_api_mac": true,
	"kugou_api_dev": true, "vip_type": true, "viptype": true, "vip_token": true,
	"viptoken": true, "role": true,
}

var cookieFieldName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

const hexUpper = "0123456789ABCDEF"

func cookieMap(cookie string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(cookie, ";") {
		idx := strings.Index(part, "=")
		if idx <= 0 {
			continue
		}
		name := strings.TrimSpace(part[:idx])
		value := strings.TrimSpace(part[idx+1:])
		out[name] = value
	}
	return out
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// decodeKugouCookieValue mirrors decodeKugouCookieValue: percent-decode while
// escaping stray '%' and '+' first.
func decodeKugouCookieValue(value string) string {
	if !strings.Contains(value, "%") {
		return value
	}
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '%' && i+2 < len(value) && isHexByte(value[i+1]) && isHexByte(value[i+2]) {
			b.WriteByte(c)
			continue
		}
		if c == '%' {
			b.WriteString("%25")
			continue
		}
		b.WriteByte(c)
	}
	escaped := strings.ReplaceAll(b.String(), "+", "%2B")
	if decoded, err := url.QueryUnescape(escaped); err == nil {
		return decoded
	}
	return value
}

// KugouAuth is the parsed Kugou session identity.
type KugouAuth struct {
	UserID  string
	Token   string
	Mid     string
	Dfid    string
	Edition Edition
}

func pickField(fields map[string]string, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := fields[k]; ok {
			return v, true
		}
	}
	return "", false
}

func digitsOnly(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func kugouIdentity(fields map[string]string, requireAccount bool) (KugouAuth, error) {
	web := map[string]string{}
	if webCookie, ok := pickField(fields, "KuGoo", "kugou", "Kugou"); ok {
		decoded := strings.ReplaceAll(decodeKugouCookieValue(webCookie), "&", ";")
		web = cookieMap(decoded)
	}
	userRaw, ok := pickField(fields, "userid", "UserId", "KugooID", "kugouID")
	if !ok {
		userRaw, _ = pickField(web, "KugooID", "kugouID", "userid", "uid")
	}
	userID := digitsOnly(userRaw)

	token, ok := pickField(fields, "token", "Token", "t", "T")
	if !ok {
		token, _ = pickField(web, "t", "token")
	}
	if requireAccount && (userID == "" || token == "") {
		return KugouAuth{}, errors.New("酷狗登录缺少 userid/token")
	}

	mid, ok := pickField(fields, "kg_mid", "KG_MID", "KUGOU_API_MID", "mid")
	if !ok && userID != "" {
		mid = md5HexText("songguo-kugou:" + userID)
	}
	dfid, ok := pickField(fields, "kg_dfid", "KG_DFID", "dfid", "DFID")
	if !ok {
		dfid = "-"
	}
	return KugouAuth{
		UserID:  userID,
		Token:   token,
		Mid:     mid,
		Dfid:    dfid,
		Edition: editionFromStored(fields[cookieKeyEdition]),
	}, nil
}

// kugouAuth parses the stored cookie and requires a complete account identity.
func kugouAuth(cookie string) (KugouAuth, error) {
	return kugouIdentity(cookieMap(cookie), true)
}

func kugouSessionFields(cookie string, requireAccount bool) (map[string]string, KugouAuth, error) {
	fields := map[string]string{}
	for k, v := range cookieMap(cookie) {
		fields[k] = v
	}
	auth, err := kugouIdentity(fields, requireAccount)
	if err != nil {
		return fields, auth, err
	}
	addAlias := func(value string, first, second string) {
		if value == "" {
			return
		}
		if _, exists := fields[first]; !exists {
			fields[first] = value
		}
		if _, exists := fields[second]; !exists {
			fields[second] = value
		}
	}
	addAlias(auth.UserID, "userid", "KugooID")
	addAlias(auth.Token, "token", "t")
	addAlias(auth.Mid, "kg_mid", "mid")
	addAlias(auth.Dfid, "kg_dfid", "dfid")
	return fields, auth, nil
}

// kugouSessionCookie mirrors kugouSessionCookie(cookie): identity aliases are
// added and every field is preserved as name=value pairs.
func kugouSessionCookie(cookie string) (string, error) {
	fields, _, err := kugouSessionFields(cookie, true)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s=%s", name, fields[name]))
	}
	return strings.Join(parts, "; "), nil
}

// kugouRequestCookie mirrors kugouRequestCookie(cookie).
func kugouRequestCookie(cookie string) string {
	if strings.TrimSpace(cookie) == "" {
		return ""
	}
	fields, _, _ := kugouSessionFields(cookie, false)
	return kugouRequestCookieFromFields(fields)
}

// kugouRequestCookieFromFields filters the whitelist and percent-encodes values.
func kugouRequestCookieFromFields(fields map[string]string) string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	var parts []string
	for _, name := range names {
		value := fields[name]
		if !kugouRequestFields[strings.ToLower(name)] || !cookieFieldName.MatchString(name) || strings.TrimSpace(value) == "" {
			continue
		}
		parts = append(parts, name+"="+encodeKugouCookieValue(value))
	}
	return strings.Join(parts, "; ")
}

// kugouQrSessionCookie preserves QR profile values as individual fields.
func kugouQrSessionCookie(fields map[string]string) string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	var parts []string
	for _, name := range names {
		value := fields[name]
		if !cookieFieldName.MatchString(name) || strings.TrimSpace(value) == "" {
			continue
		}
		stored := value
		if !kugouRequestFields[strings.ToLower(name)] {
			stored = strings.ReplaceAll(value, "%", "%25")
		}
		parts = append(parts, name+"="+encodeKugouCookieValue(stored))
	}
	return strings.Join(parts, "; ")
}

func isCookieOctet(c byte) bool {
	return c >= 0x21 && c <= 0x7e && c != '"' && c != ',' && c != ';' && c != '\\'
}

func encodeKugouCookieValue(value string) string {
	raw := []byte(value)
	clean := true
	for _, c := range raw {
		if !isCookieOctet(c) {
			clean = false
			break
		}
	}
	if clean {
		return value
	}
	var b strings.Builder
	for _, c := range raw {
		if isCookieOctet(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexUpper[c>>4])
			b.WriteByte(hexUpper[c&15])
		}
	}
	return b.String()
}

// setEditionCookie replaces (or appends) the song_kugou_edition cookie field.
func setEditionCookie(cookie string, edition Edition) string {
	parts := make([]string, 0, 8)
	for _, part := range strings.Split(cookie, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, cookieKeyEdition+"=") {
			continue
		}
		parts = append(parts, trimmed)
	}
	parts = append(parts, cookieKeyEdition+"="+edition.StoredValue)
	return strings.Join(parts, "; ")
}
