package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// serveAuth 模拟 Supabase Auth：建号会触发真实的 handle_new_user。
func (e *env) serveAuth(w http.ResponseWriter, method, path, body string) {
	conn, err := pgx.ConnectConfig(context.Background(), e.conn.Config())
	if err != nil {
		e.t.Error(err)
		return
	}
	defer conn.Close(context.Background())
	var in struct{ Email string }
	json.Unmarshal([]byte(body), &in)
	if id, ok := strings.CutPrefix(path, "/admin/users/"); ok && method == "DELETE" {
		conn.Exec(context.Background(), `delete from auth.users where id = $1`, id)
		return
	}
	id := uuid.NewString()
	if conn.QueryRow(context.Background(), `select id::text from auth.users where email = $1`, in.Email).Scan(&id) != nil {
		if _, err := conn.Exec(context.Background(), `insert into auth.users (id, email) values ($1, $2)`, id, in.Email); err != nil {
			w.WriteHeader(500)
			io.WriteString(w, `{"error_code":"unexpected_failure","msg":"Database error saving new user"}`)
			return
		}
	}
	fmt.Fprintf(w, `{"id":%q,"email":%q,"hashed_token":"tok"}`, id, in.Email)
}

func (e *env) newKey(user string, extra obj) (id, secret string) {
	e.t.Helper()
	body := obj{"name": "测试"}
	for k, v := range extra {
		body[k] = v
	}
	st, out := e.call(user, "POST", "/v1/me/api-keys", body)
	e.want(st == 201, "%d %v", st, out)
	return out["api_key"].(obj)["id"].(string), out["secret"].(string)
}

func (e *env) oa(secret, method, path string, body any) (int, obj, string) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.api.URL+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+secret)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out obj
	json.Unmarshal(raw, &out)
	return res.StatusCode, out, string(raw)
}

func user(content any) []obj { return []obj{{"role": "user", "content": content}} }

func errCode(o obj) any {
	m, _ := o["error"].(obj)
	return m["code"]
}

const claude = "claude-sonnet-4-5"

const anthropicTool = `data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"add"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}

data: {"type":"message_stop"}

`

