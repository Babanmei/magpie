package handler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

func TestSelfServiceContributionKeyRoutes(t *testing.T) {
	e := setup(t)
	st, out := e.call(e.user, "POST", "/v1/me/contributions", obj{
		"provider": "anthropic", "label": "self-route", "api_key": "self-route-secret", "base_url": e.upstream.URL,
		"allowed_models": []string{claude}, "monthly_token_limit": 1_000_000,
	})
	e.want(st == 201, "自助创建可路由 Key: %d %v", st, out)
	keyID := out["id"].(string)
	conv := e.newConv(e.user)
	r := e.chat(e.user, conv, claude, text("自助贡献路由"))
	e.want(r.status == 200 && r.last["stop_reason"] == "end_turn", "自助 Key 未进入 Key 池: %+v", r)
	e.want(e.scalar(`select count(*) from public.usage_logs where provider_key_id = $1`, keyID) == 1, "自助 Key 用量未记账")
}

func TestSelfServiceContributions(t *testing.T) {
	e := setup(t)
	other := e.newUser("other@x.com")
	e.exec(`update public.profiles set is_active = true where id = $1`, other)
	create := func(user, provider, label, secret, model string) (int, obj) {
		return e.call(user, "POST", "/v1/me/contributions", obj{
			"provider": provider, "label": label, "api_key": secret, "base_url": e.upstream.URL,
			"allowed_models": []string{model}, "monthly_token_limit": 1_000_000,
			// 这些字段不是自助接口的权限；服务端必须忽略并保持安全默认值。
			"owner_id": e.admin, "revenue_share_bp": 10000, "priority": -100, "weight": 1000, "rpm_limit": 1,
		})
	}

	st, out := create(e.user, "anthropic", "self-key", "self-secret-1234", claude)
	e.want(st == 201, "成员自助创建贡献 Key: %d %v", st, out)
	keyID := out["id"].(string)
	e.want(out["owner_id"] == e.user && out["revenue_share_bp"] == float64(0), "创建时接受了越权字段: %v", out)
	e.want(out["key_hint"] == "1234" && out["monthly_token_limit"] == float64(1_000_000), "创建响应字段错误: %v", out)
	raw, _ := json.Marshal(out)
	e.want(!strings.Contains(string(raw), "self-secret-1234") && !strings.Contains(string(raw), "encrypted"), "创建响应泄露密钥: %s", raw)
	e.want(e.scalar(`select count(*) from public.profiles where id = $1 and role = 'contributor'`, e.user) == 1, "创建后未成为限定贡献者")
	e.want(e.scalar(`select count(*) from public.provider_keys where id = $1 and owner_id = $2 and revenue_share_bp = 0 and priority = 10 and weight = 1 and rpm_limit is null and proxy_url is null`, keyID, e.user) == 1, "贡献 Key 的归属或默认字段被越权修改")
	var encrypted string
	if err := e.conn.QueryRow(context.Background(), `select api_key_encrypted from public.provider_keys where id = $1`, keyID).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	e.want(!strings.Contains(encrypted, "self-secret-1234"), "上游 Key 未加密")

	for _, path := range []string{"/v1/admin/users", "/v1/admin/keys", "/v1/admin/settings", "/v1/admin/audit-logs", "/v1/admin/contributions"} {
		st, _ = e.call(e.user, "GET", path, nil)
		e.want(st == 403, "限定贡献者访问 %s 应返回 403: %d", path, st)
	}
	legacy := e.newUser("legacy@x.com")
	e.exec(`update public.profiles set is_active = true, role = 'admin' where id = $1`, legacy)
	st, _ = e.call(legacy, "GET", "/v1/admin/users", nil)
	e.want(st == 403, "非超级管理员的 legacy admin 角色不应获得全站权限: %d", st)
	_, legacyMe := e.call(legacy, "GET", "/v1/me", nil)
	e.want(legacyMe["role"] == "member" && legacyMe["is_owner"] == false, "legacy admin 标签被当作有效权限: %v", legacyMe)

	st, otherOut := create(other, "openai", "other-key", "other-secret-abcd", "gpt-4.1")
	e.want(st == 201, "另一成员创建 Key: %d %v", st, otherOut)
	otherID := otherOut["id"].(string)
	st, _ = e.call(e.user, "PATCH", "/v1/me/contributions/"+otherID, obj{"label": "stolen"})
	e.want(st == 404, "越权编辑他人 Key 应返回 404: %d", st)
	st, _ = e.call(e.user, "DELETE", "/v1/me/contributions/"+otherID, nil)
	e.want(st == 404, "越权删除他人 Key 应返回 404: %d", st)
	e.want(e.scalar(`select count(*) from public.provider_keys where id = $1 and owner_id = $2`, otherID, other) == 1, "他人 Key 被越权删除")

	st, out = e.call(e.user, "PATCH", "/v1/me/contributions/"+keyID, obj{
		"label": "self-renamed", "api_key": "new-self-secret-abcd", "monthly_token_limit": 2_000_000,
		"allowed_models": []string{claude}, "owner_id": e.admin, "revenue_share_bp": 10000,
	})
	e.want(st == 200 && out["label"] == "self-renamed" && out["key_hint"] == "abcd", "本人编辑失败: %d %v", st, out)
	e.want(out["monthly_token_limit"] == float64(2_000_000) && out["owner_id"] == e.user && out["revenue_share_bp"] == float64(0), "编辑接受了越权字段: %v", out)
	st, _ = e.call(e.user, "PATCH", "/v1/me/contributions/"+keyID, obj{"allowed_models": []string{"gpt-4.1"}})
	e.want(st == 400, "厂商不匹配的模型应拒绝: %d", st)
	st, _ = e.call(e.user, "PATCH", "/v1/me/contributions/"+keyID, obj{"allowed_models": []string{}})
	e.want(st == 400, "空模型列表应拒绝: %d", st)

	// 显式恢复会清除自动冷却；只有本人 Key 能执行。
	e.exec(`update public.provider_keys set status = 'disabled', cooldown_until = now() + interval '1 hour', last_error = 'rate_limit (HTTP 429)' where id = $1`, keyID)
	st, out = e.call(e.user, "PATCH", "/v1/me/contributions/"+keyID, obj{"status": "active"})
	e.want(st == 200 && out["status"] == "active", "本人恢复 Key 失败: %d %v", st, out)
	e.want(e.scalar(`select count(*) from public.provider_keys where id = $1 and status = 'active' and cooldown_until is null and last_error is null`, keyID) == 1, "恢复未清除冷却或错误")

	// 只聚合本人 Key 的使用者，不泄露其他贡献者的成员和费用。
	e.exec(`insert into public.usage_logs (request_id, user_id, user_email, provider, model, provider_key_id, charged_tokens, charge_cny_fen, revenue_share_cny_fen)
		values ($1,$2,'user@x.com','anthropic',$3,$4,150,200,100)`, uuid.NewString(), e.user, claude, keyID)
	e.exec(`insert into public.usage_logs (request_id, user_id, user_email, provider, model, provider_key_id, charged_tokens, charge_cny_fen, revenue_share_cny_fen)
		values ($1,$2,'admin@x.com','openai',$3,$4,300,400,200)`, uuid.NewString(), e.admin, "gpt-4.1", otherID)
	e.exec(`insert into public.usage_logs (request_id, user_id, user_email, provider, model, provider_key_id, charged_tokens, charge_cny_fen, revenue_share_cny_fen, billing_month)
		values ($1,$2,'user@x.com','anthropic',$3,$4,50,75,25,'2020-01')`, uuid.NewString(), e.user, claude, keyID)
	st, out = e.call(e.user, "GET", "/v1/me/contributions?owner_id="+e.admin, nil)
	e.want(st == 200, "本人贡献汇总失败: %d %v", st, out)
	keys := out["keys"].([]any)
	users := out["users"].([]any)
	totalUsers := out["total_users"].([]any)
	e.want(len(keys) == 1 && keys[0].(obj)["id"] == keyID && len(users) == 1 && len(totalUsers) == 1, "贡献汇总发生跨用户泄露: %v", out)
	e.want(users[0].(obj)["email"] == "user@x.com" && users[0].(obj)["charged_tokens"] == float64(150) && users[0].(obj)["charge_cny_fen"] == float64(200), "每用户本月 Token/费用聚合错误: %v", users[0])
	e.want(totalUsers[0].(obj)["email"] == "user@x.com" && totalUsers[0].(obj)["total_charged_tokens"] == float64(200) && totalUsers[0].(obj)["total_charge_cny_fen"] == float64(275), "每用户累计 Token/费用聚合错误: %v", totalUsers[0])
	st, out = e.call(e.admin, "GET", "/v1/admin/contributions", nil)
	e.want(st == 200 && len(out["keys"].([]any)) == 2, "管理员仍应能查看全部贡献: %d %v", st, out)

	// 删除最后一把本人 Key 后恢复 member；admin 不会被降级。
	st, _ = e.call(e.user, "DELETE", "/v1/me/contributions/"+keyID, nil)
	e.want(st == 204, "本人删除 Key 失败: %d", st)
	e.want(e.scalar(`select count(*) from public.profiles where id = $1 and role = 'member'`, e.user) == 1, "删除最后一个 Key 后角色未恢复")
	st, out = e.call(e.admin, "POST", "/v1/me/contributions", obj{
		"provider": "anthropic", "label": "admin-self", "api_key": "admin-self-secret", "base_url": e.upstream.URL,
		"allowed_models": []string{claude}, "monthly_token_limit": 1_000_000,
	})
	e.want(st == 201, "管理员自助创建 Key: %d %v", st, out)
	adminKeyID := out["id"].(string)
	e.want(e.scalar(`select count(*) from public.profiles where id = $1 and role = 'admin'`, e.admin) == 1, "贡献操作降低了 admin 角色")
	st, _ = e.call(e.admin, "DELETE", "/v1/me/contributions/"+adminKeyID, nil)
	e.want(st == 204 && e.scalar(`select count(*) from public.profiles where id = $1 and role = 'admin'`, e.admin) == 1, "删除 admin 的最后一个 Key 降级了角色")
}
