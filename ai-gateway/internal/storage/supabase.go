// Package storage 从私有桶读取附件。service_role 会绕过 RLS，所以路径归属必须在这里校验。
package storage

import (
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
	http      *http.Client

	mu    sync.Mutex
	cache map[string]string // path -> base64
	order []string
	size  int
}

func New(supabaseURL, serviceKey string) *Client {
	return &Client{base: supabaseURL + "/storage/v1/object/", key: serviceKey,
		http: &http.Client{Timeout: 60 * time.Second}, cache: map[string]string{}}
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
	segs := strings.Split(path, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+Bucket+"/"+strings.Join(segs, "/"), nil)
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
	if http.DetectContentType(raw) != mime {
		return "", ErrWrongType
	}
	data = base64.StdEncoding.EncodeToString(raw)
	c.put(path, data)
	return data, nil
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
