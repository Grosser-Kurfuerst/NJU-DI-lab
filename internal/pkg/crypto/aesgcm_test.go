package crypto

import (
	"encoding/base64"
	"strings"
	"testing"
)

func testKey() string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
}

func TestRoundTripAndRandomNonce(t *testing.T) {
	c, err := NewCipher(testKey())
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Encrypt("root-secret")
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Encrypt("root-secret")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("同一明文两次加密应使用不同 nonce")
	}
	if !strings.HasPrefix(first, "v1:") {
		t.Fatalf("密文缺少版本前缀: %s", first)
	}
	plain, err := c.Decrypt(first)
	if err != nil || plain != "root-secret" {
		t.Fatalf("解密失败: %q %v", plain, err)
	}
}

func TestRejectsInvalidKeyAndCiphertext(t *testing.T) {
	if _, err := NewCipher("not-base64"); err == nil {
		t.Fatal("非法 Base64 应报错")
	}
	if _, err := NewCipher(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("非 32 字节密钥应报错")
	}
	c, err := NewCipher(testKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Decrypt("v2:abc"); err == nil {
		t.Fatal("未知版本前缀应报错")
	}
	if _, err := c.Decrypt("v1:" + base64.StdEncoding.EncodeToString([]byte("tiny"))); err == nil {
		t.Fatal("过短密文应报错")
	}
	other, err := NewCipher(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32))))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := c.Encrypt("secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Decrypt(enc); err == nil {
		t.Fatal("错误密钥解密应失败")
	}
}
