package llm

import (
	"context"
	"encoding/json"
	"net/url"
)

type Gemini struct{}

func (Gemini) Name() string { return "google" }

// 历史里来自其他厂商的工具调用没有签名，Google 文档规定用此占位值跳过校验。
const skipSignature = "skip_thought_signature_validator"

func (Gemini) StreamChat(ctx context.Context, key ProviderKey, req ChatRequest, on func(StreamEvent)) error {
	gen := obj{"maxOutputTokens": req.MaxTokens}
	if req.Temperature != nil {
		gen["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		gen["topP"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		gen["stopSequences"] = req.Stop
	}
	if req.Seed != nil {
		gen["seed"] = *req.Seed
	}
	// Gemini 不支持工具与 JSON 输出同时使用，此时以工具为准
	if f := req.Format; f != nil && len(req.Tools) == 0 {
		gen["responseMimeType"] = "application/json"
		if f.Schema != nil {
			gen["responseJsonSchema"] = f.Schema
		}
	}
	body := obj{"contents": geminiContents(req.Messages), "generationConfig": gen}
	if req.SystemPrompt != "" {
		body["systemInstruction"] = obj{"parts": []obj{{"text": req.SystemPrompt}}}
	}
	if len(req.Tools) > 0 {
		decls := []obj{}
		for _, t := range req.Tools {
			field := "parameters" // 只接受 OpenAPI 子集
			if t.External {
				field = "parametersJsonSchema"
			}
			decls = append(decls, obj{"name": t.Name, "description": t.Description, field: t.Parameters})
		}
		body["tools"] = []obj{{"functionDeclarations": decls}}
		fc := obj{}
		switch {
		case req.ToolName != "":
			fc = obj{"mode": "ANY", "allowedFunctionNames": []string{req.ToolName}}
		case req.ToolChoice == "required":
			fc["mode"] = "ANY"
		case req.ToolChoice == "none":
			fc["mode"] = "NONE"
		}
		if len(fc) > 0 {
			body["toolConfig"] = obj{"functionCallingConfig": fc}
		}
	}

	var tc toolCollector
	// Key 放请求头而不是 URL，避免出现在代理与错误日志里
	headers := map[string]string{"x-goog-api-key": key.APIKey}
	endpoint := baseURL(key, "https://generativelanguage.googleapis.com") + "/v1beta/models/" + url.PathEscape(req.Model) + ":streamGenerateContent?alt=sse"
	return streamSSE(ctx, key, endpoint, headers, body, func(data []byte) (bool, error) {
		var ev struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text             string
						Thought          bool
						ThoughtSignature string
						FunctionCall     *struct {
							Name string
							Args json.RawMessage
						}
					}
				}
				FinishReason string
			}
			PromptFeedback struct{ BlockReason string }
			UsageMetadata  *struct {
				PromptTokenCount, CachedContentTokenCount, CandidatesTokenCount, ThoughtsTokenCount, ToolUsePromptTokenCount int
			}
			Error *struct {
				Code            int
				Status, Message string
			}
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, &UpstreamError{Kind: ErrServer, Message: "无法解析 Gemini 事件"}
		}
		if ev.Error != nil {
			return false, classify(ev.Error.Code, ev.Error.Status, ev.Error.Message)
		}
		if u := ev.UsageMetadata; u != nil {
			// 思考 Token 按输出计费，但不包含在 candidatesTokenCount 里
			on(StreamEvent{Type: EventUsage, Usage: &Usage{
				InputTokens:     max(0, u.PromptTokenCount-u.CachedContentTokenCount) + u.ToolUsePromptTokenCount,
				CacheReadTokens: u.CachedContentTokenCount,
				OutputTokens:    u.CandidatesTokenCount + u.ThoughtsTokenCount,
			}})
		}
		stop := ""
		if ev.PromptFeedback.BlockReason != "" {
			stop = StopContentFilter
		}
		for _, c := range ev.Candidates {
			for _, p := range c.Content.Parts {
				if p.FunctionCall != nil {
					tc.emit(on, p.FunctionCall.Name, string(p.FunctionCall.Args), &ProviderMeta{Provider: "google", ThoughtSignature: p.ThoughtSignature})
				} else if p.Text != "" && !p.Thought {
					on(StreamEvent{Type: EventTextDelta, Text: p.Text})
				}
			}
			switch c.FinishReason {
			case "":
			case "STOP":
				stop = StopEndTurn
			case "MAX_TOKENS":
				stop = StopMaxTokens
			case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL":
				return false, &UpstreamError{Kind: ErrServer, Message: "模型返回了无效的工具参数"}
			default: // SAFETY、RECITATION、PROHIBITED_CONTENT 等
				stop = StopContentFilter
			}
		}
		if stop == "" {
			return false, nil
		}
		return true, tc.finish(on, stop)
	})
}

func geminiContents(msgs []UnifiedMessage) []obj {
	out := []obj{}
	for _, m := range msgs {
		role, parts := "user", []obj{}
		switch m.Role {
		case "assistant":
			role = "model"
			if m.Text != "" {
				parts = append(parts, obj{"text": m.Text})
			}
			for i, c := range m.ToolCalls {
				p := obj{"functionCall": obj{"name": c.Name, "args": c.Arguments}}
				if c.ProviderMeta != nil && c.ProviderMeta.Provider == "google" && c.ProviderMeta.ThoughtSignature != "" {
					p["thoughtSignature"] = c.ProviderMeta.ThoughtSignature
				} else if i == 0 {
					// 并行调用时只有第一个需要签名
					p["thoughtSignature"] = skipSignature
				}
				parts = append(parts, p)
			}
		case "tool":
			for _, r := range m.ToolResults {
				field := "result"
				if r.IsError {
					field = "error"
				}
				parts = append(parts, obj{"functionResponse": obj{"name": r.Name, "response": obj{field: r.Content}}})
			}
		default:
			for _, a := range m.Attachments {
				parts = append(parts, obj{"inlineData": obj{"mimeType": a.MimeType, "data": a.Base64}})
			}
			if m.Text != "" {
				parts = append(parts, obj{"text": m.Text})
			}
		}
		if len(parts) == 0 {
			continue
		}
		if n := len(out); n > 0 && out[n-1]["role"] == role {
			out[n-1]["parts"] = append(out[n-1]["parts"].([]obj), parts...)
			continue
		}
		out = append(out, obj{"role": role, "parts": parts})
	}
	return out
}
