package sy

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"sync"
)

// Netease weapi crypto, ported from netease_recommend.php
// (equivalent to the Android NeteaseCrypto helper).
const (
	nePresetKey = "0CoJUm6Qyw8W8jud"
	neIV        = "0102030405060708"
	neBase62    = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

const nePublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDgtQn2JZ34ZC28NWYpAUd98iZ37BUrX/aKzmFb
t7clFSs6sXqHauqKWqdtLkF2KexO40H1YTX8z2lSgBBOAxLsvaklV8k4cBFK9snQXE9/DDaFt6Rr7iVZ
MldczhC0JNgTz+SHXT6CBHuX3e9SdB1Ua44oncaTWz7OBGLbCiK45wIDAQAB
-----END PUBLIC KEY-----`

var (
	nePubOnce sync.Once
	nePubKey  *rsa.PublicKey
	nePubErr  error
)

func nePublicKey() (*rsa.PublicKey, error) {
	nePubOnce.Do(func() {
		block, _ := pem.Decode([]byte(nePublicKeyPEM))
		if block == nil {
			nePubErr = errors.New("无法加载 RSA 公钥")
			return
		}
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			nePubErr = err
			return
		}
		rsaKey, ok := key.(*rsa.PublicKey)
		if !ok {
			nePubErr = errors.New("无法加载 RSA 公钥")
			return
		}
		nePubKey = rsaKey
	})
	return nePubKey, nePubErr
}

// phpJSON renders params the way json_encode(..., JSON_UNESCAPED_UNICODE|JSON_UNESCAPED_SLASHES)
// does; an empty parameter tablet becomes "{}" (PHP normalises [] to {} on purpose).
func phpJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	n := blockSize - len(data)%blockSize
	return append(data, bytes.Repeat([]byte{byte(n)}, n)...)
}

// aesCBC is aes-128-cbc + PKCS7, base64 output (netease_aes_cbc).
func aesCBC(data, key []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	iv := []byte(neIV)
	padded := pkcs7Pad(data, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return base64.StdEncoding.EncodeToString(out), nil
}

// randomKey builds a 16 character base62 secret key (netease_random_key).
func randomKey() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, 16)
	for i, b := range buf {
		out[i] = neBase62[int(b)%len(neBase62)]
	}
	return string(out), nil
}

// rsaNoPadding is openssl_public_encrypt(..., OPENSSL_NO_PADDING) + hex, left
// padded to the modulus width (netease_rsa_encrypt).
func rsaNoPadding(text string) (string, error) {
	pub, err := nePublicKey()
	if err != nil {
		return "", err
	}
	width := pub.Size()
	in := []byte(text)
	if len(in) > width {
		in = in[len(in)-width:]
	}
	m := new(big.Int).SetBytes(in)
	c := new(big.Int).Exp(m, big.NewInt(int64(pub.E)), pub.N)
	out := c.FillBytes(make([]byte, width))
	return hex.EncodeToString(out), nil
}

// weapiEncrypt returns the {"params","encSecKey"} form fields
// (netease_weapi_encrypt).
func weapiEncrypt(payload []byte) (map[string]string, error) {
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	secret, err := randomKey()
	if err != nil {
		return nil, err
	}
	enc1, err := aesCBC(payload, []byte(nePresetKey))
	if err != nil {
		return nil, err
	}
	enc2, err := aesCBC([]byte(enc1), []byte(secret))
	if err != nil {
		return nil, err
	}
	rev := make([]byte, len(secret))
	for i := range secret {
		rev[i] = secret[len(secret)-1-i]
	}
	encSecKey, err := rsaNoPadding(string(rev))
	if err != nil {
		return nil, err
	}
	return map[string]string{"params": enc2, "encSecKey": encSecKey}, nil
}
