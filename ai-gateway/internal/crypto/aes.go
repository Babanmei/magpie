// Package crypto 负责 provider_keys 的 AES-256-GCM 加解密。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

const prefix = "v1:" // 密文版本，便于日后轮换主密钥或算法

// ParseKey 接受 32 字节密钥的 hex 或 base64 编码。
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if k, err := hex.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	if k, err := base64.StdEncoding.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	return nil, errors.New("KEY_ENCRYPTION_MASTER_KEY 必须是 32 字节密钥的 hex 或 base64（可用 openssl rand -base64 32 生成）")
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Encrypt 用 aad（Key 的行 ID）绑定密文，密文被挪到别的行时会解密失败。
func Encrypt(key []byte, plaintext, aad string) (string, error) {
	g, err := gcm(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return prefix + base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plaintext), []byte(aad))), nil
}

func Decrypt(key []byte, ciphertext, aad string) (string, error) {
	body, ok := strings.CutPrefix(ciphertext, prefix)
	if !ok {
		return "", errors.New("未知的密文版本")
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", err
	}
	g, err := gcm(key)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("密文过短")
	}
	out, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte(aad))
	return string(out), err
}
