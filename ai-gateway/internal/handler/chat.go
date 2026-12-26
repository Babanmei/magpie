package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/keypool"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
	"github.com/Babanmei/magpie/ai-gateway/internal/storage"
)

const (
	maxAttempts    = 3
	maxTextChars   = 200_000
	maxAttachments = 10
	// 单次请求携带的附件总量（base64），低于三家厂商的请求体上限
	maxAttachmentPayload = 27 << 20
	heartbeat            = 15 * time.Second
)

type chatReq struct {
	RequestID      string           `json:"request_id" binding:"omitempty,uuid"`
	ConversationID string           `json:"conversation_id" binding:"required,uuid"`
	Model          string           `json:"model" binding:"required"`
	Text           string           `json:"text"`
	Attachments    []llm.Attachment `json:"attachments"`
	Tools          []string         `json:"tools"`
	ToolResults    []llm.ToolResult `json:"tool_results"`
}

type sseEvent struct {
	name string
	data any
}

func (s *Server) chatStream(c *gin.Context) {
	var r chatReq
	if !bind(c, &r) {
		return
	}
	ctx, uid := c.Request.Context(), profile(c).ID
	r.ConversationID = uuid.MustParse(r.ConversationID).String()
	if r.RequestID == "" {
		r.RequestID = uuid.NewString()
	} else {
		r.RequestID = uuid.MustParse(r.RequestID).String()
	}
	bad := func(code, msg string) { fail(c, http.StatusBadRequest, code, msg) }

	isTool := len(r.ToolResults) > 0
	hasInput := strings.TrimSpace(r.Text) != "" || len(r.Attachments) > 0
	if isTool == hasInput {
		bad("invalid_request", "text / attachments 与 tool_results 必须且只能提供一种")
		return
	}
	if utf8.RuneCountInString(r.Text) > maxTextChars {
		bad("text_too_long", "消息过长")
		return
	}
	for i := range r.ToolResults {
		if utf8.RuneCountInString(r.ToolResults[i].Content) > maxTextChars {
			bad("tool_result_too_long", "工具结果过长")
			return
		}
	}
	model, err := s.store.Model(ctx, r.Model)
	if errors.Is(err, db.ErrNotFound) {
		bad("model_unavailable", "该模型不存在或已停用，请重新选择")
		return
	} else if err != nil {
		failErr(c, err)
		return
	}
	var tools []llm.ToolDef
	for _, name := range r.Tools {
		t, ok := llm.LocalTools[name]
		if !ok {
			bad("unknown_tool", "未知工具: "+name)
			return
		}
		if model.SupportsTools {
			tools = append(tools, t)
		}
	}
	if !s.checkAttachments(c, model, r.Attachments, uid, r.ConversationID) {
		return
	}

	begin, err := s.store.BeginChat(ctx, db.BeginParams{
		RequestID: r.RequestID, UserID: uid, ConversationID: r.ConversationID, Model: model, Text: r.Text,
		Attachments: r.Attachments, ToolResults: r.ToolResults,
		MaxHistory: s.cfg.MaxHistoryMessages, MaxConcurrent: s.cfg.MaxConcurrentPerUser, TTL: s.cfg.GenerationTimeout + time.Minute,
	})
	if err != nil {
		beginError(c, err)
		return
	}

	// 生成与 HTTP 连接解耦：客户端断线后继续生成并落库，重新打开会话即可看到完整回复。
	// 用户主动停止走 cancel 接口。
	events := make(chan sseEvent, 64)
	gone := make(chan struct{})
	defer close(gone)
	send := func(name string, data any) {
		select {
		case events <- sseEvent{name, data}:
		case <-gone:
		}
	}
	g := &generation{s: s, send: send, estimatedInput: begin.EstimatedInput,
		p: db.FinishParams{RequestID: r.RequestID, UserID: uid, ConversationID: r.ConversationID, UserMessageID: begin.MessageID, Model: model},
		build: func(ctx context.Context) llm.ChatRequest {
			return llm.ChatRequest{SystemPrompt: begin.SystemPrompt, MaxTokens: model.MaxOutputTokens, Tools: tools,
				Messages: s.render(ctx, begin.History, model, len(tools) > 0)}
		}}
	genCtx, _, done := s.runs.start(context.WithoutCancel(ctx), r.RequestID, uid, s.cfg.GenerationTimeout)
	go func() {
		defer close(events)
		defer done()
		g.run(genCtx)
	}()

	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	write := func(name string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", name, b)
		c.Writer.Flush()
	}
	write("start", gin.H{"request_id": r.RequestID, "message_id": begin.MessageID})
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return
			}
			write(e.name, e.data)
		case <-tick.C:
			fmt.Fprint(c.Writer, ": ping\n\n")
			c.Writer.Flush()
		case <-ctx.Done():
			return
		}
	}
}

