package db

import (
	"encoding/json"
	"testing"

	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

func TestRepairAndFit(t *testing.T) {
	call := llm.ToolCall{ID: "c", Name: "n", Arguments: json.RawMessage("{}")}
	in := []llm.UnifiedMessage{
		{Role: "tool", ToolResults: []llm.ToolResult{{ToolCallID: "old"}}}, // 被截断的半截工具回合
		{Role: "assistant", Text: "旧"},
		{Role: "user", Text: "一"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{call}}, // 未执行就继续提问
		{Role: "user", Text: "二"},
		{Role: "assistant"}, // 空消息
		{Role: "user", Text: "三"},
	}
	out := Repair(in)
	roles := ""
	for _, m := range out {
		roles += m.Role[:1]
	}
	if roles != "uatuu" || !out[2].ToolResults[0].IsError || out[2].ToolResults[0].ToolCallID != "c" {
		t.Fatalf("roles=%s %+v", roles, out)
	}
	if fit := FitContext(out, "", 6); len(fit) != 1 || fit[0].Text != "三" {
		t.Fatalf("应只保留最后一轮: %+v", fit)
	}
	if fit := FitContext(out, "", 1); len(fit) != 1 {
		t.Fatal("当前轮必须保留")
	}
}

func TestMoneyRounding(t *testing.T) {
	price := func(v int64) *int64 { return &v }
	m := Model{InputPrice: price(3_000_000), OutputPrice: price(15_000_000), CacheReadPrice: price(300_000), Multiplier: 1.15}
	if c := m.Cost(llm.Usage{InputTokens: 1, CacheReadTokens: 1}); c != 4 { // 3.3 向上取整
		t.Fatal(c)
	}
	if c := m.Charge(100); c != 115 {
		t.Fatal(c)
	}
}