func TestAPIKeyLifecycle(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	id, sk := e.newKey(e.user, obj{"allowed_models": []string{claude}})
	e.want(strings.HasPrefix(sk, "sk-magpie-") && len(sk) == 74, "%s", sk)
	e.want(e.scalar(`select count(*) from api_keys where key_hint = $1 and encode(key_hash,'escape') not like '%magpie%'`, sk[len(sk)-4:]) == 1, "未按哈希保存")
	_, list := e.call(e.user, "GET", "/v1/me/api-keys", nil)
	js, _ := json.Marshal(list)
	e.want(!strings.Contains(string(js), sk), "列表泄露完整 Key")

	st, ms, _ := e.oa(sk, "GET", "/v1/models", nil)
	e.want(st == 200 && ms["object"] == "list" && len(ms["data"].([]any)) == 1, "%v", ms)
	st, _, _ = e.oa(sk, "GET", "/v1/models/"+claude, nil)
	e.want(st == 200, "%d", st)
	st, app := e.call(e.user, "GET", "/v1/models", nil)
	e.want(st == 200 && len(app["models"].([]any)) == 3, "App 格式被破坏 %v", app)
	st, out, _ := e.oa(sk, "POST", "/v1/chat/completions", obj{"model": "gpt-4.1", "messages": user("hi")})
	e.want(st == 404 && errCode(out) == "model_not_found", "未限制模型 %d %v", st, out)
	// API Key 不能访问账号与管理接口；登录凭证也不能调用兼容接口
	for _, p := range []string{"/v1/me", "/v1/me/api-keys", "/v1/admin/users"} {
		st, _, _ = e.oa(sk, "GET", p, nil)
		e.want(st == 401, "%s 接受了 API Key", p)
	}
	st, _ = e.call(e.user, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi")})
	e.want(st == 401, "%d", st)

	// 他人不能修改或删除
	st, _ = e.call(e.admin, "DELETE", "/v1/me/api-keys/"+id, nil)
	e.want(st == 404, "越权删除 %d", st)
	try := func() int {
		st, _, _ := e.oa(sk, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi")})
		return st
	}
	e.want(try() == 200, "应可用")
	// 管理员停用后本人不能恢复
	st, _ = e.call(e.admin, "PATCH", "/v1/admin/api-keys/"+id, obj{"disabled": true})
	e.want(st == 200 && try() == 401, "管理员停用无效")
	e.call(e.user, "PUT", "/v1/me/api-keys/"+id, obj{"name": "x", "is_active": true})
	e.want(try() == 401, "本人绕过了管理员停用")
	e.call(e.admin, "PATCH", "/v1/admin/api-keys/"+id, obj{"disabled": false})
	e.want(try() == 200, "未恢复")
	e.exec(`update api_keys set expires_at = now() - interval '1 second'`)
	e.want(try() == 401, "过期仍可用")
	e.exec(`update api_keys set expires_at = null`)
	e.exec(`update profiles set is_active = false where id = $1`, e.user)
	e.want(try() == 403, "成员停用后 Key 仍可用")
	e.exec(`update profiles set is_active = true where id = $1`, e.user)
	st, _ = e.call(e.user, "DELETE", "/v1/me/api-keys/"+id, nil)
	e.want(st == 204 && try() == 401, "删除无效")
	e.want(e.scalar(`select count(*) from usage_logs where api_key_name <> '' and api_key_id is null`) == 2, "删除 Key 后账目应保留")
	e.want(e.scalar(`select count(*) from messages`) == 0, "API 对话不应落库")
	_, u := e.call(e.admin, "GET", "/v1/admin/usage", nil)
	row := u["by_api_key"].([]any)[0].(obj)
	e.want(strings.HasPrefix(row["key"].(string), "user@x.com / ") && row["charged_tokens"] == 150.0, "%v", row)
}

func TestAPILimits(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	call := func(sk string) (int, any) {
		st, out, _ := e.oa(sk, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi")})
		return st, errCode(out)
	}
	_, sk := e.newKey(e.user, obj{"monthly_token_limit": 100})
	st, _ := call(sk) // 额度内可发最后一条，实际用掉 150
	e.want(st == 200, "%d", st)
	st, code := call(sk)
	e.want(st == 429 && code == "insufficient_quota", "单 Key 额度无效 %d %v", st, code)
	_, sk2 := e.newKey(e.user, obj{"rpm_limit": 1})
	st, _ = call(sk2)
	e.want(st == 200, "%d", st)
	st, code = call(sk2)
	e.want(st == 429 && code == "rate_limit_exceeded", "RPM 无效 %d %v", st, code)
	e.want(e.scalar(`select tokens_used_month from profiles where id = $1`, e.user) == 300, "未计入成员额度")
	e.exec(`update profiles set monthly_token_limit = 300 where id = $1`, e.user)
	_, sk3 := e.newKey(e.user, nil)
	st, code = call(sk3)
	e.want(st == 429 && code == "insufficient_quota", "成员额度无效 %d %v", st, code)
}

func TestAPIErrorsAndDisconnect(t *testing.T) {
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	_, sk := e.newKey(e.user, nil)
	for _, stream := range []bool{false, true} {
		e.on("k1", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"bad temperature"}}`)
		})
		st, out, raw := e.oa(sk, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi"), "stream": stream})
		e.want(st == 400 && errCode(out) == "upstream_rejected", "stream=%v %d %s", stream, st, raw)
	}
	for name, body := range map[string]obj{
		"远程图片":   {"model": claude, "messages": user([]obj{{"type": "image_url", "image_url": obj{"url": "http://169.254.169.254/"}}})},
		"伪造图片":   {"model": claude, "messages": user([]obj{{"type": "image_url", "image_url": obj{"url": "data:image/png;base64,PGh0bWw+"}}})},
		"n":      {"model": claude, "messages": user("hi"), "n": 2},
		"空消息":    {"model": claude, "messages": []obj{}},
		"孤立工具结果": {"model": claude, "messages": []obj{{"role": "tool", "tool_call_id": "x", "content": "1"}}},
	} {
		st, out, _ := e.oa(sk, "POST", "/v1/chat/completions", body)
		e.want(st == 400 && errCode(out) == "invalid_request", "%s: %d %v", name, st, out)
	}
	st, out, _ := e.oa(sk, "GET", "/v1/nope", nil)
	e.want(st == 404 && errCode(out) == "not_found", "%d %v", st, out)

	// 中途失败：流内返回错误并按已生成内容计费
	e.on("k1", func(w http.ResponseWriter, _ string) { io.WriteString(w, msgStart(10)+delta("半截")) })
	_, _, raw := e.oa(sk, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi"), "stream": true})
	e.want(strings.Contains(raw, "半截") && strings.Contains(raw, `"code":"upstream_error"`) && !strings.Contains(raw, `"finish_reason":"stop"`), "%s", raw)
	e.want(e.scalar(`select count(*) from usage_logs where is_estimated and input_tokens = 10`) == 1, "中断未计费")

	// 调用方断开：立即停止上游并入账
	e.addKey("anthropic", "b", "k2", 2) // 上一步的失败已让 k1 冷却
	stopped := make(chan struct{})
	e.on("k2", func(w http.ResponseWriter, _ string) {
		io.WriteString(w, msgStart(20)+delta("开始"))
		w.(http.Flusher).Flush()
		for range 200 {
			time.Sleep(25 * time.Millisecond)
			if _, err := io.WriteString(w, delta("x")); err != nil {
				break
			}
			w.(http.Flusher).Flush()
		}
		close(stopped)
	})
	ctx, cancel := context.WithCancel(context.Background())
	b, _ := json.Marshal(obj{"model": claude, "messages": user("hi"), "stream": true})
	req, _ := http.NewRequestWithContext(ctx, "POST", e.api.URL+"/v1/chat/completions", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+sk)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Read(make([]byte, 10))
	start := time.Now()
	cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("断开后上游仍在运行")
	}
	e.want(time.Since(start) < 3*time.Second, "断开后上游仍在运行")
	e.srv.runs.wg.Wait()
	e.want(e.scalar(`select count(*) from chat_requests where status = 'cancelled'`) == 1 &&
		e.scalar(`select count(*) from usage_logs where is_estimated and input_tokens = 20`) == 1, "断开未入账")
}

func TestAPITranslation(t *testing.T) {
	e := setup(t)
	for _, p := range []string{"anthropic", "openai", "google"} {
		e.addKey(p, "a", "k-"+p, 1)
	}
	_, sk := e.newKey(e.user, nil)
	img := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(png))
	tools := []obj{{"type": "function", "function": obj{"name": "add", "parameters": obj{"type": "object", "additionalProperties": false}}}}
	history := []obj{
		{"role": "system", "content": "SYS"},
		{"role": "user", "content": []obj{{"type": "text", "text": "看图"}, {"type": "image_url", "image_url": obj{"url": img}}}},
		{"role": "assistant", "content": nil, "tool_calls": []obj{
			{"id": "functions.add:0", "type": "function", "function": obj{"name": "add", "arguments": `{"a":1}`}},
			{"id": "c2", "type": "function", "function": obj{"name": "add", "arguments": ""}}}},
		{"role": "tool", "tool_call_id": "functions.add:0", "content": "R1"},
		{"role": "tool", "tool_call_id": "c2", "content": []obj{{"type": "text", "text": "R2"}}},
	}
	for model, wants := range map[string][]string{
		claude:           {`"system":"SYS"`, `"temperature":1`, `"stop_sequences":["END"]`, `"tool_choice":{"name":"add","type":"tool"}`, `"tool_use_id":"call_`, `"media_type":"image/png"`},
		"gpt-4.1":        {`"stop":["END"]`, `"temperature":1.5`, `"tool_choice":{"function":{"name":"add"},"type":"function"}`, `"role":"tool"`, `"image_url"`},
		"gemini-2.5-pro": {`"stopSequences":["END"]`, `"temperature":1.5`, `"allowedFunctionNames":["add"]`, `"parametersJsonSchema"`, `"functionResponse"`, `"inlineData"`},
	} {
		body := obj{"model": model, "messages": history, "tools": tools, "tool_choice": obj{"type": "function", "function": obj{"name": "add"}},
			"temperature": 1.5, "stop": "END", "max_tokens": 77}
		if model == "gpt-4.1" {
			e.on("k-openai", func(w http.ResponseWriter, _ string) {
				io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
			})
		}
		st, out, raw := e.oa(sk, "POST", "/v1/chat/completions", body)
		e.want(st == 200 && out["model"] == model, "%s: %d %s", model, st, raw)
		up := e.lastBody()
		for _, w := range append(wants, "R1", "R2", "77") {
			e.want(strings.Contains(up, w), "%s 上游请求缺少 %s\n%s", model, w, up)
		}
		e.want(!strings.Contains(up, "functions.add:0"), "%s: 非法调用 ID 未转换", model)
	}
	// Gemini 签名经由调用 ID 找回
	e.on("k-google", func(w http.ResponseWriter, _ string) {
		io.WriteString(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"add","args":{}},"thoughtSignature":"SIG-1"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`+"\n\n")
	})
	ask := []obj{{"role": "user", "content": "加"}}
	_, out, _ := e.oa(sk, "POST", "/v1/chat/completions", obj{"model": "gemini-2.5-pro", "messages": ask, "tools": tools})
	msg := out["choices"].([]any)[0].(obj)
	e.want(msg["finish_reason"] == "tool_calls", "%v", out)
	call := msg["message"].(obj)
	id := call["tool_calls"].([]any)[0].(obj)["id"]
	e.oa(sk, "POST", "/v1/chat/completions", obj{"model": "gemini-2.5-pro", "tools": tools,
		"messages": append(ask, call, obj{"role": "tool", "tool_call_id": id, "content": "3"})})
	e.want(strings.Contains(e.lastBody(), "SIG-1"), "签名丢失 %s", e.lastBody())
}

// 用官方 SDK 验证协议。需要在 testdata/sdk 执行过 npm ci，否则跳过。
func TestOpenAISDK(t *testing.T) {
	if _, err := os.Stat("testdata/sdk/node_modules/openai"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI 中必须安装 OpenAI SDK")
		}
		t.Skip("未安装 OpenAI SDK")
	}
	e := setup(t)
	e.addKey("anthropic", "a", "k1", 1)
	e.on("k1", func(w http.ResponseWriter, body string) {
		if strings.Contains(body, `"tools"`) && !strings.Contains(body, "tool_result") {
			io.WriteString(w, anthropicTool)
			return
		}
		io.WriteString(w, anthropic("你好，世界", 100, 50))
	})
	_, sk := e.newKey(e.user, nil)
	cmd := exec.Command("node", "test.mjs")
	cmd.Dir = "testdata/sdk"
	cmd.Env = append(os.Environ(), "OPENAI_BASE_URL="+e.api.URL+"/v1", "OPENAI_API_KEY="+sk)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestSignupAndInvitations(t *testing.T) {
	e := setup(t)
	signup := func(email string) error {
		_, err := e.conn.Exec(context.Background(), `insert into auth.users (id, email) values ($1, $2)`, uuid.NewString(), email)
		return err
	}
	st, _ := e.call(e.user, "PATCH", "/v1/admin/settings", obj{"public_signup": true})
	e.want(st == 403, "普通成员可改设置")
	st, _ = e.call(e.admin, "PATCH", "/v1/admin/settings", obj{"public_signup": false})
	e.want(st == 200, "%d", st)
	err := signup("stranger@x.com")
	e.want(err != nil && strings.Contains(err.Error(), "signup_disabled"), "关闭后仍可注册: %v", err)

	inv := func(email string, extra obj) (int, obj) {
		b := obj{"email": email, "role": "member", "monthly_token_limit": 1234}
		for k, v := range extra {
			b[k] = v
		}
		return e.call(e.admin, "POST", "/v1/admin/invitations", b)
	}
	st, out := inv(" New@X.com ", nil)
	e.want(st == 201 && out["token_hash"] == "tok", "%d %v", st, out)
	e.want(e.scalar(`select count(*) from profiles where email='new@x.com' and is_active and monthly_token_limit=1234`) == 1, "受邀成员未自动开通")
	e.want(signup("new2@x.com") != nil, "邀请窗口影响了其他邮箱")
	st, _ = inv("new@x.com", obj{"role": "admin"})
	e.want(st == 400, "邀请接口不得授予完整 admin: %d", st)
	st, _ = inv("new@x.com", nil)
	e.want(st == 201 && e.scalar(`select count(*) from profiles where email='new@x.com' and role='member'`) == 1, "未接受的成员邀请应可重发")
	st, out = inv("user@x.com", nil)
	e.want(st == 409, "自行注册的账号不能被邀请覆盖 %d %v", st, out)
	st, _ = inv("not-an-email", nil)
	e.want(st == 400, "%d", st)

	st, _ = e.call(e.admin, "DELETE", "/v1/admin/invitations/new@x.com", nil)
	e.want(st == 204 && e.scalar(`select count(*) from profiles where email='new@x.com'`) == 0, "撤销无效 %d", st)
	inv("done@x.com", nil)
	e.exec(`update auth.users set email_confirmed_at = now() where email = 'done@x.com'`)
	st, _ = e.call(e.admin, "DELETE", "/v1/admin/invitations/done@x.com", nil)
	e.want(st == 404, "不能通过撤销删除已激活成员 %d", st)
	st, _ = inv("done@x.com", nil)
	e.want(st == 409, "已激活成员不能再次邀请 %d", st)

	e.call(e.admin, "PATCH", "/v1/admin/settings", obj{"public_signup": true})
	e.want(signup("stranger@x.com") == nil && e.scalar(`select count(*) from profiles where email='stranger@x.com' and not is_active`) == 1, "公开注册应默认未开通")

	// 空系统允许首个账号注册
	e.exec(`update app_settings set public_signup = false`)
	e.exec(`delete from auth.users`)
	e.want(signup("first@x.com") == nil, "首个账号无法注册")
	e.want(signup("second@x.com") != nil, "只应放行首个账号")
}

func TestAuditExportAndSite(t *testing.T) {
	e := setup(t)
	id := e.addKey("anthropic", "a", "k1", 1)
	_, sk := e.newKey(e.user, obj{"name": "=1+1"})
	e.oa(sk, "POST", "/v1/chat/completions", obj{"model": claude, "messages": user("hi")})
	e.call(e.admin, "PATCH", "/v1/admin/keys/"+id, obj{"proxy_url": "http://u:hunter2@p.com", "weight": 5})

	st, _ := e.call(e.user, "GET", "/v1/admin/audit-logs", nil)
	e.want(st == 403, "%d", st)
	_, out := e.call(e.admin, "GET", "/v1/admin/audit-logs", nil)
	js, _ := json.Marshal(out)
	e.want(len(out["logs"].([]any)) == 2 && strings.Contains(string(js), `"weight":5`), "%s", js)
	e.want(!strings.Contains(string(js), "hunter2") && !strings.Contains(string(js), "k1"), "日志泄露密钥 %s", js)

	res := e.do(context.Background(), e.admin, "GET", "/v1/admin/usage/export", nil)
	raw, _ := io.ReadAll(res.Body)
	e.want(strings.Contains(string(raw), "user@x.com,'=1+1,anthropic,"+claude), "%s", raw)

	// 新表对客户端角色完全不可见
	for _, tb := range []string{"app_settings", "invitations", "api_keys", "audit_logs"} {
		tx, _ := e.conn.Begin(context.Background())
		tx.Exec(context.Background(), `set local role authenticated`)
		_, err := tx.Exec(context.Background(), `select * from `+tb)
		tx.Rollback(context.Background())
		e.want(err != nil, "%s 对客户端可读", tb)
	}
	get := func(p string) (*http.Response, string) {
		res, err := http.Get(e.api.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	res, body := get("/site/config")
	e.want(res.StatusCode == 200 && !strings.Contains(body, "svc"), "%s", body)
	res, body = get("/console/keys")
	want := 404 // 未构建官网时
	if _, err := os.Stat("../../web/static/index.html"); err == nil {
		want = 200
	}
	e.want(res.StatusCode == want, "%d %s", res.StatusCode, body)
	e.want(strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'"), "缺少 CSP")
	res, _ = get("/assets/../../go.mod")
	e.want(res.StatusCode != 200 || strings.Contains(res.Header.Get("Content-Type"), "html"), "路径穿越")

	req, _ := http.NewRequest("OPTIONS", e.api.URL+"/v1/chat/completions", nil)
	req.Header.Set("Origin", "https://web.example")
	req.Header.Set("Access-Control-Request-Headers", "x-stainless-os")
	r2, _ := http.DefaultClient.Do(req)
	e.want(r2.Header.Get("Access-Control-Allow-Origin") == "*" && r2.Header.Get("Access-Control-Allow-Headers") == "x-stainless-os", "%v", r2.Header)
	req.URL.Path = "/v1/me/api-keys"
	r2, _ = http.DefaultClient.Do(req)
	e.want(r2.Header.Get("Access-Control-Allow-Origin") == "", "账号接口不应放开跨域")
}
