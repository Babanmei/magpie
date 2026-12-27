# 团队级多模型 AI 网关与中间件开发文档

**技术栈**：Supabase（Auth / PostgreSQL / RLS / Storage） + Go（Gin + `pgx`） + Flutter（跨端 Client）  
**适用场景**：10 人左右团队，统一对接 **Anthropic (Claude)、OpenAI (GPT)、Google (Gemini)** 等多家大模型 API；客户端完全屏蔽底层协议差异，只需选择模型即可；后端维护多 Key 池、轮询与冷却、会话隔离、精确 Token 计费，并支持文本/图片/PDF 多模态与可选的客户端本地文件工具调用（Tool Use）。

---

## 0. 快速开始

| 目录 | 内容 |
| :--- | :--- |
| `supabase/` | 数据库迁移、示例模型、测试桩 |
| `ai-gateway/` | Go 网关，含 OpenAI 兼容接口；`web/` 是官网与管理后台，编译进同一个程序 |
| `app/` | Flutter 客户端 |
| `deploy/` | Docker Compose 与 Nginx 配置 |

1. **数据库**：按 2.4 节执行迁移；生产前先备份并确认历史聊天清理范围。
2. **首个超级管理员**：在网关环境变量中设置 `OWNER_EMAIL=你的邮箱`。系统里还没有成员时允许注册；在官网或客户端注册并完成邮箱验证后，在 SQL Editor 执行：
   ```sql
   update public.profiles set is_active = true where email = '你的邮箱';
   ```
   完整 admin 仅由 `OWNER_EMAIL` 身份授予，数据库中的 legacy `role='admin'` 不再授权。之后的成员由超级管理员在后台“成员与邀请”页邀请或开通；公开注册默认关闭，可在同一页打开。
3. **网关**：
   ```bash
   cd ai-gateway
   cp .env.example .env            # 按注释填写
   (cd web && npm ci && npm run build)   # 构建官网，需要 Node 22；跳过则只有接口可用
   set -a; . ./.env; set +a
   go run ./cmd/server
   ```
4. **客户端**：
   ```bash
   cd app
   flutter create . --platforms=macos,windows,linux,android,ios   # 首次：生成原生工程，不会覆盖已有代码
   cp env.example.json env.json                                   # 填写 publishable key 与网关地址
   flutter run --dart-define-from-file=env.json
   ```
   - macOS 需在两个 `*.entitlements` 中加入 `com.apple.security.network.client` 和 `com.apple.security.files.user-selected.read-write`。
   - Web 需把页面来源加入网关的 `ALLOWED_ORIGINS`，例如 `flutter run -d chrome --web-port 3000` 对应 `http://localhost:3000`。
   打开 `http://localhost:8080` 即是官网。官网登录需要填写 `SUPABASE_PUBLISHABLE_KEY`。改前端时可另开终端运行 `cd web && npm run dev`，接口会转发到 8080 端口。
5. 超级管理员登录后，在后台“厂商 Key”页录入 Key，即可开始对话。
6. **接入其他软件**：在官网“我的 API Key”创建 Key，Base URL 填 `https://你的域名/v1`。各软件的填法见官网 `/docs`。

**测试**：`cd ai-gateway && TEST_DATABASE_URL=postgres://... go test ./...`（需要可建库的 PostgreSQL 17，不设置则跳过端到端测试；OpenAI SDK 测试需先在 `internal/handler/testdata/sdk` 执行 `npm ci`）；`cd app && flutter test`。

设计审核中发现的问题与修订见 [docs/design-review.md](docs/design-review.md)。

---

## 1. 整体架构与职责划分

