package crypto

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestRoundTripAndBinding(t *testing.T) {
	key, err := ParseKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := Encrypt(key, "sk-secret", "row-1")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decrypt(key, ct, "row-1"); err != nil || got != "sk-secret" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := Decrypt(key, ct, "row-2"); err == nil {
		t.Fatal("换行后不应能解密")
	}
	if _, err := Decrypt(bytes.Repeat([]byte{8}, 32), ct, "row-1"); err == nil {
		t.Fatal("错误主密钥不应能解密")
	}
	if _, err := ParseKey("your-32-byte-secret-key"); err == nil {
		t.Fatal("应拒绝长度不足的主密钥")
	}
}
