package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type result struct {
	text  string
	calls []ToolCall
	usage Usage
	stop  string
	body  map[string]any
	req   *http.Request
	err   error
}

func call(t *testing.T, p LLMProvider, key ProviderKey, status int, stream string, msgs ...UnifiedMessage) (r result) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		json.Unmarshal(b, &r.body)
		r.req = req
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(status)
		io.WriteString(w, stream)
	}))
	defer srv.Close()
	key.BaseURL, key.APIKey = srv.URL, "sk-x"
	if msgs == nil {
		msgs = []UnifiedMessage{{Role: "user", Text: "hi"}}
	}
	r.err = p.StreamChat(context.Background(), key, ChatRequest{Model: "m", SystemPrompt: "sys", MaxTokens: 100, Messages: msgs,
		Tools: []ToolDef{LocalTools["read_local_file"]}}, func(e StreamEvent) {
		switch e.Type {
		case EventTextDelta:
			r.text += e.Text
		case EventToolCall:
			r.calls = append(r.calls, *e.ToolCall)
		case EventUsage:
			r.usage = *e.Usage
		case EventDone:
			r.stop = e.StopReason
		}
	})
	return
}

const anthropicOK = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":3,"output_tokens":1}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"read_local_file"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"a.txt\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":20}}

event: message_stop
data: {"type":"message_stop"}

`

const responsesOK = `event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"你好"}

event: response.output_item.done
data: {"type":"response.output_item.done","item":{"type":"function_call","call_id":"c1","name":"read_local_file","arguments":"{\"path\":\"a.txt\"}"}}

event: response.completed
data: {"type":"response.completed","response":{"error":null,"incomplete_details":null,"usage":{"input_tokens":15,"input_tokens_details":{"cached_tokens":5},"output_tokens":20}}}

`

const chatOK = `data: {"choices":[{"delta":{"role":"assistant","content":"你好"},"finish_reason":null}],"usage":null}