```text
[Flutter Client (iOS / Android / Desktop / Web)]
  ├── 1. 登录与 Token 刷新：仅使用 supabase_flutter 直连 Supabase Auth
  ├── 2. 统一模型选择：启动时拉取 GET /v1/models，切模型仅更新会话的 model 字段
  ├── 3. 上传图片 / PDF：经网关上传，由网关加密后写入私有 Storage
  ├── 4. 会话、消息、附件和钱包：全部经网关访问，不直连聊天表或 Storage
  ├── 5. 发起对话请求：携带 Supabase JWT 请求 Go 网关 (统一 SSE 事件流)
  └── 6. (可选) 本地文件执行器：仅在授权工作区目录内执行 read/write/list 工具调用
            │
            ▼  HTTPS / SSE (统一事件: start / delta / tool_call / done / error)
[Go 多模型网关中间件 (Gin + pgx/v5)]
  ├── JWT 鉴权：JWKS（ES256/RS256）或旧版 HS256，提取 auth.uid() 作为 user_id
  ├── 配额与归属校验：检查 is_active、剩余额度（含进行中请求的预占）、conversation 归属权
  ├── 模型注册与路由：查 model_pricing 确定 provider 与能力边界
  ├── Provider Adapter 层 (统一 LLMProvider 接口)
  │     ├── AnthropicAdapter  ──▶ Claude Messages API
  │     ├── OpenAIAdapter     ──▶ OpenAI Responses / Chat Completions API
  │     └── GeminiAdapter     ──▶ Google Gemini API
  ├── 多 Key 池与容错 (provider_keys)：权重/轮询选 Key、独立代理、429/401 自动冷却切换
  └── 事务记账：流结束写入 assistant 消息、usage_logs (记录 user + model + key_id) 并累加配额
            │
            ├──▶ [Supabase PostgreSQL + Storage]
            └──▶ [Anthropic / OpenAI / Google API]
```

### 核心安全原则
1. **Key 绝不下发客户端**：所有厂商的 API Key 与 Supabase `SERVICE_ROLE_KEY` 仅保存在后端；数据库中的 `provider_keys.api_key_encrypted` 使用 AES-GCM 加密存储。
2. **计账权收归服务端**：客户端不可写 `usage_logs` 或修改 `profiles.tokens_used_month`，所有 Token 消耗均以各厂商 API 响应的 `usage` 为准。
3. **默认最小权限**：所有业务表开启 RLS 并显式收回默认 GRANT；`provider_keys` 对任何客户端角色都不可见。
4. **默认不开通**：新注册账号 `is_active = false`，管理员开通后才能使用。
5. **聊天内容私有**：超级管理员只能通过网关看用量流水，不能通过客户端读取成员的聊天内容。
6. **不信任客户端输入**：网关连接会绕过 RLS，因此附件路径、会话归属、工具调用 ID 都在服务端逐一校验。
7. **聊天内容与附件加密**：会话标题/系统提示、消息正文/附件/工具调用和结果使用 AES-GCM 密文；数据库明文字段清空，附件由网关加密后写入 Storage。
8. **上游错误脱敏**：贡献 Key 只保存固定的错误类别和 HTTP 状态，原始厂商报文既不持久化也不返回给客户端。
9. **限定贡献者**：Web “我要贡献 Tokens”只创建、编辑和删除 `owner_id = 当前用户` 的 Key；首次贡献把 `member` 自动变为 `contributor`，不能获得全站管理权限。
10. **完整 admin 唯一**：只有 `OWNER_EMAIL` 指定的超级管理员可访问 `/admin/*`；直接 Supabase 客户端没有 admin 全表读权，贡献者的成员/Token/费用统计只通过网关按本人 Key 聚合返回。

---

## 2. 第一步：Supabase 数据库与存储配置

以 `supabase/migrations/` 中的文件为唯一来源，此处只说明设计。

### 2.1 数据表（`*_schema.sql`）

| 表 | 说明 |
| :--- | :--- |
| `profiles` | 成员档案、配额与 RMB 余额。`role` 支持 `member` / `contributor` 及 legacy `admin` 标签，但完整权限只由 `OWNER_EMAIL` 身份授予；`tokens_used_month` 只对 `billing_month` 有效，跨月由网关惰性重置 |
| `model_pricing` | 模型、能力、上下文窗口与人民币定价。四项 CNY 价格必须显式填写才能调用；旧 USD 字段只保留历史账单 |
| `provider_keys` | 加密的平台 Key / 贡献者 Key。贡献者只能管理本人 `owner_id` 的 Key、允许模型和月 Token 上限；分成比例及代理地址由完整管理员维护 |
| `conversations` | 加密会话；`title_encrypted` / `system_prompt_encrypted` 保存密文，旧明文字段清空 |
| `messages` | 加密的统一消息结构。按 `seq` 排序；正文、附件、工具调用和结果均有独立密文字段 |
| `chat_requests` | 每次生成一行，同时充当幂等键、会话互斥锁、Token 与 RMB 预占 |
| `payment_orders` | 总管理员手动创建的微信 RMB mock 订单，不接真实支付或回调 |
| `wallet_transactions` | 充值、用量扣款和人工调整台账，请求/订单唯一索引防止重复入账 |
| `revenue_shares` | 按账月保存贡献 Key 的待结算 / 已结算分成快照 |
| `app_settings` | 全局设置，目前只有公开注册开关 |
| `invitations` | 邀请记录：预设角色与额度，接受后自动开通 |
| `api_keys` | 成员的 API Key，只存 SHA-256 与末 4 位；可限制模型、月 Token、每分钟请求数和有效期 |
| `audit_logs` | 管理员操作日志，不含密钥 |
| `usage_logs` | 计费流水。`request_id` 唯一，不会重复记账；成员、Key 或会话删除后账目仍保留，新请求记录 RMB 分 |

