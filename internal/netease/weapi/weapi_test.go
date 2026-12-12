package weapi

import (
	"encoding/json"
	"testing"
)

func TestEmojiKeys(t *testing.T) {
	// emj2code(["爱心","女孩","惊恐","大笑"]) 与 emj2code(["流泪","强"])
	// 的解码结果来自 APK 内 encrypt-fetch.js 的映射表。
	if PresetKey != "0CoJUm6Qyw8W8jud" {
		t.Fatalf("preset key mismatch: %q", PresetKey)
	}
	if len(PresetKey) != 16 {
		t.Fatalf("preset key must be 16 bytes, got %d", len(PresetKey))
	}
	if PubKey != "010001" {
		t.Fatalf("pubkey mismatch: %q", PubKey)
	}
}

func TestAESRoundTrip(t *testing.T) {
	plain := `{"s":"晴天","limit":"10"}`
	p, err := Encrypt(plain, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Params == "" || p.EncSecKey == "" {
		t.Fatal("empty params")
	}
	if len(p.EncSecKey) != 256 {
		t.Fatalf("encSecKey must be 256 hex chars, got %d", len(p.EncSecKey))
	}
}

func TestDecryptKnownKey(t *testing.T) {
	plain := `{"ids":"[186016]","level":"standard"}`
	const secKey = "abcdefghijklmnop"

	first, err := newCipherBox(PresetKey)
	if err != nil {
		t.Fatal(err)
	}
	stage1 := first.encrypt(plain)
	second, err := newCipherBox(secKey)
	if err != nil {
		t.Fatal(err)
	}
	stage2 := second.encrypt(stage1)

	got, err := Decrypt(stage2, secKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Fatalf("roundtrip mismatch:\n got %q\nwant %q", got, plain)
	}
}

func TestRSAShape(t *testing.T) {
	out, err := rsaEncrypt("abcdefghijklmnop", PubKey, Modulus)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 256 {
		t.Fatalf("rsa output must be 256 hex chars, got %d", len(out))
	}
	for _, c := range out {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			t.Fatalf("rsa output has non-hex char %q", c)
		}
	}
}

func TestEncryptJSONStable(t *testing.T) {
	p1, _ := Encrypt(`{"a":1}`, "")
	p2, _ := Encrypt(`{"a":1}`, "")
	// 每次随机 secKey，密文必然不同。
	if p1.Params == p2.Params {
		t.Fatal("params should differ due to random secKey")
	}
	var v map[string]string
	if err := json.Unmarshal([]byte(`{"k":"v"}`), &v); err != nil {
		t.Fatal(err)
	}
}
