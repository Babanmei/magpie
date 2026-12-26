package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

// OpenAI 兼容接口的公共部分：错误格式、模型列表、以及把一次生成翻译成 OpenAI 协议的流程。
// 对话内容不落库，只记用量。

const maxAPIBody = 40 << 20

func oaErrorBody(code, msg string, status int) gin.H {
	typ := "invalid_request_error"
	switch {
	case status == 401:
		typ = "authentication_error"
	case status == 403:
		typ = "permission_error"
	case status == 429:
		typ = "rate_limit_error"
		if code == "insufficient_quota" {
			typ = code
		}
	case status >= 500:
		typ = "server_error"
	}
	return gin.H{"message": msg, "type": typ, "param": nil, "code": code}
}

func oaFail(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"error": oaErrorBody(code, msg, status)})
}

func oaErr(c *gin.Context, err error) {
	slog.Error("请求处理失败", "path", c.FullPath(), "err", err)
	oaFail(c, 500, "internal", "服务内部错误，请稍后重试")
}

func oaModel(m db.Model) gin.H {
	return gin.H{"id": m.Model, "object": "model", "created": 1735689600, "owned_by": m.Provider}
}

func (s *Server) oaModels(c *gin.Context) {
	ms, err := s.store.Models(c.Request.Context(), false)
	if err != nil {
		oaErr(c, err)
		return
	}
	data := []gin.H{}
	for _, m := range ms {
		if keyAllows(apiKey(c), m.Model) {
			data = append(data, oaModel(m))
		}
	}
	c.JSON(200, gin.H{"object": "list", "data": data})
}

func (s *Server) oaGetModel(c *gin.Context) {
	if m, ok := s.resolveModel(c, strings.Trim(c.Param("model"), "/")); ok {
		c.JSON(200, oaModel(m))
	}
}

func (s *Server) resolveModel(c *gin.Context, name string) (db.Model, bool) {
	m, err := s.store.Model(c.Request.Context(), name)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		oaErr(c, err)
		return m, false
	}
	if err != nil || !keyAllows(apiKey(c), name) {
		oaFail(c, 404, "model_not_found", fmt.Sprintf("模型 %q 不存在、已停用，或该 API Key 无权使用", name))
		return m, false
	}
	return m, true
}

func oaBind(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAPIBody)
	if err := json.NewDecoder(c.Request.Body).Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			oaFail(c, 413, "request_too_large", "请求体超过 40MB")
		} else {
			oaFail(c, 400, "invalid_request", "请求格式错误: "+err.Error())
		}
		return false
	}
	return true
}

// apiRequest 是两个兼容接口解析后的公共形式。
type apiRequest struct {
	model     string
	maxTokens *int
	req       llm.ChatRequest
}

// apiResult 是一次生成的最终结果。
type apiResult struct {
	stop  string
	usage llm.Usage
	text  string
	calls []llm.ToolCall
}

// apiStream 把生成过程写成某种 OpenAI 流式协议。
type apiStream interface {
	start()
	text(string)
	call(llm.ToolCall)
	done(apiResult)
	fail(code, msg string, status int)
}