**计费口径**
- 四类 Token 互不重叠：`input_tokens` 不含缓存命中和缓存写入。
- 计费 Token = ⌈四类之和 × `credit_multiplier`⌉，从 `monthly_token_limit` 中扣除。
- 新请求成本 = ⌈Σ(各类 Token × CNY单价) / 1,000,000⌉ 人民币分；单价单位是“分 / 1M Token”。
- 四项价格必须由管理员显式提供，NULL 或未完成配置的模型不能调用；不根据 USD 价格猜测或默认换算。
- 旧 `cost_micro_usd` 只用于历史账单，新请求写入 `charge_cny_fen`，分成按快照的 `revenue_share_bp` 计算；历史费用不按汇率回填 CNY。
- 账期按 UTC 自然月划分；进行中的请求预占 RMB，结算时超出可用余额会拒绝，不产生负余额。

### 2.2 行级安全（`*_rls.sql`）

| 表 | 客户端权限 |
| :--- | :--- |
| `profiles` | 只读自己；只能改自己的 `display_name`，完整管理经网关访问 |
| `model_pricing` | 已开通成员读启用的模型 |
| `provider_keys`、`app_settings`、`invitations`、`api_keys`、`audit_logs` | 无，只由网关访问 |
| `conversations`、`messages` | 已向 `anon` / `authenticated` 收回直接表权限；只能经网关按本人归属访问 |
| `chat_requests` | 保留既有本人只读 RLS；Flutter 通过网关的 running 状态接口使用 |
| `usage_logs` | 只读自己；贡献者的跨用户聚合统计只能经网关按本人 Key 返回，迁移不删除历史账单 |
| `payment_orders`、`wallet_transactions`、`revenue_shares` | 无客户端直接权限，只由网关访问 |

### 2.3 附件存储（`*_storage.sql`）

私有桶 `chat-attachments`，单文件上限 20MB，只接受 PNG / JPEG / WebP / PDF（三家厂商的交集）。路径为 `{user_id}/{conversation_id}/{filename}`，两级都会校验归属。客户端不直接操作 Storage；网关使用 service role，并以附件路径为 AAD 加密写入，读取时解密并校验真实文件类型。

### 2.4 执行迁移

```bash
supabase link --project-ref <project-ref>
supabase db push
psql "$DATABASE_URL" -f supabase/seed.sql   # 示例模型，价格请自行核对
```

也可以在 SQL Editor 中按文件名顺序依次执行。

> **迁移前请先备份并确认清理范围**：`20261226000000_wallet_contributors_secure_content.sql` 会清除历史 `conversations` / `messages`、聊天附件及工具内容，并清空历史 `provider_keys.last_error`；账号、贡献 Key、成员 API Key、`chat_requests` 和 `usage_logs` 账单保留，账单中的会话/消息外键会置空。该迁移只应按 Supabase 迁移流程执行一次，不要在生产库上重复执行或重复 seed。
>
> `20261227000000_super_admin_only.sql` 会收回直接客户端的 admin RLS 旁路，并将 admin 邀请记录降为 member；`20261227000001_contributor_role.sql` 只扩展 `profiles.role` 的校验以支持 contributor。两条迁移也应按正常迁移流程备份并执行一次，不要手动重复应用。

**注册控制**由 `handle_new_user()` 触发器执行：开关关闭时，只有受邀邮箱能创建账号，直接调用 Supabase 注册接口也会被拒绝。因此 Supabase 自带的“Allow new users to sign up”需保持开启，否则后台的开关打开后也无法注册。

**邮件**：把 Site URL 设为官网地址，并把 `https://你的域名/**` 加入 Redirect URLs。Supabase 自带的邮件服务限额很低，正式使用请配置自己的 SMTP。没有 SMTP 时，可以在后台生成邀请链接自行转发。

---

