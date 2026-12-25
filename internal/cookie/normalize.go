package cookie

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const MaxSecretBytes = 32 << 10

var ErrInvalid = errors.New("invalid source credential")

// Normalize accepts Cookie headers, Set-Cookie lines and Netscape exports.
// NormalizeFor additionally checks the required fields of a source.
func Normalize(raw string) string {
	value, err := normalizeCookie(raw)
	if err != nil {
		return ""
	}
	return value
}

func normalizeCookie(raw string) (string, error) {
	if len(raw) > MaxSecretBytes || !utf8.ValidString(raw) {
		return "", fmt.Errorf("%w: cookie exceeds limit or has invalid encoding", ErrInvalid)
	}
	for _, ch := range raw {
		if (ch < 32 && ch != '\r' && ch != '\n' && ch != '\t') || ch == 127 {
			return "", fmt.Errorf("%w: cookie contains control characters", ErrInvalid)
		}
	}
	text := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
	if len(text) > 1 && ((text[0] == '"' && text[len(text)-1] == '"') || (text[0] == '\'' && text[len(text)-1] == '\'')) {
		text = strings.TrimSpace(text[1 : len(text)-1])
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	pairs := make([]string, 0, 16)
	index := make(map[string]int)
	put := func(key, value string) error {
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !validCookieKey(key) || strings.ContainsAny(value, "\r\n\t\x00\x7f") {
			return fmt.Errorf("%w: invalid cookie name or value", ErrInvalid)
		}
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		if i, ok := index[key]; ok {
			pairs[i] = key + "=" + value
		} else {
			index[key] = len(pairs)
			pairs = append(pairs, key+"="+value)
		}
		return nil
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#HttpOnly_") {
			line = strings.TrimPrefix(line, "#HttpOnly_")
		} else if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Values in Netscape exports can contain '='; recognize columns first.
		if columns := strings.Split(line, "\t"); len(columns) >= 7 {
			if len(columns) != 7 {
				return "", fmt.Errorf("%w: invalid Netscape cookie row", ErrInvalid)
			}
			if err := put(columns[5], columns[6]); err != nil {
				return "", err
			}
			continue
		}
		lower := strings.ToLower(line)
		setCookie := strings.HasPrefix(lower, "set-cookie:")
		if setCookie {
			line = strings.TrimSpace(line[len("set-cookie:"):])
		} else if strings.HasPrefix(lower, "cookie:") {
			line = strings.TrimSpace(line[len("cookie:"):])
		}
		for i, part := range strings.Split(line, ";") {
			if setCookie && i > 0 {
				break
			}
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			key, value, ok := strings.Cut(part, "=")
			if !ok {
				return "", fmt.Errorf("%w: expected cookie name=value", ErrInvalid)
			}
			if err := put(key, value); err != nil {
				return "", err
			}
		}
	}
	if len(pairs) == 0 {
		return "", fmt.Errorf("%w: no cookie pairs", ErrInvalid)
	}
	return strings.Join(pairs, "; "), nil
}

func validCookieKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func cookiePairs(value string) map[string]string {
	out := make(map[string]string)
	for _, part := range strings.Split(value, ";") {
		if key, value, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			out[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return out
}

// Validation never treats local syntax as proof of a valid upstream login.
type Validation struct {
	Mode          string   `json:"mode"`
	Network       bool     `json:"network"`
	Validity      string   `json:"validity"`
	FormatValid   bool     `json:"formatValid"`
	MissingFields []string `json:"missingFields"`
	Warnings      []string `json:"warnings"`
}

type BodianSecret struct {
	UID   string `json:"uid"`
	Token string `json:"token"`
	DevID string `json:"devId,omitempty"`
}

func Validate(name, raw string) Validation {
	_, missing, err := normalizeFor(name, raw)
	result := Validation{Mode: "local", Validity: "unknown", FormatValid: err == nil,
		MissingFields: missing, Warnings: []string{"仅检查本地格式和必要字段，未验证上游登录状态"}}
	if err != nil {
		result.Warnings = append(result.Warnings, err.Error())
	}
	return result
}

func NormalizeFor(name, raw string) (string, error) {
	value, _, err := normalizeFor(name, raw)
	return value, err
}

func normalizeFor(name, raw string) (string, []string, error) {
	missing := []string{}
	if !validName(name) {
		return "", missing, fmt.Errorf("%w: unknown source", ErrInvalid)
	}
	if len(raw) > MaxSecretBytes || !utf8.ValidString(raw) {
		return "", missing, fmt.Errorf("%w: credential exceeds limit or has invalid encoding", ErrInvalid)
	}
	if name == BD {
		var value BodianSecret
		if json.Unmarshal([]byte(raw), &value) != nil {
			return "", missing, fmt.Errorf("%w: expected uid/token JSON object", ErrInvalid)
		}
		value.UID, value.Token, value.DevID = strings.TrimSpace(value.UID), strings.TrimSpace(value.Token), strings.TrimSpace(value.DevID)
		if value.UID == "" {
			missing = append(missing, "uid")
		}
		if value.Token == "" {
			missing = append(missing, "token")
		}
		for _, field := range []string{value.UID, value.Token, value.DevID} {
			for _, ch := range field {
				if ch < 32 || ch == 127 {
					return "", missing, fmt.Errorf("%w: credential contains control characters", ErrInvalid)
				}
			}
		}
		if len(missing) > 0 {
			return "", missing, fmt.Errorf("%w: missing required fields", ErrInvalid)
		}
		encoded, _ := json.Marshal(value)
		return string(encoded), missing, nil
	}
	value, err := normalizeCookie(raw)
	if err != nil {
		return "", missing, err
	}
	pairs := cookiePairs(value)
	hasAny := func(keys ...string) bool {
		for _, key := range keys {
			if pairs[key] != "" {
				return true
			}
		}
		return false
	}
	switch name {
	case QQ:
		if !hasAny("uin", "wxuin", "musicid", "str_musicid", "qqmusic_uin", "userid", "user_id", "ptui_loginuin", "luin", "pt2gguin", "superuin", "p_uin") {
			missing = append(missing, "uin/musicid")
		}
		if !hasAny("qm_keyst", "qqmusic_key", "musickey", "music_key", "strMusicKey", "str_music_key") {
			missing = append(missing, "qm_keyst/qqmusic_key")
		}
	case WY, WYQR:
		if !hasAny("MUSIC_U") {
			missing = append(missing, "MUSIC_U")
		}
	case QS:
		if !hasAny("sessionid", "sessionid_ss", "sessionid_v2", "sessionid_ss_v2") {
			missing = append(missing, "sessionid")
		}
	case KG, KGStd:
		if !hasAny("userid", "user_id") {
			missing = append(missing, "userid")
		}
		if !hasAny("token") {
			missing = append(missing, "token")
		}
	}
	if len(missing) > 0 {
		return "", missing, fmt.Errorf("%w: missing required fields", ErrInvalid)
	}
	return value, missing, nil
}

// Mask never reveals a secret prefix or suffix, including for short values.
func Mask(value string) string {
	if value == "" {
		return ""
	}
	return "********"
}

func MaskCookie(raw string) string {
	value := Normalize(raw)
	if value == "" {
		return "（空或格式无效）"
	}
	out := make([]string, 0, 8)
	for _, part := range strings.Split(value, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok {
			out = append(out, key+"="+Mask(value))
		}
	}
	return strings.Join(out, "; ")
}
