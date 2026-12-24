package llm

import (
	"context"
	"encoding/json"
	"strings"
)

type Anthropic struct{}

func (Anthropic) Name() string { return "anthropic" }

type obj = map[string]any

func (Anthropic) StreamChat(ctx context.Context, key ProviderKey, req ChatRequest, on func(StreamEvent)) error {
	body := obj{"model": req.Model, "max_tokens": req.MaxTokens, "stream": true, "messages": anthropicMessages(req.Messages)}
	system := req.SystemPrompt
	if f := req.Format; f != nil {
		// 不是所有 Claude 模型都支持原生结构化输出，统一用指令约束
		system = strings.TrimSpace(system + "\n\n" + jsonInstruction(f))
	}
	if system != "" {
		body["system"] = system
	}
	// 新模型不允许同时指定两者；取值上限为 1，OpenAI 为 2
	if req.Temperature != nil {
		body["temperature"] = min(*req.Temperature, 1)
	} else if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	var stops []string
	for _, s := range req.Stop {
		if strings.TrimSpace(s) != "" { // 纯空白的停止符会被拒绝
			stops = append(stops, s)
		}
	}
	if len(stops) > 0 {
		body["stop_sequences"] = stops
	}
	if len(req.Tools) > 0 {
		tools := []obj{}
		for _, t := range req.Tools {
			tools = append(tools, obj{"name": t.Name, "description": t.Description, "input_schema": t.Parameters})
		}
		body["tools"] = tools
		choice := obj{"type": "auto"}
		switch {
		case req.ToolName != "":
			choice = obj{"type": "tool", "name": req.ToolName}
		case req.ToolChoice == "required":
			choice["type"] = "any"
		case req.ToolChoice == "none":
			choice["type"] = "none"
		}
		if req.ParallelTools != nil && choice["type"] != "none" {
			choice["disable_parallel_tool_use"] = !*req.ParallelTools
		}
		body["tool_choice"] = choice
	}

	var usage Usage
	var tc toolCollector
	stop := StopEndTurn
	type block struct{ name, args string }
	blocks := map[int]*block{}

	headers := map[string]string{"x-api-key": key.APIKey, "anthropic-version": "2023-06-01"}
	return streamSSE(ctx, key, baseURL(key, "https://api.anthropic.com")+"/v1/messages", headers, body, func(data []byte) (bool, error) {
		type wireUsage struct {
			Input  *int `json:"input_tokens"`
			Output *int `json:"output_tokens"`
			Read   *int `json:"cache_read_input_tokens"`
			Write  *int `json:"cache_creation_input_tokens"`
		}
		var ev struct {
			Type         string
			Index        int
			Message      struct{ Usage wireUsage }
			Usage        wireUsage
			ContentBlock struct{ Type, Name string } `json:"content_block"`
			Delta        struct {
				Type, Text  string
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			}
			Error struct{ Type, Message string }
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, &UpstreamError{Kind: ErrServer, Message: "无法解析 Anthropic 事件"}
		}
		setUsage := func(w wireUsage) {
			for _, p := range []struct {
				src *int
				dst *int
			}{{w.Input, &usage.InputTokens}, {w.Output, &usage.OutputTokens}, {w.Read, &usage.CacheReadTokens}, {w.Write, &usage.CacheCreationTokens}} {
				if p.src != nil {
					*p.dst = *p.src
				}
			}
			u := usage
			on(StreamEvent{Type: EventUsage, Usage: &u})
		}
		switch ev.Type {
		case "message_start":
			setUsage(ev.Message.Usage)
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				blocks[ev.Index] = &block{name: ev.ContentBlock.Name}
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				on(StreamEvent{Type: EventTextDelta, Text: ev.Delta.Text})
			case "input_json_delta":
				if b := blocks[ev.Index]; b != nil {
					b.args += ev.Delta.PartialJSON
				}
			}
		case "content_block_stop":
			if b := blocks[ev.Index]; b != nil {
				tc.emit(on, b.name, b.args, nil)
				delete(blocks, ev.Index)
			}
		case "message_delta":
			setUsage(ev.Usage)
			switch ev.Delta.StopReason {
			case "tool_use":
				stop = StopToolUse
			case "max_tokens", "model_context_window_exceeded":
				stop = StopMaxTokens
			case "refusal":
				stop = StopContentFilter
			}
		case "message_stop":
			return true, tc.finish(on, stop)
		case "error":
			status := 500
			if ev.Error.Type == "overloaded_error" {
				status = 529
			}
			return false, classify(status, ev.Error.Type, ev.Error.Message)
		}
		return false, nil
	})
}

func anthropicMessages(msgs []UnifiedMessage) []obj {
	out := []obj{}
	for _, m := range msgs {
		role, content := "user", []obj{}
		switch m.Role {
		case "assistant":
			role = "assistant"
			if m.Text != "" {
				content = append(content, obj{"type": "text", "text": m.Text})
			}
			for _, c := range m.ToolCalls {
				content = append(content, obj{"type": "tool_use", "id": c.ID, "name": c.Name, "input": c.Arguments})
			}
		case "tool":
			for _, r := range m.ToolResults {
				content = append(content, obj{"type": "tool_result", "tool_use_id": r.ToolCallID, "content": nonEmpty(r.Content), "is_error": r.IsError})
			}
		default:
			for _, a := range m.Attachments {
				typ := "image"
				if a.Kind == "pdf" {
					typ = "document"
				}
				content = append(content, obj{"type": typ, "source": obj{"type": "base64", "media_type": a.MimeType, "data": a.Base64}})
			}
			if m.Text != "" {
				content = append(content, obj{"type": "text", "text": m.Text})
			}
		}
		if len(content) == 0 {
			continue
		}
		// 工具结果与后续用户消息同属 user，合并为一条
		if n := len(out); n > 0 && out[n-1]["role"] == role {
			out[n-1]["content"] = append(out[n-1]["content"].([]obj), content...)
			continue
		}
		out = append(out, obj{"role": role, "content": content})
	}
	// 在末尾打缓存断点：多轮与工具循环时可复用前缀
	if n := len(out); n > 0 {
		c := out[n-1]["content"].([]obj)
		c[len(c)-1]["cache_control"] = obj{"type": "ephemeral"}
	}
	return out
}

func jsonInstruction(f *ResponseFormat) string {
	s := "Respond with a single valid JSON object only. Do not add explanations or Markdown code fences."
	if f.Schema != nil {
		b, _ := json.Marshal(f.Schema)
		s += " It must conform to this JSON Schema:\n" + string(b)
	}
	return s
}

func nonEmpty(s string) string {
	if s == "" {
		return "(空)"
	}
	return s
}