## 3. 第二步：Go 多模型网关开发

### 3.1 推荐目录结构

```text
ai-gateway/
├── cmd/server/main.go            # 入口与路由注册
├── internal/
│   ├── config/config.go          # 环境变量加载
│   ├── crypto/aes.go             # provider_keys AES-GCM 加解密
│   ├── middleware/auth.go        # Supabase JWT 验签中间件
│   ├── db/store.go               # 成员、模型、Key、用量查询
│   ├── db/chat.go                # 生成的开始 / 结束事务、历史整理、计费
│   ├── db/secure.go              # 加密会话、消息与附件元数据
│   ├── db/wallet.go              # RMB 钱包、贡献 Key、分成与 mock 订单
│   ├── keypool/pool.go           # 多 Key 池缓存、轮询/权重选择、429 自动冷却
│   ├── llm/
│   │   ├── provider.go           # 统一类型与 LLMProvider 接口定义
│   │   ├── transport.go          # HTTP / SSE / 错误分类公共逻辑
│   │   ├── tools.go              # 允许启用的客户端本地工具
│   │   ├── anthropic.go          # Claude Messages API 适配器
│   │   ├── openai.go             # OpenAI API 适配器
│   │   └── gemini.go             # Google Gemini API 适配器
│   ├── gotrue/client.go         # Supabase Auth 管理接口：邀请成员
│   ├── storage/supabase.go       # 拉取私有桶附件并转 Base64
│   └── handler/
│       ├── models.go             # GET /v1/models
│       ├── chat.go               # POST /v1/chat/stream
│       ├── admin.go              # 用量、Key 池、成员、模型管理接口
│       ├── account.go            # 本人 API Key、注册开关、邀请、操作日志、CSV 导出
│       ├── apiauth.go            # API Key 鉴权与每分钟限制
│       ├── openai.go / openai_parse.go   # /v1/chat/completions 与 /v1/models
│       └── responses.go          # /v1/responses
├── web/                          # 官网与管理后台（React + Vite），构建到 web/static 后由 embed.go 内嵌
├── .env.example
├── go.mod
└── Dockerfile
```

### 3.2 环境变量配置（`.env.example`）

完整说明见 [`ai-gateway/.env.example`](ai-gateway/.env.example)。必填：`KEY_ENCRYPTION_MASTER_KEY`、`SUPABASE_URL`、`SUPABASE_SERVICE_ROLE_KEY`、`DATABASE_URL`。

- 主密钥用 `openssl rand -base64 32` 生成并妥善备份，同时用于厂商 Key、会话内容和附件加密；丢失或更换后，已加密的数据将无法解密。
- `DATABASE_URL` 使用 Session pooler：Supabase 直连地址默认只有 IPv6。

### 3.3 统一协议抽象层（`internal/llm/provider.go`）

所有厂商的请求与流式响应都在服务端归一化为同一套内部结构，确保 Flutter 客户端零感知：

接口定义见 [`provider.go`](ai-gateway/internal/llm/provider.go)：

```go
type LLMProvider interface {
	Name() string
	StreamChat(ctx context.Context, key ProviderKey, req ChatRequest, onEvent func(StreamEvent)) error
}
```

- 失败只通过返回值 `*UpstreamError` 表达，带有错误类别（`auth` / `quota` / `rate_limit` / `server` / `request`）和 HTTP 状态，由此决定冷却与重试；原始厂商报文只留在进程内用于分类，`Error()` 和对外响应均不包含它。
- `usage` 事件只在服务端内部使用，结果随 `done` 下发。
- 流在厂商规定的结束标志之前断开，一律视为失败，不会当成正常完成。

### 3.4 多 Key 池与故障转移逻辑（`internal/keypool/pool.go`）

1. **启动加载与热刷新**：启动时从 `provider_keys` 读取 `status = 'active'` 的 Key，用 `KEY_ENCRYPTION_MASTER_KEY` 解密到内存；每 60 秒或管理员调用刷新接口时重新同步。
2. **选 Key 策略（`Pick(provider, model, excludeIDs)`）**：
   - 平台 Key 服务对应厂商全部模型；贡献者 Key 只服务显式允许的模型，并接受数据库侧二次白名单校验。
   - 过滤掉 `cooldown_until > now()` 或已在 `excludeIDs` 中的 Key。
   - 按 `priority` 升序分组，在最高可用优先级内按 `weight` 做加权轮询。
3. **冷却**

