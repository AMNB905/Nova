// Package weapi 实现网易云网页端 /weapi 请求加密。
//
// 算法来自 APK 内置 webview 资源 encrypt-fetch.js（5c89f5f14c9417d67a64ff3d）：
//
//	secKey = emj2code(["爱心","女孩","惊恐","大笑"]) = "0CoJUm6Qyw8W8jud"
//	pubKey = emj2code(["流泪","强"])                 = "010001"
//	presetKey（AES 前置密钥）由调用方按 ab 开关决定，默认 "0CoJUm6Qyw8W8jud"
//
// 加密流程（asrsea）：
//
//  1. aes128cbc(明文, presetKey, iv="0102030405060708") -> encText
//  2. 随机 16 位 base62 作为 secKey
//  3. aes128cbc(encText, secKey, iv) -> encText2
//  4. rsa(secKey 倒序, pubKey) -> encSecKey
//
// 服务端用 secKey 反解第 3 步、再用预设密钥反解第 1 步。
package weapi

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"math/rand"
	"strings"
)

const (
	// PresetKey 是 encrypt-fetch.js 中 emj2code(["爱心","女孩","惊恐","大笑"]) 的解码结果。
	PresetKey = "0CoJUm6Qyw8W8jud"
	// PubKey 是 emj2code(["流泪","强"]) 的解码结果，RSA 指数。
	PubKey = "010001"
	// Modulus 是网易云网页端固定的 RSA 模数（encrypt-fetch.js 中的 BASE_CODE 末段）。
	Modulus = "00e0b509f6259df8642dbc35662901477df22677ec152b5ff68ace615bb7b725152b3ab17a876aea8a5aa76d2e417629ec4ee341f56135fccf695280104e0312ecbda92557c93870114af6c9d05c4f7f0c3685b7a46bee255932575cce10b424d813cfe4875d3e82047b97ddef52741d546b8e289dc6935b3ece0462db0a22b8e7"
	// IV 固定。
	IV = "0102030405060708"
)

// cipher 结构体保留实例以便复用。
type cipherBox struct {
	block cipher.Block
}

func newCipherBox(key string) (*cipherBox, error) {
	k := []byte(key)
	if len(k) != 16 {
		return nil, fmt.Errorf("aes key must be 16 bytes, got %d", len(k))
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return &cipherBox{block: b}, nil
}

// encrypt 做 AES-128-CBC + PKCS7 填充，返回 base64。
func (c *cipherBox) encrypt(plain string) string {
	iv := []byte(IV)
	src := pkcs7Pad([]byte(plain), aes.BlockSize)
	dst := make([]byte, len(src))
	cipher.NewCBCEncrypter(c.block, iv).CryptBlocks(dst, src)
	return base64.StdEncoding.EncodeToString(dst)
}

// decrypt 是 encrypt 的逆操作，用于自测。
func (c *cipherBox) decrypt(b64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", err
	}
	if len(raw)%aes.BlockSize != 0 {
		return "", fmt.Errorf("ciphertext not block aligned")
	}
	iv := []byte(IV)
	dst := make([]byte, len(raw))
	cipher.NewCBCDecrypter(c.block, iv).CryptBlocks(dst, raw)
	out, err := pkcs7Unpad(dst, aes.BlockSize)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func pkcs7Pad(src []byte, size int) []byte {
	n := size - len(src)%size
	out := make([]byte, len(src)+n)
	copy(out, src)
	for i := len(src); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func pkcs7Unpad(src []byte, size int) ([]byte, error) {
	if len(src) == 0 || len(src)%size != 0 {
		return nil, fmt.Errorf("invalid padded length")
	}
	n := int(src[len(src)-1])
	if n == 0 || n > size || n > len(src) {
		return nil, fmt.Errorf("invalid padding byte %d", n)
	}
	for _, b := range src[len(src)-n:] {
		if int(b) != n {
			return nil, fmt.Errorf("invalid padding")
		}
	}
	return src[:len(src)-n], nil
}

// randomKey 生成 16 位 base62 随机密钥。
//
// 原实现取 "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"，
// 与服务端约定一致即可，字符集不可改。
func randomKey(n int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	var sb strings.Builder
	sb.Grow(n)
	for i := 0; i < n; i++ {
		sb.WriteByte(charset[rand.Intn(len(charset))])
	}
	return sb.String()
}

// rsaEncrypt 按网易云的方式做“无填充” RSA：把明文按十六进制当大整数，模幂后补零成 256 位十六进制。
func rsaEncrypt(text, pubKey, modulus string) (string, error) {
	// 明文倒序
	rev := reverse(text)
	hexText := hex.EncodeToString([]byte(rev))

	m := new(big.Int)
	if _, ok := m.SetString(modulus, 16); !ok {
		return "", fmt.Errorf("invalid modulus")
	}
	e := new(big.Int)
	if _, ok := e.SetString(pubKey, 16); !ok {
		return "", fmt.Errorf("invalid public exponent")
	}
	base := new(big.Int)
	if _, ok := base.SetString(hexText, 16); !ok {
		return "", fmt.Errorf("invalid text")
	}
	enc := new(big.Int).Exp(base, e, m)
	out := fmt.Sprintf("%0256x", enc)
	return out, nil
}

func reverse(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// Params 是 /weapi 请求体。
type Params struct {
	Params    string `json:"params"`
	EncSecKey string `json:"encSecKey"`
}

// Encrypt 把明文 JSON 加密成 weapi 请求体。
// presetKey 为空时用 PresetKey；随机密钥由内部生成。
func Encrypt(plainJSON string, presetKey string) (*Params, error) {
	if presetKey == "" {
		presetKey = PresetKey
	}
	first, err := newCipherBox(presetKey)
	if err != nil {
		return nil, err
	}
	stage1 := first.encrypt(plainJSON)

	secKey := randomKey(16)
	second, err := newCipherBox(secKey)
	if err != nil {
		return nil, err
	}
	stage2 := second.encrypt(stage1)

	encSecKey, err := rsaEncrypt(secKey, PubKey, Modulus)
	if err != nil {
		return nil, err
	}
	return &Params{Params: stage2, EncSecKey: encSecKey}, nil
}

// Decrypt 用于自测/调试：用已知 secKey 反解 params。
func Decrypt(params, secKey, presetKey string) (string, error) {
	if presetKey == "" {
		presetKey = PresetKey
	}
	second, err := newCipherBox(secKey)
	if err != nil {
		return "", err
	}
	stage1, err := second.decrypt(params)
	if err != nil {
		return "", err
	}
	first, err := newCipherBox(presetKey)
	if err != nil {
		return "", err
	}
	return first.decrypt(stage1)
}
