package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

// ---- Responses API（无状态子集）----

type respReq struct {
	Model              string          `json:"model"`
	Input              json.RawMessage `json:"input"`
	Instructions       string          `json:"instructions"`
	PreviousResponseID string          `json:"previous_response_id"`
	Background         bool            `json:"background"`
	Stream             bool            `json:"stream"`
	MaxOutputTokens    *int            `json:"max_output_tokens"`
	Temperature        *float64        `json:"temperature"`
	TopP               *float64        `json:"top_p"`
	ParallelToolCalls  *bool           `json:"parallel_tool_calls"`
	ToolChoice         json.RawMessage `json:"tool_choice"`
	Tools              []struct {
		Type string `json:"type"`
		fnDef
	} `json:"tools"`
	Reasoning struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	Text struct {
		Format *struct {
			Type string `json:"type"`
			jsonSchema
		} `json:"format"`
	} `json:"text"`
}

type respItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
}

func (r respReq) parse() (a apiRequest, err error) {
	if r.PreviousResponseID != "" {
		return a, errors.New("本服务不保存对话，不支持 previous_response_id，请在 input 中携带完整历史")
	}
	if r.Background {
		return a, errors.New("不支持 background 模式")
	}
	a.maxTokens = r.MaxOutputTokens
	q := &a.req
	q.SystemPrompt = r.Instructions
	q.Params = llm.Params{Temperature: r.Temperature, TopP: r.TopP, ParallelTools: r.ParallelToolCalls, ReasoningEffort: r.Reasoning.Effort}
	if f := r.Text.Format; f != nil {
		if q.Format, err = parseFormat(f.Type, &f.jsonSchema); err != nil {
			return
		}
	}
	for _, t := range r.Tools {
		// Codex 等客户端总会附带 web_search 等 OpenAI 托管工具，网关无法执行，只保留函数工具
		if t.Type == "function" && t.Name != "" {
			q.Tools = append(q.Tools, t.tool())
		}
	}
	if err = parseToolChoice(r.ToolChoice, q); err != nil {
		return
	}
	var one string
	if json.Unmarshal(r.Input, &one) == nil {
		q.Messages = []llm.UnifiedMessage{{Role: "user", Text: one}}
		return
	}
	var items []respItem
	if json.Unmarshal(r.Input, &items) != nil {
		return a, errors.New("input 必须是字符串或数组")
	}
	for i, it := range items {
		switch it.Type {
		case "", "message":
			text, files, err := parseContent(it.Content)
			if err != nil {
				return a, fmt.Errorf("input[%d]: %w", i, err)
			}
			switch it.Role {
			case "system", "developer":
				addSystem(q, text)
			case "user", "assistant":
				q.Messages = append(q.Messages, llm.UnifiedMessage{Role: it.Role, Text: text, Attachments: files})
			default:
				return a, fmt.Errorf("input[%d]: 不支持的 role %q", i, it.Role)
			}
		case "function_call":
			call := llm.ToolCall{ID: it.CallID, Name: it.Name, Arguments: json.RawMessage(it.Arguments)}
			// 文本与多个调用在 Responses 中是并列条目，其他厂商要求属于同一条 assistant 消息
			if n := len(q.Messages); n > 0 && q.Messages[n-1].Role == "assistant" {
				q.Messages[n-1].ToolCalls = append(q.Messages[n-1].ToolCalls, call)
			} else {
				q.Messages = append(q.Messages, llm.UnifiedMessage{Role: "assistant", ToolCalls: []llm.ToolCall{call}})
			}
		case "function_call_output":
			text, files, err := parseContent(it.Output)
			if err != nil || len(files) > 0 {
				return a, fmt.Errorf("input[%d]: 工具结果只支持文本", i)
			}
			q.Messages = append(q.Messages, llm.UnifiedMessage{Role: "tool", ToolResults: []llm.ToolResult{{ToolCallID: it.CallID, Content: text}}})
		case "reasoning": // 加密的思考内容只对原模型有意义
		default:
			return a, fmt.Errorf("input[%d]: 不支持的类型 %q", i, it.Type)
		}
	}
	return a, nil
}

func (s *Server) responses(c *gin.Context) {
	var r respReq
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
	w := &respStream{c: c, id: strings.ReplaceAll(reqID, "-", ""), created: time.Now().Unix(), req: r, model: m.Model}
	var stream apiStream
	if r.Stream {
		stream = w
	}
	s.serveAPI(c, reqID, m, a, stream, func(res apiResult) any {
		if res.text != "" {
			w.output = append(w.output, w.message(res.text, "completed"))
		}
		for _, t := range res.calls {
			w.output = append(w.output, w.function(t, string(t.Arguments), "completed"))
		}
		return w.final(res)
	})
}

type respStream struct {
	c       *gin.Context
	id      string
	model   string
	created int64
	req     respReq
	seq     int
	output  []gin.H
	buf     strings.Builder // 正在输出的文本条目
	open    bool
}