func (s *Server) checkAttachments(c *gin.Context, m db.Model, as []llm.Attachment, uid, conv string) bool {
	bad := func(code, msg string) bool { fail(c, http.StatusBadRequest, code, msg); return false }
	if len(as) > maxAttachments {
		return bad("too_many_attachments", fmt.Sprintf("一次最多 %d 个附件", maxAttachments))
	}
	total := 0
	for i := range as {
		a := &as[i]
		kind, ok := storage.Kinds[a.MimeType]
		if !ok {
			return bad("unsupported_attachment", storage.ErrWrongType.Error())
		}
		a.Kind = kind // 由服务端判定，不信任客户端
		if !supports(m, kind) {
			return bad("unsupported_attachment", fmt.Sprintf("%s 不支持%s附件，请移除或更换模型", m.DisplayName, kindName(kind)))
		}
		if err := storage.CheckPath(a.Path, uid, conv); err != nil {
			return bad("invalid_attachment", err.Error())
		}
		if a.Name == "" {
			a.Name = a.Path[strings.LastIndex(a.Path, "/")+1:]
		}
		data, err := s.files.Fetch(c.Request.Context(), a.Path, a.MimeType)
		switch {
		case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrTooLarge), errors.Is(err, storage.ErrWrongType):
			return bad("invalid_attachment", a.Name+": "+err.Error())
		case err != nil:
			slog.Error("读取附件失败", "err", err)
			fail(c, http.StatusBadGateway, "storage_unavailable", "读取附件失败，请稍后重试")
			return false
		}
		if total += len(data); total > maxAttachmentPayload {
			return bad("attachments_too_large", "附件总大小超过 20MB")
		}
	}
	return true
}

func supports(m db.Model, kind string) bool {
	return (kind == "image" && m.SupportsImage) || (kind == "pdf" && m.SupportsPDF)
}

func kindName(kind string) string {
	if kind == "pdf" {
		return " PDF "
	}
	return "图片"
}

func beginError(c *gin.Context, err error) {
	for _, m := range []struct {
		err    error
		status int
		code   string
	}{
		{db.ErrInactive, 403, "account_inactive"},
		{db.ErrQuotaExceeded, 429, "quota_exceeded"},
		{db.ErrTooManyRequests, 429, "too_many_requests"},
		{db.ErrConversationBusy, 409, "conversation_busy"},
		{db.ErrDuplicateRequest, 409, "duplicate_request"},
		{db.ErrToolMismatch, 409, "tool_results_mismatch"},
		{db.ErrTooManyToolRounds, 400, "too_many_tool_rounds"},
		{db.ErrPricingRequired, 400, "price_required"},
		{db.ErrInsufficientBalance, 402, "insufficient_balance"},
		{db.ErrProviderKeyQuotaExceeded, 429, "key_quota_exceeded"},
		{db.ErrProviderKeyUnavailable, 503, "no_available_key"},
	} {
		if errors.Is(err, m.err) {
			fail(c, m.status, m.code, m.err.Error())
			return
		}
	}
	failErr(c, err)
}

// ---- 生成 ----

type generation struct {
	s              *Server
	p              db.FinishParams // 请求身份字段由调用方填好，其余在结束时补全
	estimatedInput int
	build          func(context.Context) llm.ChatRequest
	send           func(string, any)

	key   llm.ProviderKey
	text  strings.Builder
	calls []llm.ToolCall
	usage llm.Usage
	stop  string
}

func (g *generation) hasOutput() bool { return g.text.Len() > 0 || len(g.calls) > 0 }