// serveAPI 完成校验、预占额度、生成和输出。stream 为 nil 时等全部完成后用 full 输出。
func (s *Server) serveAPI(c *gin.Context, id string, m db.Model, r apiRequest, stream apiStream, full func(apiResult) any) {
	key := apiKey(c)
	if err := normalize(&r.req, m, s.sigs.get); err != nil {
		oaFail(c, 400, "invalid_request", err.Error())
		return
	}
	r.req.MaxTokens = m.MaxOutputTokens
	if r.maxTokens != nil {
		if *r.maxTokens < 1 {
			oaFail(c, 400, "invalid_request", "输出 Token 上限必须大于 0")
			return
		}
		r.req.MaxTokens = min(*r.maxTokens, m.MaxOutputTokens)
	}
	est := db.EstimateInput(r.req.Messages, r.req.SystemPrompt)
	for _, t := range r.req.Tools {
		b, _ := json.Marshal(t.Parameters)
		est += db.EstimateTokens(t.Name+t.Description) + db.EstimateTokens(string(b))
	}
	err := s.store.BeginAPI(c.Request.Context(), db.BeginAPIParams{RequestID: id, UserID: key.UserID, Key: key, Model: m, EstimatedInput: est,
		MaxTokens: r.req.MaxTokens, MaxConcurrent: s.cfg.MaxAPIConcurrentPerUser, TTL: s.cfg.GenerationTimeout + time.Minute})
	switch {
	case errors.Is(err, db.ErrInactive):
		oaFail(c, 403, "account_inactive", err.Error())
		return
	case errors.Is(err, db.ErrQuotaExceeded), errors.Is(err, db.ErrKeyQuotaExceeded):
		// SDK 会自动重试 429，额度问题重试没有意义
		c.Header("X-Should-Retry", "false")
		oaFail(c, 429, "insufficient_quota", err.Error())
		return
	case errors.Is(err, db.ErrTooManyRequests):
		c.Header("Retry-After", "2")
		oaFail(c, 429, "rate_limit_exceeded", "同时进行的 API 请求过多")
		return
	case errors.Is(err, db.ErrPricingRequired):
		oaFail(c, 400, "price_required", err.Error())
		return
	case errors.Is(err, db.ErrInsufficientBalance):
		oaFail(c, 402, "insufficient_balance", err.Error())
		return
	case err != nil:
		oaErr(c, err)
		return
	}

	events := make(chan sseEvent, 64)
	gone := make(chan struct{})
	defer close(gone)
	g := &generation{s: s, estimatedInput: est,
		p:     db.FinishParams{RequestID: id, UserID: key.UserID, APIKeyID: key.ID, APIKeyName: key.Name, Model: m},
		build: func(context.Context) llm.ChatRequest { return r.req },
		send: func(name string, data any) {
			select {
			case events <- sseEvent{name, data}:
			case <-gone:
			}
		}}
	genCtx, cancel, done := s.runs.start(context.WithoutCancel(c.Request.Context()), id, key.UserID, s.cfg.GenerationTimeout)
	go func() {
		defer close(events)
		defer done()
		g.run(genCtx)
	}()
	// 与 App 对话不同：调用方断开后拿不回结果，继续生成只会浪费额度
	stop := context.AfterFunc(c.Request.Context(), func() { cancel(errCancelled) })
	defer stop()

	// 首个事件到达前不发响应头，这样启动失败能返回准确的 HTTP 状态码；
	// 等待过久则先发响应头并持续心跳，避免中间代理超时。
	started := false
	begin := func() {
		if stream == nil || started {
			return
		}
		started = true
		h := c.Writer.Header()
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		stream.start()
	}
	c.Header("X-Request-Id", id)
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-tick.C:
			if stream != nil {
				begin()
				fmt.Fprint(c.Writer, ": ping\n\n")
				c.Writer.Flush()
			}
		case e, ok := <-events:
			if !ok {
				return
			}
			switch data := e.data.(gin.H); e.name {
			case "delta":
				begin()
				if stream != nil {
					stream.text(data["text"].(string))
				}
			case "tool_call":
				begin()
				if stream != nil {
					stream.call(llm.ToolCall{ID: data["id"].(string), Name: data["name"].(string), Arguments: data["arguments"].(json.RawMessage)})
				}
			case "error":
				code, msg := data["code"].(string), data["message"].(string)
				if started {
					stream.fail(code, msg, errorStatus(code))
				} else {
					oaFail(c, errorStatus(code), code, msg)
				}
				return
			case "done":
				begin()
				// 生成协程在发出 done 后不再写这些字段
				res := apiResult{stop: g.stop, text: g.text.String(), calls: g.calls, usage: llm.Usage{
					InputTokens: data["input_tokens"].(int), OutputTokens: data["output_tokens"].(int),
					CacheReadTokens: data["cache_read_tokens"].(int), CacheCreationTokens: data["cache_creation_tokens"].(int)}}
				if stream != nil {
					stream.done(res)
				} else {
					c.JSON(200, full(res))
				}
				return
			}
		}
	}
}

func errorStatus(code string) int {
	switch code {
	case "upstream_rejected", "price_required":
		return 400
	case "insufficient_balance":
		return 402
	case "upstream_busy", "key_quota_exceeded":
		return 429
	case "no_available_key", "server_restarting":
		return 503
	case "generation_timeout":
		return 504
	case "persist_failed", "internal":
		return 500
	}
	return 502
}