| 错误 | 处理 |
| :--- | :--- |
| `429` | 按 `Retry-After`，否则 `KEY_COOLDOWN_SECONDS` |
| `401` / `403`、Gemini 的 `API_KEY_INVALID` | 冷却 1 小时 |
| 余额耗尽 | 标记 `exhausted`，需管理员恢复 |
| `5xx`、网络错误 | 冷却 10 秒 |
| 其他 `4xx` | 请求本身有误：不冷却、不换 Key |

4. **重试**：在下发任何 `delta` **或 `tool_call`** 之前失败，自动换 Key 重试，最多 3 次；之后失败则下发 `error` 并保存已生成内容。
5. **RPM**：`rpm_limit` 在内存中按滑动窗口执行，Key 池状态只在单实例内有效。

### 3.5 生成的生命周期

1. **开始（一个事务）**：锁定成员 → 检查额度 → 锁定会话 → 写入用户消息 → 预占额度。同一会话同时只能有一个生成。
2. **生成**：与 HTTP 连接解耦。客户端断线后服务端继续生成并落库；主动停止需调用 cancel 接口。
3. **结束（一个事务）**：写入回复、流水、累加额度、释放预占。厂商未返回最终用量时按已知值与估算值入账，并标记 `is_estimated`。
4. **无输出即失败**：撤回本次输入（`rolled_back: true`），客户端把内容放回输入框。

**历史裁剪**：取最近 `MAX_HISTORY_MESSAGES` 条，至少包含当前这一轮，且从 user 消息开始；超出模型上下文时按整轮丢弃最早的内容。

### 3.6 三家适配器必须兜住的协议差异

| 差异项 | 后端 Adapter 统一处理方式 |
| :--- | :--- |
| **流式事件格式** | Anthropic（`message_start` / `content_block_delta` / `message_delta`）、OpenAI、Gemini 各自解析，统一输出 `StreamEvent{Type: EventTextDelta / EventToolCall / EventUsage}`。 |
| **参数与能力过滤** | 新附件不受支持时返回 `400`；历史中不受支持的附件降级为文字说明；模型不支持工具时忽略工具声明。 |
| **跨模型切换历史** | 数据库 `messages` 始终存统一内部结构；会话中从 Claude 切到 GPT 再切到 Gemini 时，由当前目标 Adapter 重新渲染为目标厂商格式。工具调用 ID 由网关统一生成；Gemini 的 `thoughtSignature` 存于 `tool_calls[].provider_meta`，只回传给 Google。 |
| **Token 计费对齐** | OpenAI / Gemini 的输入数包含缓存命中，需先扣除；Gemini 的思考 Token 计入输出。统一提取 `input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_creation_tokens`，按显式配置的 CNY 价格计算 `charge_cny_fen` 落库 `usage_logs`。 |

---

### 3.7 对外接口契约（供 Flutter 调用）

