// Package storage 从私有桶读取附件。service_role 会绕过 RLS，所以路径归属必须在这里校验。
package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	magpieCrypto "github.com/Babanmei/magpie/ai-gateway/internal/crypto"
)

const (
	Bucket       = "chat-attachments"
	MaxFileBytes = 20 << 20
	cacheBytes   = 64 << 20
)

var (
	ErrBadPath   = errors.New("附件路径不属于当前会话")
	ErrNotFound  = errors.New("附件不存在或已删除")
	ErrTooLarge  = errors.New("附件超过 20MB")
	ErrWrongType = errors.New("附件内容与声明的类型不符，仅支持 PNG / JPEG / WebP / PDF")
)

// Kinds 是允许的 MIME 类型；取三家厂商都支持的交集，切换模型时不会失效。
var Kinds = map[string]string{"image/png": "image", "image/jpeg": "image", "image/webp": "image", "application/pdf": "pdf"}

type Client struct {
	base, key string
	master    []byte
	http      *http.Client

	mu    sync.Mutex
	cache map[string]string // path -> base64
	order []string
	size  int
}

func New(supabaseURL, serviceKey string, master ...[]byte) *Client {
	c := &Client{base: supabaseURL + "/storage/v1/object/", key: serviceKey,
		http: &http.Client{Timeout: 60 * time.Second}, cache: map[string]string{}}
	if len(master) > 0 {
		c.master = master[0]
	}
	return c
}

// CheckPath 要求路径严格为 {userID}/{conversationID}/{filename}。
func CheckPath(path, userID, convID string) error {
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] != userID || parts[1] != convID ||
		parts[2] == "" || parts[2] == "." || parts[2] == ".." || strings.ContainsAny(parts[2], "\\\x00") {
		return ErrBadPath
	}
	return nil
}

// Fetch 返回 base64 内容，并用文件头校验真实类型。附件上传后不可变，因此可以缓存。
func (c *Client) Fetch(ctx context.Context, path, mime string) (string, error) {
	c.mu.Lock()
	data, ok := c.cache[path]
	c.mu.Unlock()
	if ok {
		return data, nil
	}
	objectURL := c.objectURL(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, objectURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("apikey", c.key)
	res, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode == 404 || res.StatusCode == 400 { // Storage 对不存在的对象也会返回 400
		return "", ErrNotFound
	}
	if res.StatusCode != 200 {
		return "", fmt.Errorf("Storage 返回 %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, MaxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > MaxFileBytes {
		return "", ErrTooLarge
	}
	if bytes.HasPrefix(raw, []byte("v1:")) {
		if len(c.master) == 0 {
			return "", errors.New("未配置附件解密主密钥")
		}
		plain, err := magpieCrypto.Decrypt(c.master, string(raw), "attachment:"+path)
		if err != nil {
			return "", err
		}
		raw = []byte(plain)
	}
	if http.DetectContentType(raw) != mime {
		return "", ErrWrongType
	}
	data = base64.StdEncoding.EncodeToString(raw)
	c.put(path, data)
	return data, nil
}

func (c *Client) objectURL(path string) string {
	segs := strings.Split(path, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	return c.base + Bucket + "/" + strings.Join(segs, "/")
}

// Put 上传加密后的附件；明文只在内存中短暂存在。
func (c *Client) Put(ctx context.Context, path, mime string, raw []byte) error {
	if len(raw) > MaxFileBytes {
		return ErrTooLarge
	}
	if len(c.master) == 0 {
		return errors.New("未配置附件加密主密钥")
	}
	encrypted, err := magpieCrypto.Encrypt(c.master, string(raw), "attachment:"+path)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.objectURL(path), bytes.NewReader([]byte(encrypted)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("apikey", c.key)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("x-upsert", "true")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return fmt.Errorf("Storage 上传返回 %d", res.StatusCode)
	}
	return nil
}

// Delete 删除一个附件对象。
func (c *Client) Delete(ctx context.Context, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.objectURL(path), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("apikey", c.key)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotFound {
		return fmt.Errorf("Storage 删除返回 %d", res.StatusCode)
	}
	return nil
}

func (c *Client) put(path, data string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.cache[path]; ok {
		return
	}
	c.cache[path] = data
	c.order = append(c.order, path)
	c.size += len(data)
	for c.size > cacheBytes {
		old := c.order[0]
		c.order = c.order[1:]
		c.size -= len(c.cache[old])
		delete(c.cache, old)
	}
}
