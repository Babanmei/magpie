// Package gotrue 调用 Supabase Auth 的管理接口。
package gotrue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	base, key string
	http      *http.Client
}

func New(supabaseURL, serviceKey string) *Client {
	return &Client{supabaseURL + "/auth/v1", serviceKey, &http.Client{Timeout: 20 * time.Second}}
}

// Error 是 Auth 返回的业务错误。
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("Supabase Auth 返回 %d %s: %s", e.Status, e.Code, e.Message)
}

type Invited struct {
	ID        string `json:"id"`
	TokenHash string `json:"hashed_token"` // 仅 InviteLink 返回
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("apikey", c.key)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		var e struct {
			Code string `json:"error_code"`
			Msg  string `json:"msg"`
		}
		json.Unmarshal(raw, &e)
		return &Error{res.StatusCode, e.Code, e.Msg}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// InviteLink 创建待激活账号并返回一次性凭证，不发送邮件。
func (c *Client) InviteLink(ctx context.Context, email string) (u Invited, err error) {
	err = c.do(ctx, http.MethodPost, "/admin/generate_link", map[string]any{"type": "invite", "email": email}, &u)
	return
}

// InviteEmail 创建待激活账号并由 Supabase 发送邀请邮件。
func (c *Client) InviteEmail(ctx context.Context, email, redirectTo string) (u Invited, err error) {
	path := "/invite"
	if redirectTo != "" {
		path += "?redirect_to=" + url.QueryEscape(redirectTo)
	}
	err = c.do(ctx, http.MethodPost, path, map[string]any{"email": email}, &u)
	return
}

func (c *Client) DeleteUser(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/admin/users/"+url.PathEscape(id), map[string]any{}, nil)
}