| 方法 | 路径 | 鉴权 | 说明 |
| :--- | :--- | :--- | :--- |
| `GET` | `/health` | 无 | 健康检查 |
| `GET` | `/v1/models` | Bearer JWT 或 API Key | JWT 返回能力标签与倍率；API Key 返回 OpenAI 格式 |
| `POST` | `/v1/chat/completions`、`/v1/responses` | API Key | OpenAI 兼容接口，见 3.8 |
| `POST` | `/v1/chat/stream` | Bearer JWT | 发送消息（可指定 `model`、附件、`tool_results`）并接收统一 SSE 流 |
| `POST` | `/v1/chat/requests/:id/cancel` | Bearer JWT | 停止生成，已生成部分会保存并计费 |
| `GET` | `/v1/me` | Bearer JWT | 本人档案；未开通用户也可读取，其他接口仍要求已开通 |
| `GET` / `POST` / `PUT` / `DELETE` | `/v1/me/api-keys[/:id]` | Bearer JWT | 管理本人的 API Key，完整 Key 只在创建时返回一次 |
| `GET` | `/v1/me/usage` | Bearer JWT | 获取本人当月总消耗及按模型分布 |
| `GET` | `/v1/me/wallet` | Bearer JWT | RMB 可用/已结算余额、预占与钱包流水 |
| `GET` / `POST` | `/v1/me/contributions` | Bearer JWT | 查看本人 Key、本月 `users` 和跨账月 `total_users`（成员累计 Token/费用），或创建本人贡献 Key |
| `PATCH` / `DELETE` | `/v1/me/contributions/:id` | Bearer JWT | 仅管理 `owner_id = 本人` 的 Key；不能修改他人 Key 或全站字段 |
| `GET` / `POST` | `/v1/conversations` | Bearer JWT | 列出或创建加密会话（创建时模型必须已配置价格） |
| `GET` | `/v1/conversations/:id/messages` | Bearer JWT | 读取本人会话的解密消息 |
| `GET` | `/v1/conversations/:id/running` | Bearer JWT | 查询本人会话是否仍在生成 |
| `PATCH` / `DELETE` | `/v1/conversations/:id` | Bearer JWT | 更新标题/模型/系统提示或删除会话及附件 |
| `POST` | `/v1/conversations/:id/attachments` | Bearer JWT | 上传并加密附件，仅接受图片/PDF |
| `GET` | `/v1/admin/usage?month=YYYY-MM` | Bearer JWT (`OWNER_EMAIL`) | 按成员、模型、Provider 汇总全队用量与成本 |
| `GET` | `/v1/admin/contributions`、`/v1/admin/revenue` | Bearer JWT (`OWNER_EMAIL`) | 查看全部贡献 Key 和按月分成汇总 |
| `POST` | `/v1/admin/revenue/settle` | Bearer JWT (`OWNER_EMAIL`) | 将已结束账月的 pending 分成标记为已结算，不伪造转账 |
| `GET` / `POST` | `/v1/admin/payments` | Bearer JWT (`OWNER_EMAIL`) | 查看或新建微信 RMB mock 订单 |
| `POST` | `/v1/admin/payments/:id/complete`、`/cancel` | Bearer JWT (`OWNER_EMAIL`) | 手动完成幂等入账或取消 mock 订单 |
| `POST` | `/v1/admin/keys` | Bearer JWT (`OWNER_EMAIL`) | 新增/加密写入某厂商 API Key 并刷新内存 Key 池 |
| `GET` | `/v1/admin/keys` | Bearer JWT (`OWNER_EMAIL`) | Key 列表与冷却状态，不含密钥 |
| `PATCH` | `/v1/admin/keys/:id` | Bearer JWT (`OWNER_EMAIL`) | 启用/禁用 Key、调整权重或代理地址；设为 `active` 会清除冷却 |
| `DELETE` | `/v1/admin/keys/:id` | Bearer JWT (`OWNER_EMAIL`) | 删除 Key，历史账目保留 |
| `POST` | `/v1/admin/keys/refresh` | Bearer JWT (`OWNER_EMAIL`) | 立即从数据库刷新 Key 池 |
| `GET` / `PATCH` | `/v1/admin/users`、`/v1/admin/users/:id` | Bearer JWT (`OWNER_EMAIL`) | 成员列表；开通、额度及 member/contributor 角色 |
| `GET` / `PUT` | `/v1/admin/models`、`/v1/admin/models/:model` | Bearer JWT (`OWNER_EMAIL`) | 模型与定价管理 |
| `GET` / `PATCH` | `/v1/admin/api-keys[/:id]` | Bearer JWT (`OWNER_EMAIL`) | 查看、停用全员的 API Key，看不到完整 Key |
| `GET` / `PATCH` | `/v1/admin/settings` | Bearer JWT (`OWNER_EMAIL`) | 公开注册开关 |
| `GET` / `POST` / `DELETE` | `/v1/admin/invitations[/:email]` | Bearer JWT (`OWNER_EMAIL`) | 邀请 member、撤销邀请 |
| `GET` | `/v1/admin/audit-logs?before=` | Bearer JWT (`OWNER_EMAIL`) | 操作日志，每页 50 条 |
| `GET` | `/v1/admin/usage/export?month=YYYY-MM` | Bearer JWT (`OWNER_EMAIL`) | 导出 CSV 明细 |
| `GET` | `/site/config` | 无 | 官网所需的公开配置 |

#### `POST /v1/chat/stream` 统一请求体示例

```json
{
  "conversation_id": "550e8400-e29b-41d4-a716-446655440000",
  "model": "claude-sonnet-4-5",
  "text": "请对比这段报错截图和本地配置文件",
  "attachments": [
    {
      "path": "user-uuid/conv-uuid/error.png",
      "mime_type": "image/png",
      "name": "error.png",
      "kind": "image"
    }
  ],
  "request_id": "可选 UUID，用于幂等与停止",
  "tools": ["list_local_dir", "read_local_file", "write_local_file"]
}
```

