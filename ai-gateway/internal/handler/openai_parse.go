package handler

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
	"github.com/Babanmei/magpie/ai-gateway/internal/storage"
)

// 两个 OpenAI 兼容接口共用的请求解析。

func addSystem(q *llm.ChatRequest, text string) {
	q.SystemPrompt = strings.TrimSpace(q.SystemPrompt + "\n\n" + text)
}

func parseFormat(typ string, js *jsonSchema) (*llm.ResponseFormat, error) {
	switch typ {
	case "", "text":
		return nil, nil
	case "json_object":
		return &llm.ResponseFormat{}, nil
	case "json_schema":
		if js == nil || js.Schema == nil {
			return nil, errors.New("json_schema 缺少 schema")
		}
		if js.Name == "" {
			js.Name = "response"
		}
		return &llm.ResponseFormat{Name: js.Name, Schema: js.Schema, Strict: js.Strict}, nil
	}
	return nil, fmt.Errorf("不支持的输出格式 %q", typ)
}

// parseToolChoice 兼容两种指定工具的写法：{"function":{"name"}} 与 {"name"}。
func parseToolChoice(raw json.RawMessage, q *llm.ChatRequest) error {
	if len(raw) == 0 || string(raw) == "null" || len(q.Tools) == 0 {
		return nil
	}
	if json.Unmarshal(raw, &q.ToolChoice) == nil {
		if q.ToolChoice == "auto" || q.ToolChoice == "none" || q.ToolChoice == "required" {
			return nil
		}
		return fmt.Errorf("不支持的 tool_choice %q", q.ToolChoice)
	}
	var o struct {
		Name     string
		Function struct{ Name string }
	}
	if json.Unmarshal(raw, &o) == nil {
		if q.ToolName = o.Name + o.Function.Name; q.ToolName != "" {
			for _, t := range q.Tools {
				if t.Name == q.ToolName {
					return nil
				}
			}
			return fmt.Errorf("tool_choice 指定的工具 %q 未声明", q.ToolName)
		}
	}
	return errors.New("不支持的 tool_choice")
}