func writeSSE(c *gin.Context, event string, data any) {
	b, _ := json.Marshal(data)
	if event != "" {
		fmt.Fprintf(c.Writer, "event: %s\n", event)
	}
	fmt.Fprintf(c.Writer, "data: %s\n\n", b)
	c.Writer.Flush()
}

// ---- Chat Completions ----

type ccReq struct {
	Model               string          `json:"model"`
	Messages            []ccMessage     `json:"messages"`
	Stream              bool            `json:"stream"`
	StreamOptions       *streamOptions  `json:"stream_options"`
	MaxTokens           *int            `json:"max_tokens"`
	MaxCompletionTokens *int            `json:"max_completion_tokens"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	FrequencyPenalty    *float64        `json:"frequency_penalty"`
	PresencePenalty     *float64        `json:"presence_penalty"`
	Seed                *int64          `json:"seed"`
	Stop                json.RawMessage `json:"stop"`
	N                   *int            `json:"n"`
	Logprobs            bool            `json:"logprobs"`
	Tools               []ccTool        `json:"tools"`
	ToolChoice          json.RawMessage `json:"tool_choice"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls"`
	ReasoningEffort     string          `json:"reasoning_effort"`
	ResponseFormat      *struct {
		Type       string      `json:"type"`
		JSONSchema *jsonSchema `json:"json_schema"`
	} `json:"response_format"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type jsonSchema struct {
	Name   string         `json:"name"`
	Schema map[string]any `json:"schema"`
	Strict *bool          `json:"strict"`
}

type ccMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type ccTool struct {
	Type     string `json:"type"`
	Function fnDef  `json:"function"`
}

type fnDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	Strict      *bool          `json:"strict"`
}

func (f fnDef) tool() llm.ToolDef {
	if f.Parameters == nil {
		f.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	delete(f.Parameters, "$schema") // 部分厂商不认识
	return llm.ToolDef{Name: f.Name, Description: f.Description, Parameters: f.Parameters, External: true, Strict: f.Strict != nil && *f.Strict}
}

func (s *Server) chatCompletions(c *gin.Context) {
	var r ccReq
	if !oaBind(c, &r) {
		return
	}
	m, ok := s.resolveModel(c, r.Model)
	if !ok {
		return
	}
	a, err := r.parse()
	if err != nil {
		oaFail(c, 400, "invalid_request", err.Error())
		return
	}
	reqID := uuid.NewString()
	id, created := "chatcmpl-"+strings.ReplaceAll(reqID, "-", ""), time.Now().Unix()
	var stream apiStream
	if r.Stream {
		stream = &ccStream{c: c, id: id, created: created, model: m.Model, usage: r.StreamOptions != nil && r.StreamOptions.IncludeUsage}
	}
	s.serveAPI(c, reqID, m, a, stream, func(res apiResult) any {
		msg := gin.H{"role": "assistant", "content": res.text, "refusal": nil}
		if len(res.calls) > 0 {
			calls := []gin.H{}
			for _, t := range res.calls {
				calls = append(calls, ccCall(t))
			}
			msg["tool_calls"] = calls
			if res.text == "" {
				msg["content"] = nil
			}
		}
		return gin.H{"id": id, "object": "chat.completion", "created": created, "model": m.Model, "usage": ccUsage(res.usage),
			"choices": []gin.H{{"index": 0, "message": msg, "logprobs": nil, "finish_reason": ccFinish(res.stop)}}}
	})
}

func (r ccReq) parse() (a apiRequest, err error) {
	if r.N != nil && *r.N != 1 {
		return a, errors.New("只支持 n = 1")
	}
	if r.Logprobs {
		return a, errors.New("不支持 logprobs")
	}
	a.maxTokens = r.MaxCompletionTokens
	if a.maxTokens == nil {
		a.maxTokens = r.MaxTokens
	}
	q := &a.req
	q.Params = llm.Params{Temperature: r.Temperature, TopP: r.TopP, FrequencyPenalty: r.FrequencyPenalty, PresencePenalty: r.PresencePenalty,
		Seed: r.Seed, ParallelTools: r.ParallelToolCalls, ReasoningEffort: r.ReasoningEffort}
	if len(r.Stop) > 0 && string(r.Stop) != "null" {
		var one string
		if json.Unmarshal(r.Stop, &one) == nil {
			q.Stop = []string{one}
		} else if json.Unmarshal(r.Stop, &q.Stop) != nil {
			return a, errors.New("stop 必须是字符串或字符串数组")
		}
	}
	if f := r.ResponseFormat; f != nil {
		if q.Format, err = parseFormat(f.Type, f.JSONSchema); err != nil {
			return
		}
	}
	for _, t := range r.Tools {
		if t.Type != "function" || t.Function.Name == "" {
			return a, errors.New("tools 只支持 function 类型")
		}
		q.Tools = append(q.Tools, t.Function.tool())
	}
	if err = parseToolChoice(r.ToolChoice, q); err != nil {
		return
	}
	for i, m := range r.Messages {
		text, files, err := parseContent(m.Content)
		if err != nil {
			return a, fmt.Errorf("messages[%d]: %w", i, err)
		}
		switch m.Role {
		case "system", "developer":
			addSystem(q, text)
		case "user":
			q.Messages = append(q.Messages, llm.UnifiedMessage{Role: "user", Text: text, Attachments: files})
		case "assistant":
			u := llm.UnifiedMessage{Role: "assistant", Text: text}
			for _, t := range m.ToolCalls {
				u.ToolCalls = append(u.ToolCalls, llm.ToolCall{ID: t.ID, Name: t.Function.Name, Arguments: json.RawMessage(t.Function.Arguments)})
			}
			q.Messages = append(q.Messages, u)
		case "tool":
			if len(files) > 0 {
				return a, fmt.Errorf("messages[%d]: 工具结果只支持文本", i)
			}
			q.Messages = append(q.Messages, llm.UnifiedMessage{Role: "tool", ToolResults: []llm.ToolResult{{ToolCallID: m.ToolCallID, Content: text}}})
		default:
			return a, fmt.Errorf("messages[%d]: 不支持的 role %q", i, m.Role)
		}
	}
	return a, nil
}

func ccCall(t llm.ToolCall) gin.H {
	return gin.H{"id": t.ID, "type": "function", "function": gin.H{"name": t.Name, "arguments": string(t.Arguments)}}
}

func ccUsage(u llm.Usage) gin.H {
	in := u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens
	return gin.H{"prompt_tokens": in, "completion_tokens": u.OutputTokens, "total_tokens": in + u.OutputTokens,
		"prompt_tokens_details": gin.H{"cached_tokens": u.CacheReadTokens}}
}

func ccFinish(stop string) string {
	switch stop {
	case llm.StopToolUse:
		return "tool_calls"
	case llm.StopMaxTokens:
		return "length"
	case llm.StopContentFilter:
		return "content_filter"
	}
	return "stop"
}

type ccStream struct {
	c         *gin.Context
	id, model string
	created   int64
	usage     bool
	calls     int
}

func (s *ccStream) chunk(choices []gin.H, usage any) {
	b := gin.H{"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model, "choices": choices}
	if s.usage {
		b["usage"] = usage
	}
	writeSSE(s.c, "", b)
}

func (s *ccStream) delta(d gin.H, finish any) {
	s.chunk([]gin.H{{"index": 0, "delta": d, "logprobs": nil, "finish_reason": finish}}, nil)
}

func (s *ccStream) start()        { s.delta(gin.H{"role": "assistant", "content": ""}, nil) }
func (s *ccStream) text(t string) { s.delta(gin.H{"content": t}, nil) }
func (s *ccStream) call(t llm.ToolCall) {
	d := ccCall(t)
	d["index"] = s.calls
	s.calls++
	s.delta(gin.H{"tool_calls": []gin.H{d}}, nil)
}
func (s *ccStream) done(r apiResult) {
	s.delta(gin.H{}, ccFinish(r.stop))
	if s.usage {
		s.chunk([]gin.H{}, ccUsage(r.usage))
	}
	s.end()
}
func (s *ccStream) fail(code, msg string, status int) {
	writeSSE(s.c, "", gin.H{"error": oaErrorBody(code, msg, status)})
	s.end()
}
func (s *ccStream) end() {
	fmt.Fprint(s.c.Writer, "data: [DONE]\n\n")
	s.c.Writer.Flush()
}