**工具回合**：收到 `done` 且 `stop_reason = "tool_use"` 后，执行全部 `tool_call`，再用同一会话提交结果（不带 `text`）：

```json
{
  "conversation_id": "550e8400-e29b-41d4-a716-446655440000",
  "model": "claude-sonnet-4-5",
  "tools": ["read_local_file"],
  "tool_results": [{ "tool_call_id": "call_abc123", "content": "文件内容", "is_error": false }]
}
```

结果必须与上一条回复中的调用一一对应。每条用户消息最多 25 个工具回合。用户不执行工具而直接继续提问时，服务端自动补上“已取消”。

#### 统一 SSE 响应事件格式（无论后端是 Claude / GPT / Gemini）

```text
event: start
data: {"request_id":"uuid","message_id":"uuid"}

event: delta
data: {"text":"从截图"}

event: tool_call
data: {"id":"call_abc123","name":"read_local_file","arguments":{"path":"config.yaml"}}

event: done
data: {"message_id":"uuid","model":"claude-sonnet-4-5","stop_reason":"end_turn","input_tokens":1240,"output_tokens":380,"charged_tokens":1620,"cost_cny_fen":9420,"is_estimated":false,"rolled_back":false}

event: error
data: {"code":"upstream_error","message":"模型服务异常，请稍后重试","retryable":true,"rolled_back":false}
```

- `stop_reason`：`end_turn` / `tool_use` / `max_tokens` / `content_filter` / `cancelled`。
- 每 15 秒发送一次 `: ping` 注释行保持连接。
- 流开始前的错误（鉴权、额度、参数）以普通 HTTP 状态码加 `{"code","message"}` 返回。

### 3.8 OpenAI 兼容接口

与 App 对话共用模型、Key 池、额度和计费，差别如下：

- **不保存内容**：只记录用量。
- **断开即停止**：客户端断开后立即停止生成，已生成部分照常计费。`/v1/chat/stream` 则会继续生成。
- **额度**：计入 Key 所有者的每月额度，同时检查这把 Key 自己的上限。成员被停用后，他的 Key 全部失效。
- **并发**：由 `MAX_API_CONCURRENT_PER_USER` 单独限制。
- **错误**：使用 OpenAI 的错误格式。额度用完返回 429 `insufficient_quota`，并带 `X-Should-Retry: false`，SDK 不会反复重试。

| 不支持 | 处理 |
| :--- | :--- |
| `n` ≠ 1、`logprobs`、`previous_response_id`、`background` | 返回 400 |
| 远程图片 URL、`file_id` | 返回 400，只接受 base64 data URL，避免网关被用来访问内网 |
| OpenAI 托管工具（如 `web_search`） | Responses 忽略，Chat Completions 返回 400 |
| Claude 的 JSON 输出 | 通过提示词要求，不保证符合 Schema |
| Claude 的 `temperature` > 1，或同时传 `top_p` | 前者按 1 处理，后者忽略 `top_p` |
| Gemini 同时使用工具与 JSON 输出 | 忽略 JSON 格式 |

---

## 4. 第三步：Flutter 客户端设计（统一模型选择 + 本地工具）

### 4.1 目录结构

```text
lib/
├── main.dart                     # 初始化 Supabase & ProviderScope
├── config/env.dart               # SUPABASE_URL, SUPABASE_ANON_KEY, GATEWAY_URL
├── models/
│   ├── ai_model.dart             # 对应 GET /v1/models (能力标签、倍率)
│   ├── conversation.dart         # 会话 (含当前选中的 model)
│   ├── chat_message.dart         # 统一消息模型
│   ├── usage_summary.dart        # 个人/全队用量统计
│   ├── wallet.dart               # RMB 钱包、贡献与 mock 订单模型
│   └── admin.dart                # 成员与 Key 池
├── services/
│   ├── supabase_service.dart     # 仅登录与 Token 刷新
│   ├── gateway_service.dart      # 会话、消息、附件、钱包及管理网关接口
│   ├── sse.dart                  # 统一 SSE 解析
│   └── local_tool_executor.dart  # (可选) 白名单目录内的本地文件读写执行器
├── providers/
│   ├── auth_provider.dart
│   ├── models_provider.dart      # 缓存可用模型列表
│   └── chat_provider.dart        # 维护流式文本、模型切换与工具调用状态机
└── screens/
    ├── login_screen.dart
    ├── chat_screen.dart          # 顶部统一模型选择器 + 侧边栏会话 + 消息流
    ├── usage_screen.dart         # 个人 Token 分布 & 管理员看板
    ├── wallet_screen.dart        # 钱包、贡献、分成与总管理员 mock 充值
    ├── members_screen.dart       # (仅超级管理员可见) 开通成员、调整额度与限定角色
    └── admin_keys_screen.dart    # (仅超级管理员可见) 管理多家 Key 池与冷却状态
```