func (g *generation) run(ctx context.Context) {
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				slog.Error("生成过程 panic", "request_id", g.p.RequestID)
				err = errors.New("panic")
			}
		}()
		err = g.stream(ctx)
	}()
	g.finish(ctx, err)
}

func (g *generation) stream(ctx context.Context) error {
	model := g.p.Model
	req := g.build(ctx)
	req.Model = model.Model
	if model.UpstreamModel != nil {
		req.Model = *model.UpstreamModel
	}
	provider := g.s.providers[model.Provider]
	tried := map[string]bool{}
	var last error
	for range maxAttempts {
		key, err := g.s.pool.Pick(model.Provider, model.Model, tried)
		if err != nil {
			if last != nil {
				return last // 已试过的真实错误比"没有 Key"更有信息量
			}
			return err
		}
		g.key, g.usage = key, llm.Usage{}
		reserveTokens := max(1, model.Charge(int64(g.estimatedInput+model.MaxOutputTokens)))
		if err := g.s.store.ReserveProviderKey(ctx, g.p.RequestID, key.ID, reserveTokens); err != nil {
			if errors.Is(err, db.ErrProviderKeyQuotaExceeded) || errors.Is(err, db.ErrProviderKeyUnavailable) {
				tried[key.ID], last = true, err
				continue
			}
			return err
		}
		err = provider.StreamChat(ctx, key, req, g.onEvent)
		if err == nil || ctx.Err() != nil {
			return err
		}
		var ue *llm.UpstreamError
		if !errors.As(err, &ue) {
			return err
		}
		slog.Warn("上游失败", "request_id", g.p.RequestID, "provider", key.Provider, "key", key.Label, "kind", ue.Kind, "status", ue.Status)
		g.s.pool.ReportFailure(key.ID, ue)
		// 只要已经向客户端发过文本或工具调用，就不能重试，否则内容会重复
		if g.hasOutput() || !ue.Retryable() {
			return err
		}
		tried[key.ID], last = true, err
	}
	return last
}

func (g *generation) onEvent(e llm.StreamEvent) {
	switch e.Type {
	case llm.EventTextDelta:
		if e.Text != "" {
			g.text.WriteString(e.Text)
			g.send("delta", gin.H{"text": e.Text})
		}
	case llm.EventToolCall:
		if g.p.APIKeyID != "" {
			g.s.sigs.put(e.ToolCall.ID, e.ToolCall.ProviderMeta)
		}
		g.calls = append(g.calls, *e.ToolCall)
		g.send("tool_call", gin.H{"id": e.ToolCall.ID, "name": e.ToolCall.Name, "arguments": e.ToolCall.Arguments})
	case llm.EventUsage:
		g.usage = *e.Usage
	case llm.EventDone:
		g.stop = e.StopReason
	}
}

