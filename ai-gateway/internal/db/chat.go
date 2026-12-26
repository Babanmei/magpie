package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

// 开始一次生成时可能被拒绝的原因。
var (
	ErrInactive                 = errors.New("账号未开通")
	ErrQuotaExceeded            = errors.New("本月额度已用完")
	ErrTooManyRequests          = errors.New("同时进行的对话过多")
	ErrConversationBusy         = errors.New("该会话正在生成中")
	ErrDuplicateRequest         = errors.New("重复的 request_id")
	ErrToolMismatch             = errors.New("tool_results 与待处理的工具调用不一致")
	ErrTooManyToolRounds        = errors.New("连续工具调用轮数过多")
	ErrKeyQuotaExceeded         = errors.New("该 API Key 的本月额度已用完")
	ErrPricingRequired          = errors.New("模型尚未配置完整的 CNY 价格")
	ErrInsufficientBalance      = errors.New("余额不足，请先充值")
	ErrProviderKeyQuotaExceeded = errors.New("贡献 Key 的本月 Token 额度已用完")
)

const maxToolRounds = 25

type BeginParams struct {
	RequestID, UserID, ConversationID string
	Model                             Model
	Text                              string
	Attachments                       []llm.Attachment
	ToolResults                       []llm.ToolResult
	MaxHistory, MaxConcurrent         int
	TTL                               time.Duration
}

type BeginResult struct {
	MessageID      string // 本次写入的 user / tool 消息
	SystemPrompt   string
	History        []llm.UnifiedMessage // 已含本次消息，且首条一定是 user
	EstimatedInput int
}

// BeginChat 在一个事务内完成：配额检查与预占、归属校验、会话加锁、写入消息、读取历史。
func (s *Store) BeginChat(ctx context.Context, p BeginParams) (res BeginResult, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := p.Model.ValidatePricing(); err != nil {
			return err
		}
		available, running, err := admit(ctx, tx, p.UserID, false)
		if err != nil {
			return err
		}

		var title string
		var titleEncrypted, system, systemEncrypted *string
		err = tx.QueryRow(ctx, `select title, title_encrypted, system_prompt, system_prompt_encrypted
			from public.conversations where id = $1 and user_id = $2 for update`, p.ConversationID, p.UserID).
			Scan(&title, &titleEncrypted, &system, &systemEncrypted)
		if err != nil {
			return mapErr(err)
		}
		res.SystemPrompt, err = s.decryptText(systemEncrypted, textValue(system), conversationAAD(p.ConversationID, "system_prompt"))
		if err != nil {
			return err
		}
		titleText, err := s.decryptText(titleEncrypted, title, conversationAAD(p.ConversationID, "title"))
		if err != nil {
			return err
		}

		// 先查重复与互斥，再查配额：重发同一请求应得到准确的原因
		var dup, busy bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from public.chat_requests where id = $1),
			exists(select 1 from public.chat_requests where conversation_id = $2 and status = 'running')`,
			p.RequestID, p.ConversationID).Scan(&dup, &busy); err != nil {
			return err
		}
		switch {
		case dup:
			return ErrDuplicateRequest
		case busy:
			return ErrConversationBusy
		case running >= p.MaxConcurrent:
			return ErrTooManyRequests
		case available <= 0:
			return ErrQuotaExceeded
		}

		role := "user"
		if len(p.ToolResults) > 0 {
			role = "tool"
			if err := s.checkToolResults(ctx, tx, p); err != nil {
				return err
			}
		}
		messageID := uuid.NewString()
		contentEnc, attachmentsEnc, callsEnc, resultsEnc, err := s.EncryptMessageFields(messageID, p.Text, p.Attachments, nil, p.ToolResults)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into public.messages
			(id, conversation_id, user_id, request_id, role, content_text, attachments, tool_results,
			 content_encrypted, attachments_encrypted, tool_calls_encrypted, tool_results_encrypted)
			values ($1,$2,$3,$4,$5,'','[]'::jsonb,'[]'::jsonb,$6,$7,$8,$9)`,
			messageID, p.ConversationID, p.UserID, p.RequestID, role, nullableEncrypted(contentEnc), nullableEncrypted(attachmentsEnc),
			nullableEncrypted(callsEnc), nullableEncrypted(resultsEnc)); err != nil {
			return err
		}
		res.MessageID = messageID
		if role == "user" && titleText == "新对话" {
			titleText = makeTitle(p)
		}
		titleEncryptedValue, err := s.encryptText(titleText, conversationAAD(p.ConversationID, "title"))
		if err != nil {
			return err
		}
		systemEncryptedValue, err := s.encryptText(res.SystemPrompt, conversationAAD(p.ConversationID, "system_prompt"))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update public.conversations set model = $2, title = '', title_encrypted = $3,
			system_prompt = null, system_prompt_encrypted = $4 where id = $1`, p.ConversationID, p.Model.Model,
			titleEncryptedValue, nullableEncrypted(systemEncryptedValue)); err != nil {
			return err
		}

		hist, err := s.loadHistory(ctx, tx, p.ConversationID, p.MaxHistory)
		if err != nil {
			return err
		}
		res.History = FitContext(hist, res.SystemPrompt, p.Model.ContextWindow-p.Model.MaxOutputTokens)
		res.EstimatedInput = EstimateInput(res.History, res.SystemPrompt)
		// 预占不超过剩余额度：额度快用完时仍可发最后一条，超支最多为一次请求
		reserve := min(available, max(1, p.Model.Charge(int64(res.EstimatedInput+p.Model.MaxOutputTokens))))
		wallet := p.Model.Cost(llm.Usage{InputTokens: res.EstimatedInput, OutputTokens: p.Model.MaxOutputTokens})
		if err := checkWalletReserve(ctx, tx, p.UserID, wallet); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into public.chat_requests
			(id, user_id, conversation_id, model, reserved_tokens, reserved_cny_fen, expires_at)
			values ($1,$2,$3,$4,$5,$6, now() + $7)`, p.RequestID, p.UserID, p.ConversationID, p.Model.Model, reserve, wallet, p.TTL)
		if mapErr(err) == ErrConflict {
			return ErrDuplicateRequest
		}
		return err
	})
	return res, err
}

