// Package crypto 提供凭据加密（AES-256-GCM），供 SSH 密码与后续 ClickHouse 凭据复用。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const prefix = "v1:"

// Cipher 封装 AES-256-GCM。
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher 从 Base64 编码的 32 字节密钥构造 Cipher。
func NewCipher(base64Key string) (*Cipher, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(base64Key))
	if err != nil {
		return nil, fmt.Errorf("CREDENTIAL_ENC_KEY 不是合法 Base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("CREDENTIAL_ENC_KEY 解码后必须为 32 字节，实际 %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt 使用随机 nonce 加密明文，输出 v1:<base64(nonce||ciphertext||tag)>。
func (c *Cipher) Encrypt(plain string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nil, nonce, []byte(plain), nil)
	return prefix + base64.StdEncoding.EncodeToString(append(nonce, sealed...)), nil
}

// Decrypt 校验前缀并解密密文。
func (c *Cipher) Decrypt(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, prefix) {
		return "", errors.New("密文版本前缀不合法")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, prefix))
	if err != nil {
		return "", fmt.Errorf("密文不是合法 Base64: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(raw) < nonceSize+c.aead.Overhead() {
		return "", errors.New("密文长度不足")
	}
	plain, err := c.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		return "", errors.New("密文认证失败")
	}
	return string(plain), nil
}