### 4.2 统一模型选择体验

1. **启动拉取**：登录成功后调用 `GET /v1/models`，按 `provider` 分组或按 `sort_order` 平铺展示。
2. **能力联动**：选中某个模型后，根据 `supports_image` / `supports_pdf` 动态启用或禁用输入框的附件按钮。
3. **无感切换**：用户在会话中切换模型时，通过网关 `PATCH /v1/conversations/:id` 更新当前会话的 `model`（下一次发消息自动带上新 `model`），聊天界面、历史记录、流式渲染逻辑完全不需要改动。

### 4.3 Flutter 统一 SSE 流解析（含 `tool_call`）

实现见 [`sse.dart`](app/lib/services/sse.dart)。使用 `package:http`：它在 Web 端基于 fetch，能够流式读取响应。

流在 `done` / `error` 之前断开时，客户端轮询网关 `/v1/conversations/:id/running`，等服务端生成结束后重新加载消息，不会重发请求或直连 `chat_requests`。

### 4.4 本地文件操作安全边界（桌面端推荐）
* **工作区白名单**：用户必须先通过系统目录选择器授权一个文件夹，读写前先解析符号链接得到真实路径，再用 `p.isWithin` 按路径段判断。只比较字符串前缀不够：`/work-evil` 会匹配 `/work`，符号链接也能逃逸。
* **写入需确认**：每次写文件都弹窗展示路径与完整内容，用户同意后才执行。
* **内容会外发**：读取的文件会发送给模型厂商，界面需要明确告知。
* **不加载远程图片**：模型输出中的图片链接只显示文字，防止提示词注入借图片 URL 外泄文件内容。
* **平台差异**：macOS / Windows / Linux 桌面端最适合；iOS / Android 受沙箱限制仅适合操作应用目录或用户显式选中的文件；Web 端不支持直接读写本地目录。

---

## 5. 第四步：单机部署与验收检查清单

### 5.1 Nginx 反向代理（关键：关闭缓冲）

配置文件：[`deploy/nginx.conf`](deploy/nginx.conf)（替换其中的域名与证书路径）。关键是 `proxy_buffering off`，否则 SSE 会被攒成一整块才下发。

网关用 Docker Compose 启动，只监听本机 8080 端口：

```bash
cp ai-gateway/.env.example ai-gateway/.env   # 填写后再启动，PORT 保持 8080
docker compose -f deploy/docker-compose.yml up -d --build
curl http://127.0.0.1:8080/health
```

### 5.2 验收检查清单

- [ ] **Supabase**：按迁移创建全部表、RLS 已开启、普通用户无法直接查询 `provider_keys`、聊天表和 Storage。
- [ ] **加密会话与附件**：检查数据库明文字段为空、附件密文可通过网关还原，且客户端直接读写聊天表/Storage 被拒绝。
- [ ] **钱包与贡献分成**：确认未配置 CNY 价格的模型无法调用、请求预占和结算不产生负余额，贡献 Key 只保存错误类别和 HTTP 状态。
- [ ] **多 Key 加密与轮询**：为至少一家 Provider 录入 2 个 Key，模拟其中一个返回 `429`，确认首包前能自动冷却并切到备用 Key。
- [ ] **跨模型切换**：同一会话先用 Claude 提问，再切换到 GPT / Gemini 继续追问，上下文连贯且前端无任何异常。
- [ ] **多模态与能力拦截**：上传图片/PDF 测试各模型表现；不支持的附件类型能给出清晰提示。
- [ ] **API Key**：用 Cherry Studio 或 OpenAI SDK 调用三家模型；停用 Key 后立即返回 401。
- [ ] **注册开关**：关闭时未受邀邮箱无法注册；受邀者打开链接、设置密码后可直接使用。
- [ ] **精确记账与对账**：生成中断时服务端仍能落库；`OWNER_EMAIL` 超级管理员在 `/v1/admin/usage` 能分别按“成员”、“模型”、“Provider”核对总 Token 与费用。