// checkWalletReserve 在 profile 行已锁定时检查可用余额；balance 不包含进行中的预占。
func checkWalletReserve(ctx context.Context, tx pgx.Tx, userID string, amount int64) error {
	if amount <= 0 {
		return nil
	}
	var balance, reserved int64
	if err := tx.QueryRow(ctx, `select balance_cny_fen from public.profiles where id = $1`, userID).Scan(&balance); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `select coalesce(sum(reserved_cny_fen),0)::bigint from public.chat_requests
		where user_id = $1 and status = 'running' and expires_at > now()`, userID).Scan(&reserved); err != nil {
		return err
	}
	if balance-reserved < amount {
		return ErrInsufficientBalance
	}
	return nil
}

// admit 锁住 profile 行，使同一用户的并发请求串行通过配额检查。
// 返回剩余额度，以及同类（对话 / API）正在运行的请求数；两类分开计数，脚本不会占满对话的并发。
func admit(ctx context.Context, tx pgx.Tx, userID string, api bool) (available int64, running int, err error) {
	var active bool
	err = tx.QueryRow(ctx, `select is_active, monthly_token_limit -
		case when billing_month = public.current_billing_month() then tokens_used_month else 0 end
		from public.profiles where id = $1 for update`, userID).Scan(&active, &available)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !active) {
		return 0, 0, ErrInactive
	}
	if err != nil {
		return 0, 0, err
	}
	if _, err = tx.Exec(ctx, `update public.chat_requests set status = 'interrupted', finished_at = now()
		where user_id = $1 and status = 'running' and expires_at < now()`, userID); err != nil {
		return 0, 0, err
	}
	var reserved int64
	err = tx.QueryRow(ctx, `select count(*) filter (where (conversation_id is null) = $2), coalesce(sum(reserved_tokens),0)::bigint
		from public.chat_requests where user_id = $1 and status = 'running'`, userID, api).Scan(&running, &reserved)
	return available - reserved, running, err
}

type BeginAPIParams struct {
	RequestID, UserID string
	Key               APIKey
	Model             Model
	EstimatedInput    int
	MaxTokens         int
	MaxConcurrent     int
	TTL               time.Duration
}

