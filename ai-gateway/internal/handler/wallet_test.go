package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

func TestAPIWalletErrors(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "api-wallet", "api-wallet-key", 1)
	_, secret := e.newKey(e.user, nil)
	e.exec(`update public.profiles set balance_cny_fen = 100 where id = $1`, e.user)
	st, out, _ := e.oa(secret, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi")})
	e.want(st == 402 && errCode(out) == "insufficient_balance", "API 余额不足映射错误: %d %v", st, out)
	e.exec(`update public.profiles set balance_cny_fen = 1000000000 where id = $1`, e.user)
	e.exec(`update public.model_pricing set pricing_configured = false, input_cny_fen_per_1m = null, output_cny_fen_per_1m = null,
		cache_read_cny_fen_per_1m = null, cache_write_cny_fen_per_1m = null where model = $1`, claude)
	st, out, _ = e.oa(secret, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi")})
	e.want(st == 400 && errCode(out) == "price_required", "API 未配置价格映射错误: %d %v", st, out)
}

func TestFinishChatRejectsOverdraft(t *testing.T) {
	e := setup(t)
	keyID := e.addKey("anthropic", "billing", "billing-key", 1)
	conv := e.newConv(e.user)
	model, err := e.srv.store.Model(context.Background(), claude)
	if err != nil {
		t.Fatal(err)
	}
	requestID := uuid.NewString()
	begin, err := e.srv.store.BeginChat(context.Background(), db.BeginParams{
		RequestID: requestID, UserID: e.user, ConversationID: conv, Model: model, Text: "预占通过",
		MaxHistory: 20, MaxConcurrent: 3, TTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 模拟结算前发生其他扣款，实际成本超过当前可用余额。
	e.exec(`update public.profiles set balance_cny_fen = 0 where id = $1`, e.user)
	_, err = e.srv.store.FinishChat(context.Background(), db.FinishParams{
		RequestID: requestID, UserID: e.user, ConversationID: conv, UserMessageID: begin.MessageID,
		Model: model, Key: llm.ProviderKey{ID: keyID, Label: "billing"}, Status: "completed", Text: "回复",
		Usage: llm.Usage{InputTokens: 100, OutputTokens: 50},
	})
	if !errors.Is(err, db.ErrInsufficientBalance) {
		t.Fatalf("应返回余额不足错误， Got %v", err)
	}
	if got := e.scalar(`select balance_cny_fen from public.profiles where id = $1`, e.user); got != 0 {
		t.Fatalf("余额出现负数或被错误扣款: %d", got)
	}
	if got := e.scalar(`select count(*) from public.usage_logs where request_id = $1`, requestID); got != 0 {
		t.Fatalf("余额不足不应生成用量流水: %d", got)
	}
	var status string
	if err := e.conn.QueryRow(context.Background(), `select status from public.chat_requests where id = $1`, requestID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "interrupted" {
		t.Fatalf("结算失败后的请求状态应为 interrupted， Got %s", status)
	}
}

func TestWalletRejectsInvalidReferences(t *testing.T) {
	e := setup(t)
	e.srv.cfg.OwnerEmail = "admin@x.com"
	st, out := e.call(e.admin, "GET", "/v1/admin/contributions?owner_id=not-a-uuid", nil)
	e.want(st == 400 && out["code"] == "invalid_request", "无效贡献者 UUID 应返回 400: %d %v", st, out)
	st, out = e.call(e.admin, "POST", "/v1/admin/payments", obj{"user_id": uuid.NewString(), "amount_cny_fen": 100})
	e.want(st == 400 && out["code"] == "invalid_request", "不存在的 mock 充值成员应返回 400: %d %v", st, out)
}

func TestWalletContributorsAndOwner(t *testing.T) {
	e := setup(t)
	e.srv.cfg.OwnerEmail = "admin@x.com"
	st, out := e.call(e.admin, "GET", "/v1/me", nil)
	e.want(st == 200 && out["is_owner"] == true, "总管理员身份未由网关返回: %d %v", st, out)
	st, out = e.call(e.admin, "POST", "/v1/admin/keys", obj{
		"provider": "anthropic", "label": "contributor", "api_key": "contributor-secret", "base_url": e.upstream.URL,
		"priority": 1, "owner_id": e.user, "allowed_models": []string{claude}, "monthly_token_limit": 10_000_000, "revenue_share_bp": 5000,
	})
	e.want(st == 201, "创建贡献者 Key: %d %v", st, out)
	conv := e.newConv(e.user)
	before := e.scalar(`select balance_cny_fen from public.profiles where id = $1`, e.user)
	r := e.chat(e.user, conv, claude, text("贡献测试"))
	e.want(r.status == 200 && r.last["stop_reason"] == "end_turn", "贡献 Key 调用: %+v", r)
	after := e.scalar(`select balance_cny_fen from public.profiles where id = $1`, e.user)
	e.want(before-after == 200, "实际 RMB 扣款应为测试价格对应的 200 分， Got %d", before-after)
	e.want(e.scalar(`select charge_cny_fen from public.usage_logs where provider_key_label = 'contributor'`) == 200, "usage CNY 字段未写入")
	e.want(e.scalar(`select revenue_share_cny_fen from public.usage_logs where provider_key_label = 'contributor'`) == 100, "分成快照错误")

	st, out = e.call(e.user, "GET", "/v1/me/wallet", nil)
	e.want(st == 200 && out["wallet"].(map[string]any)["available_cny_fen"] == float64(after), "钱包可用余额错误: %v", out)
	st, out = e.call(e.user, "GET", "/v1/me/contributions", nil)
	e.want(st == 200 && len(out["keys"].([]any)) == 1 && len(out["users"].([]any)) == 1, "本人贡献查询错误: %v", out)
	st, out = e.call(e.admin, "GET", "/v1/admin/contributions", nil)
	e.want(st == 200 && len(out["keys"].([]any)) == 1, "管理员贡献查询错误: %v", out)

	// 预占时余额不足：不调用上游，也不产生负余额。
	e.exec(`update public.profiles set balance_cny_fen = 100 where id = $1`, e.user)
	st, out = e.call(e.user, "POST", "/v1/chat/stream", obj{"conversation_id": conv, "model": claude, "text": "不能透支"})
	e.want(st == 402 && out["code"] == "insufficient_balance", "余额不足应拒绝: %d %v", st, out)
	e.want(e.scalar(`select balance_cny_fen from public.profiles where id = $1`, e.user) == 100, "拒绝后余额被修改")

	// 只有 OWNER_EMAIL 指定的总管理员可以 mock 充值，完成操作幂等。
	st, out = e.call(e.user, "POST", "/v1/admin/payments", obj{"user_id": e.user, "amount_cny_fen": 1000})
	e.want(st == 403, "普通成员不得 mock 充值: %d", st)
	e.exec(`update public.profiles set balance_cny_fen = 1000 where id = $1`, e.user)
	st, out = e.call(e.admin, "POST", "/v1/admin/payments", obj{"user_id": e.user, "amount_cny_fen": 1000})
	e.want(st == 201, "创建 mock 订单: %d %v", st, out)
	orderID := out["id"].(string)
	st, out = e.call(e.admin, "POST", "/v1/admin/payments/"+orderID+"/complete", nil)
	e.want(st == 200 && out["status"] == "paid", "完成 mock 订单: %d %v", st, out)
	e.want(e.scalar(`select balance_cny_fen from public.profiles where id = $1`, e.user) == 2000, "mock 充值未入账")
	st, _ = e.call(e.admin, "POST", "/v1/admin/payments/"+orderID+"/complete", nil)
	e.want(st == 200, "重复完成应幂等")
	e.want(e.scalar(`select balance_cny_fen from public.profiles where id = $1`, e.user) == 2000, "重复完成重复入账")

	// 当前月不能提前结算；将测试分成移到已结束月份后可由总管理员记录paid。
	st, out = e.call(e.admin, "POST", "/v1/admin/revenue/settle", obj{"owner_id": e.user, "billing_month": time.Now().UTC().Format("2006-01")})
	e.want(st == 400 && out["code"] == "month_not_closed", "不能提前结算当前月: %d %v", st, out)
	e.exec(`update public.revenue_shares set billing_month = '2020-01'`)
	st, out = e.call(e.admin, "POST", "/v1/admin/revenue/settle", obj{"owner_id": e.user, "billing_month": "2020-01"})
	e.want(st == 200, "已结束月份结算失败: %d %v", st, out)
	e.want(e.scalar(`select count(*) from public.revenue_shares where status = 'paid'`) == 1, "分成未标记为 paid")
}
