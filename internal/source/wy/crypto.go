package wy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	crand "crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// PHP-compatible JSON serialization
//
// Both eapi and weapi digests are computed over json_encode() output, so the
// exact byte layout matters: PHP escapes "/" as "\/" and non-ASCII as \uXXXX
// (lowercase hex, surrogate pairs above the BMP). encoding/json does neither,
// hence this small ordered encoder.
// ---------------------------------------------------------------------------

// pjObj is an ordered JSON object (PHP associative array).
type pjObj struct {
	keys []string
	vals []any
}

func obj() *pjObj { return &pjObj{} }

func (o *pjObj) add(k string, v any) *pjObj {
	o.keys = append(o.keys, k)
	o.vals = append(o.vals, v)
	return o
}

// pjArr is a PHP sequential array.
type pjArr []any

type phpEncoder struct {
	b        strings.Builder
	ok       bool
	escUni   bool
	escSlash bool
}

// encodePHP mirrors json_encode($v) byte for byte for the value types used by
// the Netease payloads. ok=false means PHP would have returned false (invalid
// UTF-8); callers then treat the text as "" like PHP's string concatenation.
func encodePHP(v any, escapeUnicode, escapeSlash bool) (string, bool) {
	e := &phpEncoder{ok: true, escUni: escapeUnicode, escSlash: escapeSlash}
	e.value(v)
	if !e.ok {
		return "", false
	}
	return e.b.String(), true
}

func (e *phpEncoder) value(v any) {
	if !e.ok {
		return
	}
	switch x := v.(type) {
	case nil:
		e.b.WriteString("null")
	case string:
		e.str(x)
	case int:
		e.b.WriteString(strconv.Itoa(x))
	case int64:
		e.b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		e.b.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
	case bool:
		if x {
			e.b.WriteString("true")
		} else {
			e.b.WriteString("false")
		}
	case *pjObj:
		e.object(x)
	case pjArr:
		e.array(x)
	case []any:
		e.array(x)
	default:
		e.ok = false
	}
}

func (e *phpEncoder) object(o *pjObj) {
	e.b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			e.b.WriteByte(',')
		}
		e.str(k)
		e.b.WriteByte(':')
		e.value(o.vals[i])
	}
	e.b.WriteByte('}')
}

func (e *phpEncoder) array(a []any) {
	e.b.WriteByte('[')
	for i, item := range a {
		if i > 0 {
			e.b.WriteByte(',')
		}
		e.value(item)
	}
	e.b.WriteByte(']')
}

func (e *phpEncoder) str(s string) {
	e.b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < 0x80 {
			switch c {
			case '"':
				e.b.WriteString(`\"`)
			case '\\':
				e.b.WriteString(`\\`)
			case '/':
				if e.escSlash {
					e.b.WriteString(`\/`)
				} else {
					e.b.WriteByte('/')
				}
			case '\b':
				e.b.WriteString(`\b`)
			case '\f':
				e.b.WriteString(`\f`)
			case '\n':
				e.b.WriteString(`\n`)
			case '\r':
				e.b.WriteString(`\r`)
			case '\t':
				e.b.WriteString(`\t`)
			default:
				if c < 0x20 {
					fmt.Fprintf(&e.b, `\u%04x`, c)
				} else {
					e.b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			e.ok = false
			return
		}
		if !e.escUni {
			e.b.WriteString(s[i : i+size])
			i += size
			continue
		}
		if r > 0xFFFF {
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&e.b, `\u%04x\u%04x`, r1, r2)
		} else {
			fmt.Fprintf(&e.b, `\u%04x`, r)
		}
		i += size
	}
	e.b.WriteByte('"')
}

// ---------------------------------------------------------------------------
// AES helpers (manual PKCS7 padding mirrors OPENSSL_ZERO_PADDING + pad16/pkcs7Pad)
// ---------------------------------------------------------------------------

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func aes128ECBEncrypt(data, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	data = pkcs7Pad(data, block.BlockSize())
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += block.BlockSize() {
		block.Encrypt(out[i:i+block.BlockSize()], data[i:i+block.BlockSize()])
	}
	return out, nil
}

func aes128CBCEncrypt(data, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	data = pkcs7Pad(data, block.BlockSize())
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	return out, nil
}

// ---------------------------------------------------------------------------
// RSA no-padding (crypto.js RSA_NO_PADDING): same modulus/exponent as the PHP
// public key; the reversed 16-char secret is left-zero-padded to 128 bytes.
// ---------------------------------------------------------------------------

const nePublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDgtQn2JZ34ZC28NWYpAUd98iZ37BUrX/aKzmFbt7clFSs6sXqHauqKWqdtLkF2KexO40H1YTX8z2lSgBBOAxLsvaklV8k4cBFK9snQXE9/DDaFt6Rr7iVZMldczhC0JNgTz+SHXT6CBHuX3e9SdB1Ua44oncaTWz7OBGLbCiK45wIDAQAB
-----END PUBLIC KEY-----`

var (
	rsaOnce sync.Once
	rsaN    *big.Int
	rsaE    *big.Int
	rsaErr  error
)

func rsaPublic() (*big.Int, *big.Int, error) {
	rsaOnce.Do(func() {
		blk, _ := pem.Decode([]byte(nePublicKeyPEM))
		if blk == nil {
			rsaErr = fmt.Errorf("RSA公钥解析失败")
			return
		}
		pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
		if err != nil {
			rsaErr = fmt.Errorf("RSA公钥解析失败")
			return
		}
		key, ok := pub.(*rsa.PublicKey)
		if !ok {
			rsaErr = fmt.Errorf("RSA公钥解析失败")
			return
		}
		rsaN = key.N
		rsaE = big.NewInt(int64(key.E))
	})
	return rsaN, rsaE, rsaErr
}

func rsaNoPadEncrypt(data []byte) ([]byte, error) {
	n, e, err := rsaPublic()
	if err != nil {
		return nil, err
	}
	in := make([]byte, 128)
	if len(data) < 128 {
		copy(in[128-len(data):], data)
	} else {
		copy(in, data[len(data)-128:])
	}
	m := new(big.Int).SetBytes(in)
	c := new(big.Int).Exp(m, e, n)
	raw := c.Bytes()
	out := make([]byte, 128)
	if len(raw) > 128 {
		raw = raw[len(raw)-128:]
	}
	copy(out[128-len(raw):], raw)
	return out, nil
}

// ---------------------------------------------------------------------------
// eapi / weapi
// ---------------------------------------------------------------------------

const (
	eapiKey    = "e82ckenh8dichen8"
	weapiIV    = "0102030405060708"
	weapiKey   = "0CoJUm6Qyw8W8jud"
	base62     = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	eapiMarker = "-36cd479b6b5-"
)

// eapiParams builds the lowercase-hex AES-128-ECB "params" value for path.
func eapiParams(path string, payload *pjObj) (string, error) {
	text, ok := encodePHP(payload, true, true)
	if !ok {
		text = ""
	}
	url2 := strings.Replace(path, "/eapi/", "/api/", 1)
	digest := md5Hex("nobody" + url2 + "use" + text + "md5forencrypt")
	data := url2 + eapiMarker + text + eapiMarker + digest
	enc, err := aes128ECBEncrypt([]byte(data), []byte(eapiKey))
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(enc), nil
}

type weapiFlags struct {
	unescapedUnicode bool
	unescapedSlashes bool
	uppercaseHex     bool
}

// weapiFields mirrors getMusicapi.php::weapiEncrypt (default flags, lowercase
// hex) and common.php::weapi_encrypt (both UNESCAPED flags, uppercase hex).
func weapiFields(payload *pjObj, f weapiFlags) (params, encSecKey string, err error) {
	text, ok := encodePHP(payload, !f.unescapedUnicode, !f.unescapedSlashes)
	if !ok {
		text = ""
	}
	secret := randomBase62(16)
	enc1, err := aes128CBCEncrypt([]byte(text), []byte(weapiKey), []byte(weapiIV))
	if err != nil {
		return "", "", err
	}
	b64 := base64.StdEncoding.EncodeToString(enc1)
	enc2, err := aes128CBCEncrypt([]byte(b64), []byte(secret), []byte(weapiIV))
	if err != nil {
		return "", "", err
	}
	params = base64.StdEncoding.EncodeToString(enc2)

	rev := reverseASCII(secret)
	enc, err := rsaNoPadEncrypt([]byte(rev))
	if err != nil {
		return "", "", err
	}
	encSecKey = hex.EncodeToString(enc)
	if f.uppercaseHex {
		encSecKey = strings.ToUpper(encSecKey)
	}
	return params, encSecKey, nil
}

func reverseASCII(s string) string {
	b := []byte(s)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}

func randomBase62(n int) string {
	out := make([]byte, n)
	max := big.NewInt(int64(len(base62)))
	for i := range out {
		v, err := crand.Int(crand.Reader, max)
		if err != nil {
			out[i] = base62[0]
			continue
		}
		out[i] = base62[v.Int64()]
	}
	return string(out)
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// newUUID mirrors the sprintf('%04x%04x-...') key generator in loginQrUnikey.
func newUUID() string {
	b := make([]byte, 16)
	if _, err := crand.Read(b); err != nil {
		for i := range b {
			b[i] = 0
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
