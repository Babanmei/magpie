package storage

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	magpieCrypto "github.com/Babanmei/magpie/ai-gateway/internal/crypto"
)

func TestAttachmentEncryptionRoundTrip(t *testing.T) {
	master := []byte("01234567890123456789012345678901")
	plain := []byte("\x89PNG\r\n\x1a\nsecret-image")
	var stored []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat-attachments/u/c/a.png") {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodPost:
			stored, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			_, _ = w.Write(stored)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	client := New(server.URL, "service", master)
	ctx := context.Background()
	if err := client.Put(ctx, "u/c/a.png", "image/png", plain); err != nil {
		t.Fatal(err)
	}
	if len(stored) == 0 || !strings.HasPrefix(string(stored), "v1:") || strings.Contains(string(stored), "secret-image") {
		t.Fatalf("附件未加密或泄露明文: %q", stored)
	}
	got, err := client.Fetch(ctx, "u/c/a.png", "image/png")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(got)
	if err != nil || string(raw) != string(plain) {
		t.Fatalf("附件解密结果不符: %v %q", err, raw)
	}
	if _, err := magpieCrypto.Decrypt(master, string(stored), "attachment:u/c/a.png"); err != nil {
		t.Fatalf("附件 AAD 不一致: %v", err)
	}
}

func TestAttachmentRejectsWrongMaster(t *testing.T) {
	master := []byte("01234567890123456789012345678901")
	ciphertext, err := magpieCrypto.Encrypt(master, "secret", "attachment:u/c/a.png")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, ciphertext)
	}))
	defer server.Close()
	client := New(server.URL, "service", []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
	if _, err := client.Fetch(context.Background(), "u/c/a.png", "image/png"); err == nil {
		t.Fatal("错误主密钥应解密失败")
	}
}