func (g *generation) finish(ctx context.Context, err error) {
	status, code, msg := "completed", "", ""
	retryable := false
	switch {
	case err == nil:
	case errors.Is(context.Cause(ctx), errCancelled):
		status, g.stop = "cancelled", "cancelled"
	default:
		status = "failed"
		if g.hasOutput() {
			status = "interrupted"
		}
		code, msg, retryable = describe(ctx, err)
	}
	usage, estimated := g.usage, false
	if g.hasOutput() && (status != "completed" || usage.Total() == 0) {
		// 厂商没来得及返回最终 usage：以已知值与估算值中的较大者入账
		estimated = true
		if usage.InputTokens+usage.CacheReadTokens+usage.CacheCreationTokens == 0 {
			usage.InputTokens = g.estimatedInput
		}
		out := db.EstimateTokens(g.text.String())
		for _, c := range g.calls {
			out += db.EstimateTokens(string(c.Arguments))
		}
		usage.OutputTokens = max(usage.OutputTokens, out)
	}
	calls := g.calls
	if status != "completed" || g.stop != llm.StopToolUse {
		calls = nil // 没有正常结束的回合不保存工具调用，避免历史里出现悬空调用
	}

	p := g.p
	p.Key, p.Status, p.ErrorCode, p.Text, p.ToolCalls, p.Usage, p.Estimated = g.key, status, code, g.text.String(), calls, usage, estimated
	res, ferr := g.persist(p)
	if ferr != nil {
		if errors.Is(ferr, db.ErrInsufficientBalance) || errors.Is(ferr, db.ErrPricingRequired) {
			code := "insufficient_balance"
			if errors.Is(ferr, db.ErrPricingRequired) {
				code = "price_required"
			}
			g.send("error", gin.H{"code": code, "message": ferr.Error(), "retryable": false, "rolled_back": true})
			return
		}
		// 只记录元数据，不把用户问题或模型输出写入日志。
		slog.Error("记账失败，需要人工补录", "request_id", p.RequestID, "user_id", p.UserID, "model", p.Model.Model, "key", p.Key.Label,
			"usage", fmt.Sprintf("%+v", p.Usage), "err", ferr)
		g.send("error", gin.H{"code": "persist_failed", "message": "回复未能保存，请稍后重试", "retryable": false, "rolled_back": false})
		return
	}
	if status == "failed" || status == "interrupted" {
		g.send("error", gin.H{"code": code, "message": msg, "retryable": retryable, "message_id": res.MessageID,
			"rolled_back": status == "failed"}) // rolled_back：输入已撤回，客户端应恢复到输入框
		return
	}
	g.send("done", gin.H{"message_id": res.MessageID, "model": p.Model.Model, "stop_reason": g.stop,
		"input_tokens": usage.InputTokens, "output_tokens": usage.OutputTokens,
		"cache_read_tokens": usage.CacheReadTokens, "cache_creation_tokens": usage.CacheCreationTokens,
		"charged_tokens": res.Charged, "cost_cny_fen": res.Cost, "is_estimated": estimated,
		"rolled_back": status == "cancelled" && !g.hasOutput()})
}