func (s *respStream) object(status string, usage any) gin.H {
	out := s.output
	if out == nil {
		out = []gin.H{}
	}
	var instructions any
	if s.req.Instructions != "" {
		instructions = s.req.Instructions
	}
	choice := any("auto")
	if len(s.req.ToolChoice) > 0 && string(s.req.ToolChoice) != "null" {
		choice = s.req.ToolChoice
	}
	tools := []gin.H{}
	for _, t := range s.req.Tools {
		if t.Type == "function" {
			tools = append(tools, gin.H{"type": "function", "name": t.Name, "description": t.Description, "parameters": t.Parameters, "strict": t.Strict != nil && *t.Strict})
		}
	}
	return gin.H{"id": "resp_" + s.id, "object": "response", "created_at": s.created, "status": status, "error": nil, "incomplete_details": nil,
		"instructions": instructions, "max_output_tokens": s.req.MaxOutputTokens, "model": s.model, "output": out,
		"parallel_tool_calls": s.req.ParallelToolCalls == nil || *s.req.ParallelToolCalls, "previous_response_id": nil,
		"reasoning": gin.H{"effort": nil, "summary": nil}, "store": false, "temperature": s.req.Temperature, "top_p": s.req.TopP,
		"text": gin.H{"format": gin.H{"type": "text"}}, "tool_choice": choice, "tools": tools, "truncation": "disabled", "usage": usage, "metadata": gin.H{}}
}

func (s *respStream) final(r apiResult) gin.H {
	in := r.usage.InputTokens + r.usage.CacheReadTokens + r.usage.CacheCreationTokens
	o := s.object("completed", gin.H{"input_tokens": in, "input_tokens_details": gin.H{"cached_tokens": r.usage.CacheReadTokens},
		"output_tokens": r.usage.OutputTokens, "output_tokens_details": gin.H{"reasoning_tokens": 0}, "total_tokens": in + r.usage.OutputTokens})
	switch r.stop {
	case llm.StopMaxTokens:
		o["status"], o["incomplete_details"] = "incomplete", gin.H{"reason": "max_output_tokens"}
	case llm.StopContentFilter:
		o["status"], o["incomplete_details"] = "incomplete", gin.H{"reason": "content_filter"}
	}
	return o
}

func (s *respStream) message(text, status string) gin.H {
	content := []gin.H{}
	if status == "completed" {
		content = append(content, outputText(text))
	}
	return gin.H{"id": fmt.Sprintf("msg_%s_%d", s.id, len(s.output)), "type": "message", "role": "assistant", "status": status, "content": content}
}

func outputText(t string) gin.H {
	return gin.H{"type": "output_text", "text": t, "annotations": []any{}, "logprobs": []any{}}
}

func (s *respStream) function(t llm.ToolCall, args, status string) gin.H {
	return gin.H{"id": "fc_" + t.ID, "type": "function_call", "call_id": t.ID, "name": t.Name, "arguments": args, "status": status}
}

func (s *respStream) emit(event string, d gin.H) {
	d["type"], d["sequence_number"] = event, s.seq
	s.seq++
	writeSSE(s.c, event, d)
}

func (s *respStream) start() {
	s.emit("response.created", gin.H{"response": s.object("in_progress", nil)})
	s.emit("response.in_progress", gin.H{"response": s.object("in_progress", nil)})
}

func (s *respStream) text(t string) {
	i, item := len(s.output), s.message("", "in_progress")
	if !s.open {
		s.open = true
		s.emit("response.output_item.added", gin.H{"output_index": i, "item": item})
		s.emit("response.content_part.added", gin.H{"output_index": i, "content_index": 0, "item_id": item["id"], "part": outputText("")})
	}
	s.buf.WriteString(t)
	s.emit("response.output_text.delta", gin.H{"output_index": i, "content_index": 0, "item_id": item["id"], "delta": t, "logprobs": []any{}})
}

func (s *respStream) closeText() {
	if !s.open {
		return
	}
	i, text := len(s.output), s.buf.String()
	item := s.message(text, "completed")
	s.emit("response.output_text.done", gin.H{"output_index": i, "content_index": 0, "item_id": item["id"], "text": text, "logprobs": []any{}})
	s.emit("response.content_part.done", gin.H{"output_index": i, "content_index": 0, "item_id": item["id"], "part": outputText(text)})
	s.emit("response.output_item.done", gin.H{"output_index": i, "item": item})
	s.output = append(s.output, item)
	s.open = false
	s.buf.Reset()
}

func (s *respStream) call(t llm.ToolCall) {
	s.closeText()
	i, args := len(s.output), string(t.Arguments)
	item := s.function(t, args, "completed")
	s.emit("response.output_item.added", gin.H{"output_index": i, "item": s.function(t, "", "in_progress")})
	s.emit("response.function_call_arguments.delta", gin.H{"output_index": i, "item_id": item["id"], "delta": args})
	s.emit("response.function_call_arguments.done", gin.H{"output_index": i, "item_id": item["id"], "name": t.Name, "arguments": args})
	s.emit("response.output_item.done", gin.H{"output_index": i, "item": item})
	s.output = append(s.output, item)
}

func (s *respStream) done(r apiResult) {
	s.closeText()
	o := s.final(r)
	s.emit("response."+o["status"].(string), gin.H{"response": o})
}

func (s *respStream) fail(code, msg string, _ int) {
	s.closeText()
	o := s.object("failed", nil)
	o["error"] = gin.H{"code": code, "message": msg}
	s.emit("response.failed", gin.H{"response": o})
}
