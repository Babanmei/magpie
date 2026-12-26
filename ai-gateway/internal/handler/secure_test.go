package handler

import (
	"context"
	"strings"
	"testing"
)

func TestSecureConversationGateway(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "secure", "secure-key", 1)
	conv := e.newConv(e.user)
	r := e.chat(e.user, conv, claude, text("私密问题"))
	e.want(r.status == 200, "生成失败: %+v", r)

	st, out := e.call(e.user, "GET", "/v1/conversations", nil)
	e.want(st == 200 && len(out["conversations"].([]any)) == 1, "会话列表: %d %v", st, out)
	first := out["conversations"].([]any)[0].(map[string]any)
	e.want(first["title"] == "私密问题", "网关未解密标题: %v", first)

	st, out = e.call(e.user, "GET", "/v1/conversations/"+conv+"/messages", nil)
	e.want(st == 200, "消息读取失败: %d %v", st, out)
	messages := out["messages"].([]any)
	e.want(len(messages) == 2, "应有用户和助手消息: %v", messages)
	var body strings.Builder
	for _, item := range messages {
		body.WriteString(item.(map[string]any)["content_text"].(string))
	}
	e.want(strings.Contains(body.String(), "私密问题") && strings.Contains(body.String(), "Claude 回复"), "网关未解密消息: %s", body.String())

	var title, encrypted string
	if err := e.conn.QueryRow(context.Background(), `select title, title_encrypted from public.conversations where id = $1`, conv).Scan(&title, &encrypted); err != nil {
		t.Fatal(err)
	}
	e.want(title == "" && encrypted != "", "数据库标题仍有明文或缺少密文")
	var content, attachments, calls, results, contentEnc string
	if err := e.conn.QueryRow(context.Background(), `select content_text, attachments::text, tool_calls::text, tool_results::text, content_encrypted
		from public.messages where conversation_id = $1 and role = 'user'`, conv).Scan(&content, &attachments, &calls, &results, &contentEnc); err != nil {
		t.Fatal(err)
	}
	e.want(content == "" && attachments == "[]" && calls == "[]" && results == "[]" && contentEnc != "", "消息明文字段未清空: %q %s %s %s", content, attachments, calls, results)

	st, _ = e.call(e.admin, "GET", "/v1/conversations/"+conv+"/messages", nil)
	e.want(st == 404, "管理员不应读取成员私密消息: %d", st)

	st, out = e.call(e.user, "PATCH", "/v1/conversations/"+conv, obj{"title": "新标题", "system_prompt": "私密系统提示"})
	e.want(st == 200 && out["title"] == "新标题" && out["system_prompt"] == "私密系统提示", "加密会话更新失败: %d %v", st, out)

	st, _ = e.call(e.user, "DELETE", "/v1/conversations/"+conv, nil)
	e.want(st == 204, "删除加密会话失败: %d", st)
	e.want(e.scalar(`select count(*) from public.conversations where id = $1`, conv) == 0, "会话未删除")
	e.want(e.scalar(`select count(*) from public.messages where conversation_id = $1`, conv) == 0, "消息未随会话删除")
	e.want(e.scalar(`select count(*) from public.usage_logs where conversation_id is null and message_id is null`) == 1, "删除会话应保留用量账单")
}