// persist 使用独立的 context：即使请求被取消或服务正在退出也要落库。
func (g *generation) persist(p db.FinishParams) (res db.FinishResult, err error) {
	for i := range 4 {
		if i > 0 {
			time.Sleep(time.Duration(i) * 500 * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		res, err = g.s.store.FinishChat(ctx, p)
		cancel()
		if err == nil || errors.Is(err, db.ErrInsufficientBalance) || errors.Is(err, db.ErrPricingRequired) {
			return
		}
	}
	return
}

// describe 把内部错误翻译成可以给用户看的说明。
func describe(ctx context.Context, err error) (code, msg string, retryable bool) {
	if errors.Is(err, db.ErrProviderKeyQuotaExceeded) {
		return "key_quota_exceeded", "贡献 Key 的本月 Token 额度已用完", false
	}
	if errors.Is(err, db.ErrProviderKeyUnavailable) {
		return "no_available_key", "该模型暂无可用的贡献 Key", false
	}
	if errors.Is(err, db.ErrInsufficientBalance) {
		return "insufficient_balance", db.ErrInsufficientBalance.Error(), false
	}
	if errors.Is(err, db.ErrPricingRequired) {
		return "price_required", db.ErrPricingRequired.Error(), false
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "generation_timeout", "生成超时，已保存部分内容", true
	}
	if errors.Is(context.Cause(ctx), errShutdown) {
		return "server_restarting", "服务正在重启，请稍后重试", true
	}
	if e, ok := keypool.AsNoKey(err); ok {
		if e.RetryAfter > 0 {
			return "no_available_key", fmt.Sprintf("当前模型繁忙，请约 %d 秒后重试", int(e.RetryAfter.Seconds())+1), true
		}
		return "no_available_key", "该模型暂无可用的 API Key，请联系管理员", false
	}
	var ue *llm.UpstreamError
	if errors.As(err, &ue) {
		switch ue.Kind {
		case llm.ErrRequest:
			// 不回传上游报文：它可能包含请求内容、Key 或其他私密信息。
			return "upstream_rejected", "模型服务拒绝了请求，请检查请求后重试", false
		case llm.ErrRateLimit:
			return "upstream_busy", "模型服务限流，请稍后重试", true
		case llm.ErrAuth, llm.ErrQuota:
			return "upstream_key_invalid", "模型服务的 Key 不可用，请联系管理员", false
		}
		return "upstream_error", "模型服务异常，请稍后重试", true
	}
	return "internal", "服务内部错误，请稍后重试", true
}

// render 按目标模型的能力调整历史：加载附件，并把目标模型不支持的部分降级为文字说明。
func (s *Server) render(ctx context.Context, hist []llm.UnifiedMessage, m db.Model, toolsOn bool) []llm.UnifiedMessage {
	out := slices.Clone(hist)
	budget := maxAttachmentPayload
	for i := len(out) - 1; i >= 0; i-- { // 从新到旧，优先保留最近的附件
		msg := &out[i]
		var keep []llm.Attachment
		var notes []string
		for _, a := range msg.Attachments {
			reason := ""
			if !supports(m, a.Kind) {
				reason = "当前模型不支持"
			} else if data, err := s.files.Fetch(ctx, a.Path, a.MimeType); err != nil {
				reason = "文件已不可用"
			} else if len(data) > budget {
				reason = "超出请求大小上限"
			} else {
				budget -= len(data)
				a.Base64 = data
				keep = append(keep, a)
				continue
			}
			notes = append(notes, fmt.Sprintf("[附件 %s 未发送：%s]", a.Name, reason))
		}
		msg.Attachments = keep
		if len(notes) > 0 {
			msg.Text = strings.TrimSpace(strings.Join(notes, "\n") + "\n" + msg.Text)
		}
		if !toolsOn {
			flattenTools(msg)
		}
	}
	return out
}

// flattenTools 把工具调用与结果改写为普通文本：厂商要求历史里有工具调用时必须同时声明工具。
func flattenTools(msg *llm.UnifiedMessage) {
	for _, call := range msg.ToolCalls {
		msg.Text = strings.TrimSpace(fmt.Sprintf("%s\n[调用工具 %s %s]", msg.Text, call.Name, call.Arguments))
	}
	msg.ToolCalls = nil
	if msg.Role == "tool" {
		for _, r := range msg.ToolResults {
			msg.Text += fmt.Sprintf("[工具 %s 的结果]\n%s\n", r.Name, r.Content)
		}
		msg.Role, msg.ToolResults = "user", nil
	}
}

// ---- 运行中的生成 ----

var (
	errCancelled = errors.New("用户取消")
	errShutdown  = errors.New("服务关闭")
)

type run struct {
	uid    string
	cancel context.CancelCauseFunc
}

// runs 记录本进程内的生成任务。cancel 只对本实例有效，多实例部署需要会话粘滞。
type runs struct {
	mu sync.Mutex
	m  map[string]run
	wg sync.WaitGroup
}

func newRuns() *runs { return &runs{m: map[string]run{}} }

func (r *runs) start(parent context.Context, id, uid string, timeout time.Duration) (context.Context, context.CancelCauseFunc, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	ctx, stop := context.WithTimeout(ctx, timeout)
	r.mu.Lock()
	r.m[id] = run{uid, cancel}
	r.wg.Add(1)
	r.mu.Unlock()
	return ctx, cancel, func() {
		stop()
		cancel(nil)
		r.mu.Lock()
		delete(r.m, id)
		r.mu.Unlock()
		r.wg.Done()
	}
}

func (s *Server) cancelChat(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	s.runs.mu.Lock()
	r, found := s.runs.m[id]
	s.runs.mu.Unlock()
	if !found || r.uid != profile(c).ID {
		fail(c, http.StatusNotFound, "not_running", "该请求已结束")
		return
	}
	r.cancel(errCancelled)
	c.Status(http.StatusAccepted)
}

// Drain 等待生成任务结束；ctx 到期后取消剩余任务，并等它们完成落库。
func (s *Server) Drain(ctx context.Context) {
	idle := make(chan struct{})
	go func() { s.runs.wg.Wait(); close(idle) }()
	select {
	case <-idle:
	case <-ctx.Done():
		s.runs.mu.Lock()
		for _, r := range s.runs.m {
			r.cancel(errShutdown)
		}
		s.runs.mu.Unlock()
		select {
		case <-idle:
		case <-time.After(15 * time.Second):
			slog.Error("仍有任务未完成落库")
		}
	}
	s.pool.Wait()
}
