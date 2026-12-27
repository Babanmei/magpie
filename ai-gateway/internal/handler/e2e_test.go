package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Babanmei/magpie/ai-gateway/internal/config"
	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/keypool"
)

// 端到端测试：真实 PostgreSQL（含迁移与 RLS）+ 模拟的 Supabase Storage 和三家厂商。
// 需要 TEST_DATABASE_URL 指向可建库的实例；未设置时跳过。

const png = "\x89PNG\r\n\x1a\n0000"

type env struct {
	t        *testing.T
	srv      *Server
	api      *httptest.Server
	upstream *httptest.Server
	conn     *pgx.Conn
	admin    string
	user     string

	mu     sync.Mutex
	script map[string]func(w http.ResponseWriter, body string) // API Key -> 行为
	bodies []string
}

func setup(t *testing.T) *env {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("未设置 TEST_DATABASE_URL")
	}
	ctx := context.Background()
	root, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "magpie_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("../../../supabase/migrations/*.sql")
	files = append([]string{"../../../supabase/tests/stub.sql"}, append(files, "../../../supabase/seed.sql")...)
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	// 任意且明显不同的测试-only 价格，不复制 seed 的 USD 值，也不是生产报价或汇率。
	if _, err := conn.Exec(ctx, `update public.model_pricing set
		input_cny_fen_per_1m = case model when 'claude-sonnet-4-5' then 1000000 when 'gpt-4.1' then 2000000 else 500000 end,
		output_cny_fen_per_1m = case model when 'claude-sonnet-4-5' then 2000000 when 'gpt-4.1' then 4000000 else 1000000 end,
		cache_read_cny_fen_per_1m = case model when 'claude-sonnet-4-5' then 100000 when 'gpt-4.1' then 200000 else 50000 end,
		cache_write_cny_fen_per_1m = case model when 'claude-sonnet-4-5' then 2000000 else 0 end,
		pricing_configured = true`); err != nil {
		t.Fatal(err)
	}

	master := bytes.Repeat([]byte{9}, 32)
	e := &env{t: t, conn: conn, script: map[string]func(http.ResponseWriter, string){}}
	e.upstream = httptest.NewServer(http.HandlerFunc(e.serveUpstream))
	store, err := db.Open(ctx, u.String(), master)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{MasterKey: master, SupabaseURL: e.upstream.URL, ServiceRoleKey: "svc", JWTSecret: "s",
		MaxHistoryMessages: 20, KeyCooldown: time.Minute, GenerationTimeout: 20 * time.Second, MaxConcurrentPerUser: 3, MaxAPIConcurrentPerUser: 3, AllowInsecureURLs: true, OwnerEmail: "admin@x.com"}
	pool := keypool.New(store, cfg.MasterKey, cfg.KeyCooldown)
	e.srv = New(cfg, store, pool)
	e.api = httptest.NewServer(e.srv.Router())
	t.Cleanup(func() {
		e.srv.Drain(ctx)
		e.api.Close()
		e.upstream.Close()
		store.Close()
		conn.Close(ctx)
		root.Exec(ctx, "drop database "+name+" with (force)")
		root.Close(ctx)
	})
	e.exec(`update app_settings set public_signup = true`)
	e.admin, e.user = e.newUser("admin@x.com"), e.newUser("user@x.com")
	e.exec(`update profiles set is_active = true, role = 'admin' where id = $1`, e.admin)
	e.exec(`update profiles set is_active = true where id = $1`, e.user)
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) scalar(sql string, args ...any) (n int64) {
	e.t.Helper()
	if err := e.conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *env) newUser(email string) string {
	id := uuid.NewString()
	e.exec(`insert into auth.users (id, email) values ($1, $2)`, id, email)
	e.exec(`update public.profiles set balance_cny_fen = 1000000000 where id = $1`, id)
	return id
}

func (e *env) newConv(user string) string {
	c, err := e.srv.store.CreateConversation(context.Background(), user, "claude-sonnet-4-5")
	if err != nil {
		e.t.Fatal(err)
	}
	return c.ID
}

func (e *env) serveUpstream(w http.ResponseWriter, r *http.Request) {
	if p, ok := strings.CutPrefix(r.URL.Path, "/storage/v1/object/chat-attachments/"); ok {
		switch {
		case strings.HasSuffix(p, "a.png"):
			io.WriteString(w, png)
		case strings.HasSuffix(p, "fake.png"):
			io.WriteString(w, "<html>")
		default:
			w.WriteHeader(404)
		}
		return
	}
	b, _ := io.ReadAll(r.Body)
	if p, ok := strings.CutPrefix(r.URL.Path, "/auth/v1"); ok {
		e.serveAuth(w, r.Method, p, string(b))
		return
	}
	key := r.Header.Get("x-api-key") + r.Header.Get("x-goog-api-key") + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	e.mu.Lock()
	e.bodies = append(e.bodies, string(b))
	fn := e.script[key]
	e.mu.Unlock()
	if fn != nil {
		fn(w, string(b))
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/v1/messages"):
		io.WriteString(w, anthropic("Claude 回复", 100, 50))
	case strings.HasSuffix(r.URL.Path, "/responses"):
		io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"GPT 回复\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n")
	default:
		io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Gemini 回复\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5}}\n\n")
	}
}

func (e *env) on(key string, fn func(http.ResponseWriter, string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.script[key] = fn
}

func (e *env) lastBody() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.bodies[len(e.bodies)-1]
}

func delta(s string) string {
	return fmt.Sprintf("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", s)
}

func msgStart(in int) string {
	return fmt.Sprintf("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":%d,\"output_tokens\":1}}}\n\n", in)
}

func anthropic(text string, in, out int) string {
	return msgStart(in) + delta(text) +
		fmt.Sprintf("data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":%d}}\n\ndata: {\"type\":\"message_stop\"}\n\n", out)
}

func (e *env) token(user string) string {
	s, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": user, "iss": e.upstream.URL + "/auth/v1",
		"aud": "authenticated", "exp": time.Now().Add(time.Hour).Unix()}).SignedString([]byte("s"))
	return s
}

func (e *env) do(ctx context.Context, user, method, path string, body any) *http.Response {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, method, e.api.URL+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+e.token(user))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func (e *env) call(user, method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	res := e.do(context.Background(), user, method, path, body)
	defer res.Body.Close()
	var out map[string]any
	json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (e *env) addKey(provider, label, secret string, prio int) string {
	e.t.Helper()
	st, out := e.call(e.admin, "POST", "/v1/admin/keys", obj{"provider": provider, "label": label, "api_key": secret, "base_url": e.upstream.URL, "priority": prio})
	if st != 201 {
		e.t.Fatal(st, out)
	}
	return out["id"].(string)
}

type obj = map[string]any

type reply struct {
	status int
	text   string
	calls  []obj
	names  []string
	last   obj // done / error，或 HTTP 错误体
}

func (e *env) chat(user, conv, model string, extra obj) (r reply) {
	e.t.Helper()
	body := obj{"conversation_id": conv, "model": model}
	for k, v := range extra {
		body[k] = v
	}
	res := e.do(context.Background(), user, "POST", "/v1/chat/stream", body)
	defer res.Body.Close()
	r.status = res.StatusCode
	if res.StatusCode != 200 {
		json.NewDecoder(res.Body).Decode(&r.last)
		return
	}
	sc := bufio.NewScanner(res.Body)
	name := ""
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			name = v
			r.names = append(r.names, v)
		} else if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var d obj
			json.Unmarshal([]byte(v), &d)
			switch name {
			case "delta":
				r.text += d["text"].(string)
			case "tool_call":
				r.calls = append(r.calls, d)
			case "done", "error":
				r.last = d
			}
		}
	}
	return
}

func (e *env) want(ok bool, format string, args ...any) {
	e.t.Helper()
	if !ok {
		e.t.Fatalf(format, args...)
	}
}

func text(s string) obj { return obj{"text": s} }

func TestFailoverAndBilling(t *testing.T) {
	e := setup(t)
	bad := e.addKey("anthropic", "main", "k-bad", 1)
	e.addKey("anthropic", "backup", "k-good", 2)
	e.on("k-bad", func(w http.ResponseWriter, _ string) {
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
	})
	conv := e.newConv(e.user)
	r := e.chat(e.user, conv, "claude-sonnet-4-5", text("你好"))
	e.want(r.text == "Claude 回复" && r.last["stop_reason"] == "end_turn", "%+v", r)
	// 测试-only 价格下，100 输入 + 50 输出对应 200 CNY 分（不是生产报价）
	e.want(r.last["cost_cny_fen"] == 200.0 && r.last["charged_tokens"] == 150.0, "计费错误 %+v", r.last)
	e.want(e.scalar(`select tokens_used_month from profiles where id=$1`, e.user) == 150, "配额未累加")
	e.want(e.scalar(`select count(*) from usage_logs where provider_key_label='backup' and message_id is not null`) == 1, "流水缺失")
	e.want(e.scalar(`select count(*) from conversations where title_encrypted != ''`) == 1, "标题未生成")
	e.srv.pool.Wait()
	e.want(e.scalar(`select count(*) from provider_keys where id=$1 and cooldown_until > now() and last_error like '%HTTP 429%'`, bad) == 1, "冷却未回写")

	// 冷却中的 Key 不再被请求
	e.on("k-bad", func(http.ResponseWriter, string) { t.Error("冷却中的 Key 被使用") })
	e.chat(e.user, conv, "claude-sonnet-4-5", text("再问"))

	// 密文、明文都不出现在管理接口
	_, keys := e.call(e.admin, "GET", "/v1/admin/keys", nil)
	js, _ := json.Marshal(keys)
	e.want(!strings.Contains(string(js), "k-bad") && !strings.Contains(string(js), "encrypted"), "Key 泄露: %s", js)
	e.want(e.scalar(`select count(*) from provider_keys where api_key_encrypted like '%k-%'`) == 0, "Key 未加密")

	st, u := e.call(e.admin, "GET", "/v1/admin/usage", nil)
	e.want(st == 200, "%d", st)
	for _, d := range []string{"by_user", "by_model", "by_provider", "by_key"} {
		row := u[d].([]any)[0].(obj)
		e.want(row["charged_tokens"] == 300.0 && row["cost_cny_fen"] == 400.0, "%s: %v", d, row)
	}
	st, _ = e.call(e.user, "GET", "/v1/admin/usage", nil)
	e.want(st == 403, "普通用户不应访问管理接口")
	_, me := e.call(e.user, "GET", "/v1/me/usage", nil)
	e.want(me["tokens_used_month"] == 300.0 && me["tokens_reserved"] == 0.0, "%v", me)

	// 跨月惰性重置
	e.exec(`update profiles set billing_month='2000-01' where id=$1`, e.user)
	e.chat(e.user, conv, "claude-sonnet-4-5", text("新月份"))
	e.want(e.scalar(`select tokens_used_month from profiles where id=$1`, e.user) == 150, "跨月未重置")
}

func TestMidStreamFailure(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	e.addKey("anthropic", "b", "k2", 2)
	e.on("k1", func(w http.ResponseWriter, _ string) { io.WriteString(w, msgStart(100)+delta("半截内容")) })
	conv := e.newConv(e.user)
	r := e.chat(e.user, conv, "claude-sonnet-4-5", text("hi"))
	e.want(r.text == "半截内容" && r.last["code"] == "upstream_error" && r.last["rolled_back"] == false, "%+v", r)
	e.want(e.scalar(`select count(*) from messages where role='assistant' and status='interrupted' and content_encrypted != ''`) == 1, "部分内容未保存")
	e.want(e.scalar(`select input_tokens*1000+output_tokens from usage_logs where is_estimated`) == 100004, "应按已知输入 + 估算输出入账")

	// 首包前全部失败：撤回输入、不计费、不留锁
	fail := func(w http.ResponseWriter, _ string) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":{"message":"too long"}}`)
	}
	e.on("k1", fail)
	e.on("k2", fail)
	conv = e.newConv(e.user)
	r = e.chat(e.user, conv, "claude-sonnet-4-5", text("hi"))
	e.want(r.last["code"] == "upstream_rejected" && r.last["rolled_back"] == true, "%+v", r)
	e.want(e.scalar(`select count(*) from messages where conversation_id=$1`, conv) == 0, "输入未撤回")
	e.want(e.scalar(`select count(*) from chat_requests where status='running'`) == 0, "残留锁")
	e.want(e.scalar(`select count(*) from usage_logs`) == 1, "不应计费")
}

func TestCrossModelAndAttachments(t *testing.T) {
	e := setup(t)
	for _, p := range []string{"anthropic", "openai", "google"} {
		e.addKey(p, "k", "key-"+p, 1)
	}
	conv := e.newConv(e.user)
	att := func(name string) obj {
		return obj{"text": "看图", "attachments": []obj{{"path": e.user + "/" + conv + "/" + name, "mime_type": "image/png", "name": name, "kind": "pdf"}}}
	}
	r := e.chat(e.user, conv, "claude-sonnet-4-5", att("a.png"))
	e.want(r.text == "Claude 回复", "%+v", r)
	e.want(strings.Contains(e.lastBody(), base64.StdEncoding.EncodeToString([]byte(png))), "图片未发送")
	r = e.chat(e.user, conv, "gpt-4.1", text("换 GPT"))
	e.want(r.text == "GPT 回复" && strings.Contains(e.lastBody(), "Claude 回复") && strings.Contains(e.lastBody(), "input_image"), "%+v", r)
	r = e.chat(e.user, conv, "gemini-2.5-pro", text("换 Gemini"))
	e.want(r.text == "Gemini 回复" && strings.Contains(e.lastBody(), "GPT 回复"), "%+v", r)

	// 能力拦截与历史降级
	e.exec(`update model_pricing set supports_image=false where model='gpt-4.1'`)
	r = e.chat(e.user, conv, "gpt-4.1", att("a.png"))
	e.want(r.status == 400 && r.last["code"] == "unsupported_attachment", "%+v", r)
	r = e.chat(e.user, conv, "gpt-4.1", text("继续"))
	e.want(r.text == "GPT 回复" && strings.Contains(e.lastBody(), "未发送"), "历史图片应降级为说明")

	// 越权、伪造类型、不存在
	victim := obj{"text": "x", "attachments": []obj{{"path": e.admin + "/" + conv + "/a.png", "mime_type": "image/png"}}}
	for _, b := range []obj{victim, att("../a.png"), att("fake.png"), att("missing.png")} {
		r = e.chat(e.user, conv, "claude-sonnet-4-5", b)
		e.want(r.status == 400 && r.last["code"] == "invalid_attachment", "%v => %+v", b, r)
	}
}

func TestToolLoop(t *testing.T) {
	e := setup(t)
	e.addKey("google", "g", "g1", 1)
	e.addKey("openai", "o", "o1", 1)
	round := 0
	e.on("g1", func(w http.ResponseWriter, body string) {
		if round++; round == 1 {
			io.WriteString(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"read_local_file","args":{"path":"a"}},"thoughtSignature":"SIG"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`+"\n\n")
			return
		}
		e.want(strings.Contains(body, `"thoughtSignature":"SIG"`) && strings.Contains(body, "文件内容"), "工具回合未正确回传: %s", body)
		io.WriteString(w, `data: {"candidates":[{"content":{"parts":[{"text":"完成"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`+"\n\n")
	})
	conv, tools := e.newConv(e.user), []string{"read_local_file"}
	r := e.chat(e.user, conv, "gemini-2.5-pro", obj{"text": "读文件", "tools": tools})
	e.want(r.last["stop_reason"] == "tool_use" && len(r.calls) == 1, "%+v", r)
	res := func(id any) obj {
		return obj{"tools": tools, "tool_results": []obj{{"tool_call_id": id, "content": "文件内容"}}}
	}
	bad := e.chat(e.user, conv, "gemini-2.5-pro", res("call_forged"))
	e.want(bad.status == 409 && bad.last["code"] == "tool_results_mismatch", "%+v", bad)
	id := r.calls[0]["id"]
	r = e.chat(e.user, conv, "gemini-2.5-pro", res(id))
	e.want(r.text == "完成", "%+v", r)
	bad = e.chat(e.user, conv, "gemini-2.5-pro", res(id))
	e.want(bad.status == 409, "同一结果不能提交两次")

	// 换厂商并关闭工具：历史工具调用改写为文本
	r = e.chat(e.user, conv, "gpt-4.1", text("总结"))
	e.want(r.text == "GPT 回复" && !strings.Contains(e.lastBody(), "function_call") && strings.Contains(e.lastBody(), "文件内容"), "%s", e.lastBody())
	r = e.chat(e.user, conv, "gpt-4.1", obj{"text": "x", "tools": []string{"rm_rf"}})
	e.want(r.last["code"] == "unknown_tool", "%+v", r)
}

func TestQuotaIsolationConcurrency(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	conv := e.newConv(e.user)
	r := e.chat(e.admin, conv, "claude-sonnet-4-5", text("偷看"))
	e.want(r.status == 404, "他人会话应返回 404: %+v", r)

	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock() // 断言失败时也要放行，否则清理会卡住
	started := make(chan struct{}, 10)
	e.on("k1", func(w http.ResponseWriter, _ string) {
		io.WriteString(w, msgStart(100)+delta("慢"))
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-release
		io.WriteString(w, delta("完")+"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	// 额度只剩一点：第一条放行并占满，另一个会话的并发请求被拒
	e.exec(`update profiles set monthly_token_limit=100 where id=$1`, e.user)
	rid := uuid.NewString()
	ctx, disconnect := context.WithCancel(context.Background())
	res := e.do(ctx, e.user, "POST", "/v1/chat/stream", obj{"conversation_id": conv, "model": "claude-sonnet-4-5", "text": "hi", "request_id": rid})
	<-started
	r = e.chat(e.user, conv, "claude-sonnet-4-5", text("并发"))
	e.want(r.last["code"] == "conversation_busy", "%+v", r)
	r = e.chat(e.user, conv, "claude-sonnet-4-5", obj{"text": "hi", "request_id": rid})
	e.want(r.last["code"] == "duplicate_request", "%+v", r)
	r = e.chat(e.user, e.newConv(e.user), "claude-sonnet-4-5", text("并发"))
	e.want(r.last["code"] == "quota_exceeded", "预占未生效 %+v", r)

	// 客户端断线：继续生成并完整落库
	disconnect()
	res.Body.Close()
	time.Sleep(50 * time.Millisecond)
	unblock()
	e.srv.runs.wg.Wait()
	e.want(e.scalar(`select count(*) from messages where role='assistant' and status='completed' and content_encrypted != ''`) == 1, "断线后未完整保存")
	e.want(e.scalar(`select tokens_used_month from profiles where id=$1`, e.user) == 109, "断线后未记账")

	// 停用后立即失效
	e.exec(`update profiles set is_active=false where id=$1`, e.user)
	st, out := e.call(e.user, "GET", "/v1/models", nil)
	e.want(st == 403 && out["code"] == "account_inactive", "%d %v", st, out)
	// 本人档案接口保留给未开通用户，其余接口仍立即失效。
	st, out = e.call(e.user, "GET", "/v1/me", nil)
	e.want(st == 200 && out["is_active"] == false, "未开通用户无法读取本人档案: %d %v", st, out)
}

func TestCancel(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	started := make(chan struct{})
	quit := make(chan struct{})
	defer close(quit)
	e.on("k1", func(w http.ResponseWriter, _ string) {
		io.WriteString(w, msgStart(100)+delta("部分"))
		w.(http.Flusher).Flush()
		close(started)
		<-quit
	})
	conv, rid := e.newConv(e.user), uuid.NewString()
	got := make(chan reply, 1)
	go func() { got <- e.chat(e.user, conv, "claude-sonnet-4-5", obj{"text": "hi", "request_id": rid}) }()
	<-started
	st, _ := e.call(e.admin, "POST", "/v1/chat/requests/"+rid+"/cancel", nil)
	e.want(st == 404, "不能取消他人的请求")
	st, _ = e.call(e.user, "POST", "/v1/chat/requests/"+rid+"/cancel", nil)
	e.want(st == 202, "%d", st)
	r := <-got
	e.want(r.last["stop_reason"] == "cancelled" && r.last["is_estimated"] == true, "%+v", r)
	e.want(e.scalar(`select count(*) from messages where status='cancelled'`) == 1, "未保存")

	// 会话在生成期间被删除：仍要记账
	started, conv = make(chan struct{}), e.newConv(e.user)
	rid = uuid.NewString()
	go func() { got <- e.chat(e.user, conv, "claude-sonnet-4-5", obj{"text": "hi", "request_id": rid}) }()
	<-started
	e.exec(`delete from conversations where id=$1`, conv)
	e.call(e.user, "POST", "/v1/chat/requests/"+rid+"/cancel", nil)
	<-got
	e.want(e.scalar(`select count(*) from usage_logs where request_id=$1 and conversation_id is null`, rid) == 1, "删除会话导致漏账")
}

func TestManualKeyActivationClearsCooldown(t *testing.T) {
	e := setup(t)
	id := e.addKey("anthropic", "a", "k1", 1)
	e.on("k1", func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"private upstream body"}}`)
	})
	r := e.chat(e.user, e.newConv(e.user), claude, text("x"))
	e.want(r.last["code"] == "upstream_busy", "应触发上游限流: %+v", r)
	e.srv.pool.Wait()
	st, out := e.call(e.admin, "PATCH", "/v1/admin/keys/"+id, obj{"status": "active"})
	e.want(st == 200, "手动恢复 Key: %d %v", st, out)
	key, err := e.srv.pool.Pick("anthropic", claude, nil)
	e.want(err == nil && key.ID == id, "显式 active 应清除冷却: %v %+v", err, key)
}

func TestAdminManagement(t *testing.T) {
	e := setup(t)
	id := e.addKey("openai", "o", "sk-1234567890abcd", 1)
	st, k := e.call(e.admin, "PATCH", "/v1/admin/keys/"+id, obj{"status": "disabled", "proxy_url": "http://u:pw@p:1", "rpm_limit": 5})
	e.want(st == 200 && k["status"] == "disabled" && k["key_hint"] == "abcd" && !strings.Contains(k["proxy_url"].(string), "pw"), "%v", k)
	r := e.chat(e.user, e.newConv(e.user), "gpt-4.1", text("x"))
	e.want(r.last["code"] == "no_available_key", "%+v", r)
	st, _ = e.call(e.admin, "PATCH", "/v1/admin/keys/"+id, obj{"base_url": "ftp://x"})
	e.want(st == 400, "应拒绝非法地址")
	st, _ = e.call(e.admin, "PATCH", "/v1/admin/users/"+e.admin, obj{"is_active": false})
	e.want(st == 400, "管理员不应锁死自己")
	st, u := e.call(e.admin, "PATCH", "/v1/admin/users/"+e.user, obj{"monthly_token_limit": 7})
	e.want(st == 200 && u["monthly_token_limit"] == 7.0 && u["is_active"] == true, "%v", u)
	m := obj{"provider": "openai", "display_name": "中转", "context_window": 1000, "max_output_tokens": 100, "credit_multiplier": 1.5, "is_enabled": true}
	st, out := e.call(e.admin, "PUT", "/v1/admin/models/vendor/x-1", m)
	e.want(st == 200, "%v", out)
	_, ms := e.call(e.user, "GET", "/v1/models", nil)
	e.want(len(ms["models"].([]any)) == 4, "%v", ms)
	st, _ = e.call(e.admin, "DELETE", "/v1/admin/keys/"+id, nil)
	e.want(st == 204, "%d", st)
}

// TestRLS 以 authenticated 角色直接访问数据库，等价于客户端绕过网关。
func TestRLS(t *testing.T) {
	e := setup(t)
	mine, other := e.newConv(e.user), e.newConv(e.admin)
	// 新表 revoked 后不允许客户端直接操作聊天表；通过网关验证私密性。
	if st, _ := e.call(e.admin, "GET", "/v1/conversations/"+mine+"/messages", nil); st != 404 {
		t.Errorf("管理员不应通过成员会话消息接口读取私密内容: %d", st)
	}
	if st, out := e.call(e.user, "GET", "/v1/conversations/"+mine+"/messages", nil); st != 200 || out["messages"] == nil {
		t.Errorf("本人会话消息接口不可用: %d %v", st, out)
	}
	idle := e.newUser("stranger@x.com")
	as := func(user, sql string, args ...any) (int64, error) {
		tx, _ := e.conn.Begin(context.Background())
		defer tx.Rollback(context.Background())
		tx.Exec(context.Background(), `select set_config('request.jwt.claim.sub', $1, true)`, user)
		tx.Exec(context.Background(), `set local role authenticated`)
		tag, err := tx.Exec(context.Background(), sql, args...)
		return tag.RowsAffected(), err
	}
	for _, tc := range []struct {
		name, user, sql string
		rows            int64 // -1 表示必须报错
	}{
		{"Key 池不可见", e.user, `select * from provider_keys`, -1},
		{"管理员也不能直读 Key 池", e.admin, `select * from provider_keys`, -1},
		{"不能改额度", e.user, `update profiles set monthly_token_limit = 1`, -1},
		{"不能自我开通", idle, `update profiles set is_active = true`, -1},
		{"可以改昵称且只影响自己", e.user, `update profiles set display_name = 'x'`, 1},
		{"不能伪造流水", e.user, `insert into usage_logs (request_id,user_email,provider,model) values (gen_random_uuid(),'','','')`, -1},
		{"不能直接读取会话", e.user, `select * from conversations`, -1},
		{"不能直接写会话", e.user, `update conversations set title_encrypted='x' where id='` + other + `'`, -1},
		{"不能直接读取消息", e.user, `select * from messages`, -1},
		{"管理员也不能直读聊天", e.admin, `select * from messages`, -1},
		{"超级管理员也不直读全部成员", e.admin, `select * from profiles`, 1},
		{"成员只见自己", e.user, `select * from profiles`, 1},
		{"不能直接新建会话", e.user, `insert into conversations (user_id, model) values ('` + e.user + `','gpt-4.1')`, -1},
		{"不能替他人建会话", e.user, `insert into conversations (user_id, model) values ('` + e.admin + `','gpt-4.1')`, -1},
		{"未开通不能建会话", idle, `insert into conversations (user_id, model) values ('` + idle + `','gpt-4.1')`, -1},
		{"未开通看不到模型", idle, `select * from model_pricing`, 0},
		{"不能直接上传到自己的会话", e.user, `insert into storage.objects (bucket_id,name) values ('chat-attachments','` + e.user + `/` + mine + `/a.png')`, -1},
		{"不能上传到他人目录", e.user, `insert into storage.objects (bucket_id,name) values ('chat-attachments','` + e.admin + `/` + other + `/a.png')`, -1},
		{"不能上传到他人会话", e.user, `insert into storage.objects (bucket_id,name) values ('chat-attachments','` + e.user + `/` + other + `/a.png')`, -1},
	} {
		n, err := as(tc.user, tc.sql)
		if (tc.rows < 0) != (err != nil) || (err == nil && n != tc.rows) {
			t.Errorf("%s: rows=%d err=%v", tc.name, n, err)
		}
	}
}
