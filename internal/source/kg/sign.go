package kg

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
)

const (
	kugouAndroidUA     = "Android15-1070-11083-46-0-DiscoveryDRADProtocol-wifi"
	kugouPCUA          = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36"
	kugouH5UA          = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	kugouWebUA         = "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Mobile Safari/537.36"
	kugouWebAppID      = "1014"
	kugouH5SrcAppID    = "2919"
	kugouH5ClientVer   = "20000"
	kugouSignKeySalt   = "57ae12eb6890223e355ccfcb74edf70d"
	kugouH5Sign        = "NVPh5oo715z5DIWAeQlhMDsWXXQV4hwt"
	kugouCommentCode   = "fc4be23b4e972707f36b8a828a93ba8a"
	kugouCommentSize   = 30
	kugouCloudPrefix   = "cloudlist:"
	kugouSongPageSize  = 300
	kugouSongMaxPages  = 40
	kugouSongMaxItems  = kugouSongPageSize * kugouSongMaxPages
	kugouDeleteChars   = "1234567890ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	kugouLiteRSAPubKey = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDECi0Np2UR87scwrvTr72L6oO01rBbbBPriSDFPxr3Z5syug0O24QyQO8bg27+0+4kBzTBTBOZ/WWU0WryL1JSXRTXLgFVxtzIY41Pe7lPOgsfTCn5kZcvKhYKJesKnnJDNr5/abvTGf+rHG3YRwsCHcQ08/q6ifSioBszvb3QiwIDAQAB"
)

// sortedSignText joins `k=v` pairs ordered by key, the common sign payload.
func sortedSignText(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	return b.String()
}

// kugouAndroidSignature mirrors kugouAndroidSignature: md5(salt + sortedPairs + body + salt).
func kugouAndroidSignature(params map[string]string, body, salt string) string {
	return md5HexText(salt + sortedSignText(params) + body + salt)
}

// kugouWebSignature mirrors kugouWebSignature (H5 / login service).
func kugouWebSignature(params map[string]string) string {
	return md5HexText(kugouH5Sign + sortedSignText(params) + kugouH5Sign)
}

// editionDevicePublicKey builds the RSA public key from the edition's modulus (e = 65537).
func editionDevicePublicKey(e Edition) (*rsa.PublicKey, error) {
	n, ok := new(big.Int).SetString(e.DeviceRsaModulus, 16)
	if !ok {
		return nil, errors.New("酷狗设备公钥无效")
	}
	return &rsa.PublicKey{N: n, E: 65537}, nil
}

func rsaEncryptPKCS1(plain []byte, pub *rsa.PublicKey) ([]byte, error) {
	return rsa.EncryptPKCS1v15(rand.Reader, pub, plain)
}

// rsaEncryptNoPaddingHex mirrors RSA/ECB/NoPadding over a 128-byte zero-padded
// block (used by the follow-list "p" parameter), returning uppercase hex.
func rsaEncryptNoPaddingHex(plain []byte, pub *rsa.PublicKey) (string, error) {
	size := (pub.N.BitLen() + 7) / 8
	if len(plain) > size {
		return "", errors.New("酷狗登录信息格式暂不支持")
	}
	block := make([]byte, size)
	copy(block, plain)
	m := new(big.Int).SetBytes(block)
	c := new(big.Int).Exp(m, big.NewInt(int64(pub.E)), pub.N)
	out := make([]byte, size)
	cb := c.Bytes()
	copy(out[size-len(cb):], cb)
	return strings.ToUpper(hex.EncodeToString(out)), nil
}

func hexLower(b []byte) string { return hex.EncodeToString(b) }

func hexUpperString(b []byte) string { return strings.ToUpper(hex.EncodeToString(b)) }

func kugouLitePublicKey() (*rsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(kugouLiteRSAPubKey)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, err
	}
	pub, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("酷狗公钥类型无效")
	}
	return pub, nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("无效的填充数据")
	}
	pad := int(data[len(data)-1])
	if pad <= 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("无效的填充数据")
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, errors.New("无效的填充数据")
		}
	}
	return data[:len(data)-pad], nil
}

func aesCBCEncryptPKCS7(key, iv, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(iv) != block.BlockSize() {
		return nil, errors.New("AES IV 长度无效")
	}
	padded := pkcs7Pad(plain, block.BlockSize())
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out, nil
}

func aesCBCDecryptPKCS7(key, iv, encrypted []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(iv) != block.BlockSize() {
		return nil, errors.New("AES IV 长度无效")
	}
	if len(encrypted) == 0 || len(encrypted)%block.BlockSize() != 0 {
		return nil, errors.New("AES 密文长度无效")
	}
	out := make([]byte, len(encrypted))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, encrypted)
	return pkcs7Unpad(out, block.BlockSize())
}

// randomFromAlphabet picks n characters uniformly using crypto/rand.
func randomFromAlphabet(alphabet string, n int) string {
	out := make([]byte, n)
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		for i := range out {
			out[i] = alphabet[i%len(alphabet)]
		}
		return string(out)
	}
	for i := 0; i < n; i++ {
		out[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(out)
}

func randomKugouChars(n int) string {
	return randomFromAlphabet(kugouDeleteChars, n)
}

func randomLowerAlpha(n int) string {
	return randomFromAlphabet("abcdefghijklmnopqrstuvwxyz", n)
}

func randomUUIDv4() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]), hex.EncodeToString(b[4:6]), hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:16]))
}

// bigIntFromBytesDecimal mirrors BigInteger(1, bytes).toString().
func bigIntFromBytesDecimal(b []byte) string {
	return new(big.Int).SetBytes(b).String()
}

// pkcs5KeyIV derives AES key/iv from md5(seed) as the Kotlin client does:
// key = digest[0:16] ASCII bytes, iv = digest[16:32] ASCII bytes.
func pkcs5KeyIV(seed string) ([]byte, []byte, error) {
	digest := md5HexText(seed)
	if len(digest) < 32 {
		return nil, nil, errors.New("密钥派生失败")
	}
	return []byte(digest[:16]), []byte(digest[16:32]), nil
}

// aesCBCEncryptStringKeyIV is a convenience for device registration etc.
func aesCBCEncryptStringKeyIV(plain, key, iv string) ([]byte, error) {
	return aesCBCEncryptPKCS7([]byte(key), []byte(iv), []byte(plain))
}

func aesCBCDecryptStringKeyIV(encrypted []byte, key, iv string) ([]byte, error) {
	return aesCBCDecryptPKCS7([]byte(key), []byte(iv), encrypted)
}

func isValidUTF8(b []byte) bool { return bytes.HasPrefix(b, []byte{}) }
