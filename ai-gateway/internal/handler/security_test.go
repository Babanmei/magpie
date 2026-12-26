package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

func TestContributorUpstreamErrorPrivacy(t *testing.T) {
	tests := []struct {
		name          string
		status        int
		errorType     string
		code          string
		wantLastError string
	}{
		{name: "rate limit is persisted without raw body", status: http.StatusTooManyRequests, errorType: "rate_limit_error", code: "upstream_busy", wantLastError: "rate_limit (HTTP 429)"},
		{name: "request rejection is not returned to client", status: http.StatusBadRequest, errorType: "invalid_request_error", code: "upstream_rejected"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			st, out := e.call(e.admin, "POST", "/v1/admin/keys", obj{
				"provider": "anthropic", "label": "private-contributor", "api_key": "contributor-private-key",
				"base_url": e.upstream.URL, "priority": 1, "owner_id": e.user, "allowed_models": []string{claude},
				"monthly_token_limit": 10_000_000, "revenue_share_bp": 5000,
			})
			e.want(st == 201, "创建贡献者 Key: %d %v", st, out)
			keyID := out["id"].(string)
			const private = "private-upstream-material-do-not-persist"
			e.on("contributor-private-key", func(w http.ResponseWriter, _ string) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"error":{"type":%q,"message":%q}}`, tc.errorType, private)
			})

			conv := e.newConv(e.user)
			r := e.chat(e.user, conv, claude, text("private request"))
			e.want(r.last["code"] == tc.code, "上游错误应映射为通用错误: %+v", r)
			response, err := json.Marshal(r.last)
			if err != nil {
				t.Fatal(err)
			}
			e.want(!strings.Contains(string(response), private), "上游原始报文被返回给客户端: %s", response)

			e.srv.pool.Wait()
			var lastError string
			if err := e.conn.QueryRow(context.Background(), `select coalesce(last_error,'') from public.provider_keys where id = $1`, keyID).Scan(&lastError); err != nil {
				t.Fatal(err)
			}
			if tc.wantLastError != "" {
				e.want(lastError == tc.wantLastError, "Key 状态应只保存错误类别和 HTTP 状态: %q", lastError)
			}
			e.want(!strings.Contains(lastError, private), "上游原始报文被保存到 Key 状态: %q", lastError)
			var errorCode string
			if err := e.conn.QueryRow(context.Background(), `select coalesce(error_code,'') from public.chat_requests where provider_key_id = $1`, keyID).Scan(&errorCode); err != nil {
				t.Fatal(err)
			}
			e.want(errorCode == tc.code && !strings.Contains(errorCode, private), "请求错误码泄露原始报文: %q", errorCode)
		})
	}
}

func TestUpstreamRequestErrorDoesNotExposeMessage(t *testing.T) {
	const private = "private-request-error-material"
	upstream := &llm.UpstreamError{Kind: llm.ErrRequest, Status: http.StatusBadRequest, Message: private}
	if strings.Contains(upstream.Error(), private) {
		t.Fatalf("错误字符串包含上游原始报文: %q", upstream.Error())
	}
	_, message, _ := describe(context.Background(), upstream)
	if strings.Contains(message, private) || message == "" {
		t.Fatalf("客户端错误描述包含上游原始报文或为空: %q", message)
	}
}