data: {"choices":[{"delta":{"content":null,"tool_calls":[{"index":0,"id":"c1","function":{"name":"read_local_file","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a.txt\"}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":15,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":5}}}

data: [DONE]

`

// Gemini 使用 CRLF 换行。
var geminiOK = strings.ReplaceAll(`data: {"candidates":[{"content":{"parts":[{"text":"内心独白","thought":true},{"text":"你好"}]}}],"usageMetadata":{"promptTokenCount":15}}

data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"read_local_file","args":{"path":"a.txt"}},"thoughtSignature":"SIG"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":15,"cachedContentTokenCount":5,"candidatesTokenCount":12,"thoughtsTokenCount":8}}

`, "\n", "\r\n")

func TestNormalizedStream(t *testing.T) {
	chat := ProviderKey{OpenAIAPI: "chat_completions"}
	for name, tc := range map[string]struct {
		p      LLMProvider
		key    ProviderKey
		stream string
		usage  Usage
		path   string
	}{
		"anthropic": {Anthropic{}, ProviderKey{}, anthropicOK, Usage{10, 20, 5, 3}, "/v1/messages"},
		"responses": {OpenAI{}, ProviderKey{}, responsesOK, Usage{10, 20, 5, 0}, "/responses"},
		"chat":      {OpenAI{}, chat, chatOK, Usage{10, 20, 5, 0}, "/chat/completions"},
		"gemini":    {Gemini{}, ProviderKey{}, geminiOK, Usage{10, 20, 5, 0}, "/v1beta/models/m:streamGenerateContent"},
	} {
		t.Run(name, func(t *testing.T) {
			r := call(t, tc.p, tc.key, 200, tc.stream)
			if r.err != nil {
				t.Fatal(r.err)
			}
			if r.text != "你好" || r.stop != StopToolUse || r.usage != tc.usage || r.req.URL.Path != tc.path {
				t.Fatalf("text=%q stop=%q usage=%+v path=%s", r.text, r.stop, r.usage, r.req.URL.Path)
			}
			if len(r.calls) != 1 || r.calls[0].Name != "read_local_file" || string(r.calls[0].Arguments) != `{"path":"a.txt"}` || !strings.HasPrefix(r.calls[0].ID, "call_") {
				t.Fatalf("calls=%+v", r.calls)
			}
			// 去掉结尾后必须报断流，而不是当成正常完成
			cut := tc.stream[:strings.LastIndex(strings.TrimRight(tc.stream, "\r\n"), "\n\r\n")+1]
			if name != "gemini" {
				cut = tc.stream[:strings.LastIndex(strings.TrimRight(tc.stream, "\n"), "\n\n")+2]
			}
			var ue *UpstreamError
			if r := call(t, tc.p, tc.key, 200, cut); !errors.As(r.err, &ue) || ue.Kind != ErrServer {
				t.Fatalf("断流应返回 server 错误，得到 %v", r.err)
			}
		})
	}
	if r := call(t, Gemini{}, ProviderKey{}, 200, geminiOK); r.calls[0].ProviderMeta.ThoughtSignature != "SIG" || r.req.URL.Query().Has("key") {
		t.Fatal("Gemini 签名未保存或 Key 出现在 URL")
	}
}

func TestErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		p      LLMProvider
		status int
		body   string
		want   ErrKind
	}{
		{Anthropic{}, 401, `{"error":{"type":"authentication_error","message":"bad"}}`, ErrAuth},
		{Anthropic{}, 529, `{"error":{"type":"overloaded_error","message":"x"}}`, ErrServer},
		{Anthropic{}, 400, `{"error":{"type":"invalid_request_error","message":"prompt is too long"}}`, ErrRequest},
		{Anthropic{}, 200, "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"x\"}}\n\n", ErrServer},
		{OpenAI{}, 429, `{"error":{"code":"rate_limit_exceeded","message":"x"}}`, ErrRateLimit},
		{OpenAI{}, 429, `{"error":{"code":"insufficient_quota","message":"x"}}`, ErrQuota},
		{Gemini{}, 400, `{"error":{"code":400,"message":"bad key","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`, ErrAuth},
		{Gemini{}, 503, `<html>`, ErrServer},
	} {
		var ue *UpstreamError
		r := call(t, tc.p, ProviderKey{}, tc.status, tc.body)
		if !errors.As(r.err, &ue) || ue.Kind != tc.want {
			t.Errorf("%s %d %s => %v，期望 %s", tc.p.Name(), tc.status, tc.body, r.err, tc.want)
		} else if tc.status == 429 && ue.RetryAfter != 7*time.Second {
			t.Errorf("Retry-After = %v", ue.RetryAfter)
		}
	}
}

func TestHistoryRendering(t *testing.T) {
	msgs := []UnifiedMessage{
		{Role: "user", Text: "看文件", Attachments: []Attachment{{MimeType: "image/png", Kind: "image", Base64: "AAA"}, {MimeType: "application/pdf", Name: "a.pdf", Kind: "pdf", Base64: "BBB"}}},
		{Role: "assistant", Text: "好", ToolCalls: []ToolCall{{ID: "call_1", Name: "read_local_file", Arguments: json.RawMessage(`{"path":"a"}`)}}},
		{Role: "tool", ToolResults: []ToolResult{{ToolCallID: "call_1", Name: "read_local_file", Content: "内容"}}},
		{Role: "user", Text: "继续"},
	}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	must := func(got string, subs ...string) {
		t.Helper()
		for _, s := range subs {
			if !strings.Contains(got, s) {
				t.Errorf("缺少 %s\n实际: %s", s, got)
			}
		}
	}
	a := call(t, Anthropic{}, ProviderKey{}, 200, anthropicOK, msgs...).body
	if n := len(a["messages"].([]any)); n != 3 {
		t.Errorf("Anthropic 应合并连续的 user 消息，得到 %d 条", n)
	}
	must(js(a), `"type":"document"`, `"tool_use_id":"call_1"`, `"input":{"path":"a"}`, `"cache_control"`)
	must(js(call(t, OpenAI{}, ProviderKey{}, 200, responsesOK, msgs...).body), `"type":"input_file"`, `"call_id":"call_1"`, `"type":"function_call_output"`, `"store":false`, `data:image/png;base64,AAA`)
	must(js(call(t, OpenAI{}, ProviderKey{OpenAIAPI: "chat_completions"}, 200, chatOK, msgs...).body), `"tool_call_id":"call_1"`, `"role":"tool"`, `"include_usage":true`)
	must(js(call(t, Gemini{}, ProviderKey{}, 200, geminiOK, msgs...).body), `"functionResponse"`, `"thoughtSignature":"`+skipSignature, `"mimeType":"application/pdf"`)
}
