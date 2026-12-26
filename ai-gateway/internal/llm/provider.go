// Package llm 把三家厂商的请求与流式响应归一化为同一套内部结构。
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type EventType string

const (
	EventTextDelta EventType = "delta"
	EventToolCall  EventType = "tool_call"
	EventUsage     EventType = "usage" // 只在服务端内部使用，不会下发客户端
	EventDone      EventType = "done"
)

// 统一的结束原因。
const (
	StopEndTurn       = "end_turn"
	StopToolUse       = "tool_use"
	StopMaxTokens     = "max_tokens"
	StopContentFilter = "content_filter"
)

// StreamEvent 不含错误类型：失败只通过 StreamChat 的返回值表达，避免两条错误通道。
type StreamEvent struct {
	Type       EventType
	Text       string
	ToolCall   *ToolCall
	Usage      *Usage
	StopReason string
}

// Usage 四项互不重叠。OpenAI / Gemini 的输入数包含缓存命中，由适配器扣除后再填入。
// 每次 EventUsage 携带的都是截至目前的累计值，后者覆盖前者。
type Usage struct {
	InputTokens         int
	OutputTokens        int
	CacheReadTokens     int
	CacheCreationTokens int
}

func (u Usage) Total() int64 {
	return int64(u.InputTokens) + int64(u.OutputTokens) + int64(u.CacheReadTokens) + int64(u.CacheCreationTokens)
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	// ProviderMeta 保存必须原样回传给原厂商的不透明数据（如 Gemini thoughtSignature）。
	ProviderMeta *ProviderMeta `json:"provider_meta,omitempty"`
}

type ProviderMeta struct {
	Provider         string `json:"provider"`
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	IsError    bool   `json:"is_error,omitempty"`
}

type Attachment struct {
	Path     string `json:"path"`
	MimeType string `json:"mime_type"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // image | pdf
	Base64   string `json:"-"`
}

type UnifiedMessage struct {
	Role        string // user | assistant | tool
	Text        string
	Attachments []Attachment
	ToolCalls   []ToolCall
	ToolResults []ToolResult
}

type ToolDef struct {
	Name        string
	Description string
	Parameters  map[string]any // JSON Schema
	External    bool           // 由 API 调用方定义，schema 可能用到完整的 JSON Schema 语法
	Strict      bool           // 仅 OpenAI
}

// Params 是 OpenAI 兼容接口可传入的可选参数，零值表示未指定。
// 厂商没有对应能力的参数会被忽略，取值范围不同的会被收敛到目标厂商的范围。
type Params struct {
	Temperature, TopP                 *float64
	FrequencyPenalty, PresencePenalty *float64
	Seed                              *int64
	Stop                              []string
	ToolChoice                        string // "" | auto | none | required
	ToolName                          string // 强制调用的工具，优先于 ToolChoice
	ParallelTools                     *bool
	ReasoningEffort                   string // 仅 OpenAI
	Format                            *ResponseFormat
}

// ResponseFormat 要求输出 JSON；Schema 为空表示任意 JSON 对象。
type ResponseFormat struct {
	Name   string
	Schema map[string]any
	Strict *bool
}

type ChatRequest struct {
	Model        string
	SystemPrompt string
	MaxTokens    int
	Messages     []UnifiedMessage
	Tools        []ToolDef
	Params
}

type ProviderKey struct {
	ID        string
	Provider  string
	Label     string
	APIKey    string
	BaseURL   string
	ProxyURL  string
	OpenAIAPI string // responses | chat_completions
}

type LLMProvider interface {
	Name() string
	// StreamChat 正常结束返回 nil；厂商侧失败返回 *UpstreamError。
	StreamChat(ctx context.Context, key ProviderKey, req ChatRequest, onEvent func(StreamEvent)) error
}

type ErrKind string

const (
	ErrAuth      ErrKind = "auth"       // Key 无效或无权限
	ErrQuota     ErrKind = "quota"      // Key 余额耗尽
	ErrRateLimit ErrKind = "rate_limit" // 429
	ErrServer    ErrKind = "server"     // 5xx、超时、断流
	ErrRequest   ErrKind = "request"    // 请求本身有问题，换 Key 也没用
)

// UpstreamError 的 Message 来自厂商，仅用于内部分类；不能用于持久化或客户端响应。
type UpstreamError struct {
	Kind       ErrKind
	Status     int
	Message    string
	RetryAfter time.Duration
}

func (e *UpstreamError) Error() string {
	// 上游报文可能包含请求内容、Key 或其他私密信息，任何错误字符串都不得携带。
	return fmt.Sprintf("%s (HTTP %d)", e.Kind, e.Status)
}

// Retryable 表示换一个 Key 可能成功。
func (e *UpstreamError) Retryable() bool { return e.Kind != ErrRequest }

// Providers 返回全部已实现的适配器。
func Providers() map[string]LLMProvider {
	return map[string]LLMProvider{"anthropic": Anthropic{}, "openai": OpenAI{}, "google": Gemini{}}
}