// BeginAPI 为 OpenAI 兼容接口预占额度。对话内容不落库，只登记请求本身。
func (s *Store) BeginAPI(ctx context.Context, p BeginAPIParams) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := p.Model.ValidatePricing(); err != nil {
			return err
		}
		available, running, err := admit(ctx, tx, p.UserID, true)
		if err != nil {
			return err
		}
		if running >= p.MaxConcurrent {
			return ErrTooManyRequests
		}
		if available <= 0 {
			return ErrQuotaExceeded
		}
		if p.Key.MonthlyLimit != nil {
			var used int64
			if err := tx.QueryRow(ctx, `select (select coalesce(sum(charged_tokens),0) from public.usage_logs
				where api_key_id = $1 and billing_month = public.current_billing_month())::bigint
				+ (select coalesce(sum(reserved_tokens),0) from public.chat_requests where api_key_id = $1 and status = 'running')::bigint`,
				p.Key.ID).Scan(&used); err != nil {
				return err
			}
			if available = min(available, *p.Key.MonthlyLimit-used); available <= 0 {
				return ErrKeyQuotaExceeded
			}
		}
		reserve := min(available, max(1, p.Model.Charge(int64(p.EstimatedInput+p.MaxTokens))))
		wallet := p.Model.Cost(llm.Usage{InputTokens: p.EstimatedInput, OutputTokens: p.MaxTokens})
		if err := checkWalletReserve(ctx, tx, p.UserID, wallet); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into public.chat_requests (id, user_id, api_key_id, model, reserved_tokens, reserved_cny_fen, expires_at)
			values ($1,$2,$3,$4,$5,$6, now() + $7)`, p.RequestID, p.UserID, p.Key.ID, p.Model.Model, reserve, wallet, p.TTL)
		return err
	})
}

// checkToolResults 要求结果与最后一条 assistant 消息里的调用一一对应，防止伪造工具历史。
func (s *Store) checkToolResults(ctx context.Context, tx pgx.Tx, p BeginParams) error {
	var id string
	var encrypted *string
	var legacy []byte
	err := tx.QueryRow(ctx, `select m.id::text, m.tool_calls_encrypted, m.tool_calls from (
		select id, role, tool_calls, tool_calls_encrypted from public.messages
		where conversation_id = $1 order by seq desc limit 1) m where role = 'assistant'`, p.ConversationID).
		Scan(&id, &encrypted, &legacy)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrToolMismatch
	}
	if err != nil {
		return err
	}
	var calls []llm.ToolCall
	rec := messageRecord{id: id, toolCallsEnc: encrypted, toolCalls: legacy}
	if err := s.decryptJSON(rec.toolCallsEnc, rec.toolCalls, messageAAD(rec.id, "tool_calls"), &calls); err != nil {
		return err
	}
	if len(calls) != len(p.ToolResults) {
		return ErrToolMismatch
	}
	for i, r := range p.ToolResults {
		c := slices.IndexFunc(calls, func(c llm.ToolCall) bool { return c.ID == r.ToolCallID })
		if c < 0 {
			return ErrToolMismatch
		}
		p.ToolResults[i].Name = calls[c].Name // 名称以服务端记录为准
		calls = slices.Delete(calls, c, c+1)
	}
	var rounds int
	if err := tx.QueryRow(ctx, `select count(*) from public.messages where conversation_id = $1 and role = 'tool' and seq >
		coalesce((select max(seq) from public.messages where conversation_id = $1 and role = 'user'), 0)`, p.ConversationID).Scan(&rounds); err != nil {
		return err
	}
	if rounds >= maxToolRounds {
		return ErrTooManyToolRounds
	}
	return nil
}

func (s *Store) loadHistory(ctx context.Context, tx pgx.Tx, conv string, limit int) ([]llm.UnifiedMessage, error) {
	// 至少回溯到最近一条 user 消息，长工具循环不会把当前问题截掉
	rows, err := tx.Query(ctx, `select `+messageCols+` from public.messages m
		where m.conversation_id = $1 and m.seq >= least(
			(select min(seq) from (select seq from public.messages where conversation_id = $1 order by seq desc limit $2) t),
			(select max(seq) from public.messages where conversation_id = $1 and role = 'user'))
		order by m.seq`, conv, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []llm.UnifiedMessage
	for rows.Next() {
		r, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		m, err := s.DecryptMessageForHistory(r)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Repair(msgs), nil
}

// Repair 保证历史对三家厂商都合法：从 user 开始、每个工具调用都有对应结果、没有空消息。
func Repair(in []llm.UnifiedMessage) []llm.UnifiedMessage {
	if i := slices.IndexFunc(in, func(m llm.UnifiedMessage) bool { return m.Role == "user" }); i > 0 {
		in = in[i:]
	}
	var out []llm.UnifiedMessage
	for i, m := range in {
		if m.Role == "assistant" && m.Text == "" && len(m.ToolCalls) == 0 {
			continue
		}
		if m.Role == "tool" && (len(out) == 0 || len(out[len(out)-1].ToolCalls) == 0) {
			continue
		}
		out = append(out, m)
		// 用户没有执行工具就继续提问：补上"已取消"的结果
		if len(m.ToolCalls) > 0 && (i+1 >= len(in) || in[i+1].Role != "tool") {
			t := llm.UnifiedMessage{Role: "tool"}
			for _, c := range m.ToolCalls {
				t.ToolResults = append(t.ToolResults, llm.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "用户取消了该操作", IsError: true})
			}
			out = append(out, t)
		}
	}
	return out
}

// FitContext 从最早的一轮开始整轮丢弃，直到估算值不超过预算；当前这一轮始终保留。
func FitContext(msgs []llm.UnifiedMessage, system string, budget int) []llm.UnifiedMessage {
	for EstimateInput(msgs, system) > budget {
		next := slices.IndexFunc(msgs[min(1, len(msgs)):], func(m llm.UnifiedMessage) bool { return m.Role == "user" })
		if next < 0 {
			break
		}
		msgs = msgs[next+1:]
	}
	return msgs
}

// EstimateTokens 是粗略估算：ASCII 约 4 字符 1 Token，其余约 1 字符 1 Token。
func EstimateTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + other
}

func EstimateInput(msgs []llm.UnifiedMessage, system string) int {
	n := EstimateTokens(system)
	for _, m := range msgs {
		n += 4 + EstimateTokens(m.Text)
		for _, a := range m.Attachments {
			if a.Kind == "pdf" {
				n += 10000
			} else {
				n += 1600
			}
		}
		for _, c := range m.ToolCalls {
			n += EstimateTokens(string(c.Arguments)) + 10
		}
		for _, r := range m.ToolResults {
			n += EstimateTokens(r.Content) + 10
		}
	}
	return n
}

// Charge 把实际 Token 按倍率折算为计费 Token，向上取整。
func (m Model) Charge(tokens int64) int64 {
	centi := int64(m.Multiplier*100 + 0.5)
	return (tokens*centi + 99) / 100
}

// ValidatePricing 防止未配置价格的模型被免费调用。
func (m Model) ValidatePricing() error {
	if !m.PricingConfigured || m.InputPrice == nil || m.OutputPrice == nil || m.CacheReadPrice == nil || m.CacheWritePrice == nil {
		return ErrPricingRequired
	}
	return nil
}

// Cost 返回人民币分成本，向上取整；价格单位是分 / 1M Token。
func (m Model) Cost(u llm.Usage) int64 {
	price := func(v *int64) int64 {
		if v == nil {
			return 0
		}
		return *v
	}
	n := int64(u.InputTokens)*price(m.InputPrice) + int64(u.OutputTokens)*price(m.OutputPrice) +
		int64(u.CacheReadTokens)*price(m.CacheReadPrice) + int64(u.CacheCreationTokens)*price(m.CacheWritePrice)
	return (n + 999_999) / 1_000_000
}

type FinishParams struct {
	RequestID, UserID, ConversationID string // ConversationID 为空表示 API 调用
	APIKeyID, APIKeyName              string
	UserMessageID                     string
	Model                             Model
	Key                               llm.ProviderKey
	Status                            string // completed | cancelled | interrupted | failed
	ErrorCode                         string
	Text                              string
	ToolCalls                         []llm.ToolCall
	Usage                             llm.Usage
	Estimated                         bool
}

type FinishResult struct {
	MessageID string
	Charged   int64
	Cost      int64
}

// FinishChat 在一个事务内落库：assistant 消息、计费流水、配额累加、释放预占。可安全重试。
func (s *Store) FinishChat(ctx context.Context, p FinishParams) (res FinishResult, err error) {
	var cleanupErr error
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := p.Model.ValidatePricing(); err != nil {
			cleanupErr = err
			_, execErr := tx.Exec(ctx, `update public.chat_requests set status = 'interrupted', error_code = 'price_required',
				finished_at = now(), reserved_cny_fen = 0 where id = $1`, p.RequestID)
			return execErr
		}
		// 锁顺序与 BeginChat 一致（profile → conversation），避免死锁
		var email string
		var balance int64
		err := tx.QueryRow(ctx, `select email, balance_cny_fen from public.profiles where id = $1 for update`, p.UserID).Scan(&email, &balance)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				email = "(已删除成员)"
			} else {
				return err
			}
		}
		userExists := email != "(已删除成员)"
		// 上次提交可能已成功但响应丢失：已记账则直接返回原结果
		err = tx.QueryRow(ctx, `select coalesce(message_id::text,''), charged_tokens, charge_cny_fen from public.usage_logs where request_id = $1`,
			p.RequestID).Scan(&res.MessageID, &res.Charged, &res.Cost)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// 生成期间会话可能已被用户删除：消息不再保存，但账必须记
		var conv *string
		err = tx.QueryRow(ctx, `select id::text from public.conversations where id = nullif($1,'')::uuid for update`, p.ConversationID).Scan(&conv)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if errors.Is(err, pgx.ErrNoRows) {
			conv = nil
		}

		if p.Usage.Total() > 0 {
			res.Charged, res.Cost = p.Model.Charge(p.Usage.Total()), p.Model.Cost(p.Usage)
		}
		if userExists && res.Cost > 0 {
			var otherReserved int64
			if err := tx.QueryRow(ctx, `select coalesce(sum(reserved_cny_fen),0)::bigint from public.chat_requests
				where user_id = $1 and status = 'running' and id <> $2 and expires_at > now()`, p.UserID, p.RequestID).Scan(&otherReserved); err != nil {
				return err
			}
			if balance-otherReserved < res.Cost {
				cleanupErr = ErrInsufficientBalance
				if _, err := tx.Exec(ctx, `delete from public.messages where id = $1`, p.UserMessageID); err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `update public.chat_requests set status = 'interrupted', error_code = 'insufficient_balance',
					finished_at = now(), reserved_cny_fen = 0 where id = $1`, p.RequestID)
				return err
			}
		}

		var msgID *string
		hasOutput := p.Text != "" || len(p.ToolCalls) > 0
		if conv != nil && hasOutput {
			status := p.Status
			if status == "failed" {
				status = "interrupted"
			}
			id := uuid.NewString()
			contentEnc, _, callsEnc, _, err := s.EncryptMessageFields(id, p.Text, nil, p.ToolCalls, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into public.messages
				(id, conversation_id, user_id, request_id, role, model, status, content_text, tool_calls,
				 content_encrypted, tool_calls_encrypted, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens)
				values ($1,$2,$3,$4,'assistant',$5,$6,'','[]'::jsonb,$7,$8,$9,$10,$11,$12)`,
				id, p.ConversationID, p.UserID, p.RequestID, p.Model.Model, status, nullableEncrypted(contentEnc), nullableEncrypted(callsEnc),
				p.Usage.InputTokens, p.Usage.OutputTokens, p.Usage.CacheReadTokens, p.Usage.CacheCreationTokens); err != nil {
				return err
			}
			msgID = &id
			res.MessageID = id
		}
		if conv != nil && !hasOutput && p.Status != "completed" {
			// 没有任何输出就失败：撤回本次输入，客户端可以原样重发
			if _, err := tx.Exec(ctx, `delete from public.messages where id = $1`, p.UserMessageID); err != nil {
				return err
			}
		}

		if p.Usage.Total() > 0 {
			var ownerID *string
			var shareBP int
			err := tx.QueryRow(ctx, `select owner_id::text, revenue_share_bp from public.provider_keys where id = $1`, p.Key.ID).Scan(&ownerID, &shareBP)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if errors.Is(err, pgx.ErrNoRows) {
				ownerID, shareBP = nil, 0
			}
			share := int64(0)
			if ownerID != nil && shareBP > 0 && res.Cost > 0 {
				// 分成按“分”四舍五入；月末汇总后由总管理员记录结算，不自动转账。
				share = (res.Cost*int64(shareBP) + 5000) / 10000
			}
			var uid *string
			if userExists {
				uid = &p.UserID
			}
			var usageID int64
			err = tx.QueryRow(ctx, `insert into public.usage_logs (request_id, user_id, user_email, conversation_id, message_id, provider, model,
				provider_key_id, provider_key_label, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, charged_tokens,
				cost_micro_usd, charge_cny_fen, revenue_share_cny_fen, revenue_share_bp, is_estimated, api_key_id, api_key_name)
				values ($1,$2,$3,$4,$5,$6,$7,(select id from public.provider_keys where id = $8),$9,$10,$11,$12,$13,$14,0,$15,$16,$17,$18,
				(select id from public.api_keys where id = nullif($19,'')::uuid),$20)
				on conflict (request_id) do nothing returning id`,
				p.RequestID, uid, email, conv, msgID, p.Model.Provider, p.Model.Model, p.Key.ID, p.Key.Label,
				p.Usage.InputTokens, p.Usage.OutputTokens, p.Usage.CacheReadTokens, p.Usage.CacheCreationTokens, res.Charged,
				res.Cost, share, shareBP, p.Estimated, p.APIKeyID, p.APIKeyName).Scan(&usageID)
			if err == nil {
				if userExists {
					balanceAfter := balance - res.Cost
					if _, err := tx.Exec(ctx, `update public.profiles set
						tokens_used_month = $2 + case when billing_month = public.current_billing_month() then tokens_used_month else 0 end,
						billing_month = public.current_billing_month(), balance_cny_fen = $3 where id = $1`, p.UserID, res.Charged, balanceAfter); err != nil {
						return err
					}
					if res.Cost > 0 {
						if _, err := tx.Exec(ctx, `insert into public.wallet_transactions
							(user_id, request_id, kind, amount_cny_fen, balance_after_cny_fen, note)
							values ($1,$2,'usage',$3,$4,'模型实际用量扣款')`, p.UserID, p.RequestID, -res.Cost, balanceAfter); err != nil {
							return err
						}
					}
				}
				if share > 0 {
					if _, err := tx.Exec(ctx, `insert into public.revenue_shares
						(usage_log_id, provider_key_id, owner_id, user_id, amount_cny_fen, billing_month)
						values ($1,nullif($2,'')::uuid,$3,$4,$5,public.current_billing_month())`, usageID, p.Key.ID, ownerID, uid, share); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, `update public.provider_keys set last_used_at = now() where id = $1`, p.Key.ID); err != nil {
					return err
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if cleanupErr != nil {
			return nil
		}
		_, err = tx.Exec(ctx, `update public.chat_requests set status = $2, error_code = nullif($3,''), finished_at = now() where id = $1`,
			p.RequestID, p.Status, p.ErrorCode)
		return err
	})
	if err == nil && cleanupErr != nil {
		err = cleanupErr
	}
	return res, err
}

func (s *Store) ReservedTokens(ctx context.Context, userID string) (n int64, err error) {
	err = s.pool.QueryRow(ctx, `select coalesce(sum(reserved_tokens),0)::bigint from public.chat_requests
		where user_id = $1 and status = 'running' and expires_at > now()`, userID).Scan(&n)
	return
}

func makeTitle(p BeginParams) string {
	t := []rune(p.Text)
	if len(t) == 0 && len(p.Attachments) > 0 {
		t = []rune(p.Attachments[0].Name)
	}
	for i, r := range t {
		if r == '\n' || i >= 30 {
			t = t[:i]
			break
		}
	}
	if len(t) == 0 {
		return "新对话"
	}
	return string(t)
}

func jsonArr[T any](v []T) []byte {
	if len(v) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(v)
	return b
}
