package llm

import (
	"context"
	"encoding/json"
	"slices"
)

type OpenAI struct{}

func (OpenAI) Name() string { return "openai" }

const openAIBase = "https://api.openai.com/v1"

func (OpenAI) StreamChat(ctx context.Context, key ProviderKey, req ChatRequest, on func(StreamEvent)) error {
	// Responses API 没有这几个参数，用到时改走 Chat Completions
	if key.OpenAIAPI == "chat_completions" || len(req.Stop) > 0 || req.Seed != nil || req.FrequencyPenalty != nil || req.PresencePenalty != nil {
		return openAIChat(ctx, key, req, on)
	}
	return openAIResponses(ctx, key, req, on)
}

func dataURL(a Attachment) string { return "data:" + a.MimeType + ";base64," + a.Base64 }

// 输入数包含缓存命中，扣除后才能与 Anthropic 的口径一致。
func openAIUsage(on func(StreamEvent), input, cached, output int) {
	cached = min(cached, input)
	on(StreamEvent{Type: EventUsage, Usage: &Usage{InputTokens: input - cached, CacheReadTokens: cached, OutputTokens: output}})
}

// ---- Responses API ----

func openAIResponses(ctx context.Context, key ProviderKey, req ChatRequest, on func(StreamEvent)) error {
	input := []obj{}
	for _, m := range req.Messages {
		switch m.Role {
		case "assistant":
			if m.Text != "" {
				input = append(input, obj{"type": "message", "role": "assistant", "content": []obj{{"type": "output_text", "text": m.Text}}})
			}
			for _, c := range m.ToolCalls {
				input = append(input, obj{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": string(c.Arguments)})
			}
		case "tool":
			for _, r := range m.ToolResults {
				input = append(input, obj{"type": "function_call_output", "call_id": r.ToolCallID, "output": toolOutput(r)})
			}
		default:
			content := []obj{}
			for _, a := range m.Attachments {
				if a.Kind == "pdf" {
					content = append(content, obj{"type": "input_file", "filename": a.Name, "file_data": dataURL(a)})
				} else {
					content = append(content, obj{"type": "input_image", "image_url": dataURL(a), "detail": "auto"})
				}
			}
			if m.Text != "" {
				content = append(content, obj{"type": "input_text", "text": m.Text})
			}
			input = append(input, obj{"type": "message", "role": "user", "content": content})
		}
	}
	// store=false：对话只保存在自己的数据库，不留存在 OpenAI 侧
	body := obj{"model": req.Model, "input": input, "max_output_tokens": req.MaxTokens, "stream": true, "store": false}
	if req.SystemPrompt != "" {
		body["instructions"] = req.SystemPrompt
	}
	if len(req.Tools) > 0 {
		tools := []obj{}
		for _, t := range req.Tools {
			tools = append(tools, obj{"type": "function", "name": t.Name, "description": t.Description, "parameters": t.Parameters, "strict": t.Strict})
		}
		body["tools"] = tools
		openAIToolChoice(body, req, func(name string) obj { return obj{"type": "function", "name": name} })
	}
	openAISampling(body, req)
	if req.ReasoningEffort != "" {
		body["reasoning"] = obj{"effort": req.ReasoningEffort}
	}
	if f := req.Format; f != nil {
		format := obj{"type": "json_object"}
		if f.Schema != nil {
			format = jsonSchemaFormat(f)
			format["type"] = "json_schema"
		}
		body["text"] = obj{"format": format}
	}

	var tc toolCollector
	headers := map[string]string{"Authorization": "Bearer " + key.APIKey}
	return streamSSE(ctx, key, baseURL(key, openAIBase)+"/responses", headers, body, func(data []byte) (bool, error) {
		var ev struct {
			Type, Delta, Code, Message string
			Item                       struct{ Type, Name, Arguments string }
			Response                   struct {
				Usage *struct {
					Input   int `json:"input_tokens"`
					Output  int `json:"output_tokens"`
					Details struct {
						Cached int `json:"cached_tokens"`
					} `json:"input_tokens_details"`
				}
				Incomplete struct{ Reason string } `json:"incomplete_details"`
				Error      struct{ Code, Message string }
			}
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, &UpstreamError{Kind: ErrServer, Message: "无法解析 OpenAI 事件"}
		}
		if u := ev.Response.Usage; u != nil {
			openAIUsage(on, u.Input, u.Details.Cached, u.Output)
		}
		switch ev.Type {
		case "response.output_text.delta", "response.refusal.delta":
			on(StreamEvent{Type: EventTextDelta, Text: ev.Delta})
		case "response.output_item.done":
			if ev.Item.Type == "function_call" {
				tc.emit(on, ev.Item.Name, ev.Item.Arguments, nil)
			}
		case "response.completed":
			return true, tc.finish(on, StopEndTurn)
		case "response.incomplete":
			stop := StopMaxTokens
			if ev.Response.Incomplete.Reason == "content_filter" {
				stop = StopContentFilter
			}
			return true, tc.finish(on, stop)
		case "response.failed":
			return false, classify(500, ev.Response.Error.Code, ev.Response.Error.Message)
		case "error":
			return false, classify(500, ev.Code, ev.Message)
		}
		return false, nil
	})
}

func openAISampling(body obj, req ChatRequest) {
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
}

func openAIToolChoice(body obj, req ChatRequest, named func(string) obj) {
	if req.ToolName != "" {
		body["tool_choice"] = named(req.ToolName)
	} else if req.ToolChoice != "" {
		body["tool_choice"] = req.ToolChoice
	}
	if req.ParallelTools != nil {
		body["parallel_tool_calls"] = *req.ParallelTools
	}
}

func jsonSchemaFormat(f *ResponseFormat) obj {
	o := obj{"name": f.Name, "schema": f.Schema}
	if f.Strict != nil {
		o["strict"] = *f.Strict
	}
	return o
}

func toolOutput(r ToolResult) string {
	if r.IsError {
		return "ERROR: " + r.Content
	}
	return r.Content
}

// ---- Chat Completions API（主要用于兼容中转）----

func openAIChat(ctx context.Context, key ProviderKey, req ChatRequest, on func(StreamEvent)) error {
	msgs := []obj{}
	if req.SystemPrompt != "" {
		msgs = append(msgs, obj{"role": "system", "content": req.SystemPrompt})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "assistant":
			msg := obj{"role": "assistant", "content": m.Text}
			if len(m.ToolCalls) > 0 {
				calls := []obj{}
				for _, c := range m.ToolCalls {
					calls = append(calls, obj{"id": c.ID, "type": "function", "function": obj{"name": c.Name, "arguments": string(c.Arguments)}})
				}
				msg["tool_calls"] = calls
			}
			msgs = append(msgs, msg)
		case "tool":
			for _, r := range m.ToolResults {
				msgs = append(msgs, obj{"role": "tool", "tool_call_id": r.ToolCallID, "content": toolOutput(r)})
			}
		default:
			if len(m.Attachments) == 0 {
				msgs = append(msgs, obj{"role": "user", "content": m.Text})
				continue
			}
			content := []obj{}
			for _, a := range m.Attachments {
				if a.Kind == "pdf" {
					content = append(content, obj{"type": "file", "file": obj{"filename": a.Name, "file_data": dataURL(a)}})
				} else {
					content = append(content, obj{"type": "image_url", "image_url": obj{"url": dataURL(a)}})
				}
			}
			if m.Text != "" {
				content = append(content, obj{"type": "text", "text": m.Text})
			}
			msgs = append(msgs, obj{"role": "user", "content": content})
		}
	}
	body := obj{"model": req.Model, "messages": msgs, "stream": true, "stream_options": obj{"include_usage": true}}
	// 官方的推理模型只接受新参数名，而许多中转只认识旧的
	if key.BaseURL == "" {
		body["max_completion_tokens"] = req.MaxTokens
	} else {
		body["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		tools := []obj{}
		for _, t := range req.Tools {
			fn := obj{"name": t.Name, "description": t.Description, "parameters": t.Parameters}
			if t.Strict {
				fn["strict"] = true
			}
			tools = append(tools, obj{"type": "function", "function": fn})
		}
		body["tools"] = tools
		openAIToolChoice(body, req, func(name string) obj { return obj{"type": "function", "function": obj{"name": name}} })
	}
	openAISampling(body, req)
	if len(req.Stop) > 0 {
		body["stop"] = req.Stop
	}
	if req.Seed != nil {
		body["seed"] = *req.Seed
	}
	if req.FrequencyPenalty != nil {
		body["frequency_penalty"] = *req.FrequencyPenalty
	}
	if req.PresencePenalty != nil {
		body["presence_penalty"] = *req.PresencePenalty
	}
	if req.ReasoningEffort != "" {
		body["reasoning_effort"] = req.ReasoningEffort
	}
	if f := req.Format; f != nil {
		body["response_format"] = obj{"type": "json_object"}
		if f.Schema != nil {
			body["response_format"] = obj{"type": "json_schema", "json_schema": jsonSchemaFormat(f)}
		}
	}

	var tc toolCollector
	type call struct{ name, args string }
	calls := map[int]*call{}
	stop := ""
	headers := map[string]string{"Authorization": "Bearer " + key.APIKey}
	return streamSSE(ctx, key, baseURL(key, openAIBase)+"/chat/completions", headers, body, func(data []byte) (bool, error) {
		if string(data) == "[DONE]" {
			if stop == "" {
				return false, &UpstreamError{Kind: ErrServer, Message: "流在完成前中断"}
			}
			idx := make([]int, 0, len(calls))
			for i := range calls {
				idx = append(idx, i)
			}
			slices.Sort(idx)
			for _, i := range idx {
				tc.emit(on, calls[i].name, calls[i].args, nil)
			}
			return true, tc.finish(on, stop)
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content, Refusal string
					ToolCalls        []struct {
						Index    int
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
				FinishReason string `json:"finish_reason"`
			}
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
				Details    struct {
					Cached int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			}
			Error json.RawMessage
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, &UpstreamError{Kind: ErrServer, Message: "无法解析 OpenAI 事件"}
		}
		if len(ev.Error) > 0 && string(ev.Error) != "null" {
			msg, code := parseError(data)
			return false, classify(500, code, msg)
		}
		for _, ch := range ev.Choices {
			if t := ch.Delta.Content + ch.Delta.Refusal; t != "" {
				on(StreamEvent{Type: EventTextDelta, Text: t})
			}
			for _, d := range ch.Delta.ToolCalls {
				c := calls[d.Index]
				if c == nil {
					c = &call{}
					calls[d.Index] = c
				}
				c.name += d.Function.Name
				c.args += d.Function.Arguments
			}
			switch ch.FinishReason {
			case "":
			case "length":
				stop = StopMaxTokens
			case "content_filter":
				stop = StopContentFilter
			default:
				stop = StopEndTurn
			}
		}
		if u := ev.Usage; u != nil {
			openAIUsage(on, u.Prompt, u.Details.Cached, u.Completion)
		}
		return false, nil
	})
}