// parseContent 解析字符串或内容块数组，同时接受 Chat Completions 与 Responses 的块类型。
func parseContent(raw json.RawMessage) (string, []llm.Attachment, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil, nil
	}
	var parts []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Refusal  string          `json:"refusal"`
		ImageURL json.RawMessage `json:"image_url"`
		Filename string          `json:"filename"`
		FileData string          `json:"file_data"`
		File     struct {
			Filename string `json:"filename"`
			FileData string `json:"file_data"`
		} `json:"file"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return "", nil, errors.New("content 必须是字符串或内容块数组")
	}
	var texts []string
	var files []llm.Attachment
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "output_text":
			texts = append(texts, p.Text)
		case "refusal":
			texts = append(texts, p.Refusal)
		case "image_url", "input_image":
			var u string
			if json.Unmarshal(p.ImageURL, &u) != nil {
				var o struct{ URL string }
				json.Unmarshal(p.ImageURL, &o)
				u = o.URL
			}
			f, err := parseDataURL(u, "image")
			if err != nil {
				return "", nil, err
			}
			files = append(files, f)
		case "file", "input_file":
			f, err := parseDataURL(p.FileData+p.File.FileData, "pdf")
			if err != nil {
				return "", nil, err
			}
			if n := p.Filename + p.File.Filename; n != "" {
				f.Name = n
			}
			files = append(files, f)
		default:
			return "", nil, fmt.Errorf("不支持的内容类型 %q", p.Type)
		}
	}
	return strings.Join(texts, "\n"), files, nil
}

// parseDataURL 只接受内嵌数据。不代为下载远程地址：那会让网关成为访问内网的跳板。
func parseDataURL(u, kind string) (a llm.Attachment, err error) {
	rest, ok := strings.CutPrefix(u, "data:")
	head, data, ok2 := strings.Cut(rest, ",")
	mime, ok3 := strings.CutSuffix(head, ";base64")
	if !ok || !ok2 || !ok3 {
		return a, errors.New("图片和文件只支持 base64 data URL，不支持远程链接或 file_id")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return a, errors.New("附件的 base64 数据无效")
	}
	mime = http.DetectContentType(raw) // 以真实内容为准
	if storage.Kinds[mime] != kind {
		return a, storage.ErrWrongType
	}
	return llm.Attachment{MimeType: mime, Kind: kind, Name: "file." + mime[strings.LastIndex(mime, "/")+1:], Base64: data}, nil
}

var callIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// safeCallID 把其他来源的调用 ID 映射为三家厂商都接受的格式。
func safeCallID(id string) string {
	if callIDRe.MatchString(id) {
		return id
	}
	h := sha256.Sum256([]byte(id))
	return "call_" + hex.EncodeToString(h[:12])
}

// normalize 把调用方提供的历史整理成对三家厂商都合法的形式，并校验模型能力。
func normalize(q *llm.ChatRequest, m db.Model, sig func(string) *llm.ProviderMeta) error {
	if len(q.Tools) > 0 && !m.SupportsTools {
		return fmt.Errorf("模型 %s 不支持工具调用", m.Model)
	}
	var out []llm.UnifiedMessage
	pending := map[string]string{} // 等待结果的调用 ID -> 工具名
	total := 0
	for _, msg := range q.Messages {
		if msg.Role != "tool" && len(pending) > 0 {
			return errors.New("每个工具调用都必须紧跟对应的工具结果")
		}
		for _, a := range msg.Attachments {
			if !supports(m, a.Kind) {
				return fmt.Errorf("模型 %s 不支持%s输入", m.Model, kindName(a.Kind))
			}
			if total += len(a.Base64); total > maxAttachmentPayload {
				return errors.New("图片与文件总大小超过 20MB")
			}
		}
		for i := range msg.ToolCalls {
			t := &msg.ToolCalls[i]
			if t.ProviderMeta = sig(t.ID); strings.TrimSpace(string(t.Arguments)) == "" {
				t.Arguments = json.RawMessage("{}")
			}
			var o map[string]any
			if json.Unmarshal(t.Arguments, &o) != nil || o == nil {
				return fmt.Errorf("工具调用 %s 的 arguments 不是 JSON 对象", t.ID)
			}
			t.ID = safeCallID(t.ID)
			pending[t.ID] = t.Name
		}
		for i := range msg.ToolResults {
			r := &msg.ToolResults[i]
			r.ToolCallID = safeCallID(r.ToolCallID)
			name, ok := pending[r.ToolCallID]
			if !ok {
				return fmt.Errorf("工具结果 %s 没有对应的调用", r.ToolCallID)
			}
			r.Name = name
			delete(pending, r.ToolCallID)
		}
		if msg.Text == "" && len(msg.Attachments)+len(msg.ToolCalls)+len(msg.ToolResults) == 0 {
			continue
		}
		// 并行调用的多条结果合并为一条
		if n := len(out); msg.Role == "tool" && n > 0 && out[n-1].Role == "tool" {
			out[n-1].ToolResults = append(out[n-1].ToolResults, msg.ToolResults...)
			continue
		}
		out = append(out, msg)
	}
	if len(pending) > 0 {
		return errors.New("缺少工具调用的结果")
	}
	if len(q.Tools) == 0 {
		for i := range out {
			flattenTools(&out[i])
		}
	}
	if len(out) == 0 { // 有的客户端只发 system，而 Claude / Gemini 要求至少一条用户消息
		if q.SystemPrompt == "" {
			return errors.New("消息内容为空")
		}
		out, q.SystemPrompt = []llm.UnifiedMessage{{Role: "user", Text: q.SystemPrompt}}, ""
	}
	q.Messages = out
	return nil
}
