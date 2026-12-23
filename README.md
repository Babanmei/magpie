# 团队级多模型 AI 网关与中间件开发文档

**技术栈**：Supabase（Auth / PostgreSQL / RLS / Storage） + Go（Gin + `pgx`） + Flutter（跨端 Client）  
**适用场景**：10 人左右团队，统一对接 **Anthropic (Claude)、OpenAI (GPT)、Google (Gemini)** 等多家大模型 API；客户端完全屏蔽底层协议差异，只需选择模型即可；后端维护多 Key 池、轮询与冷却、会话隔离、精确 Token 计费，并支持文本/图片/PDF 多模态与可选的客户端本地文件工具调用（Tool Use）。

---

## 1. 整体架构与职责划分

```text
[Flutter Client (iOS / Android / Desktop / Web)]
  ├── 1. 登录与管理会话：使用 supabase_flutter 直连 Supabase (受 RLS 保护)
  ├── 2. 统一模型选择：启动时拉取 GET /v1/models，切模型仅更新会话的 model 字段
  ├── 3. 上传图片 / PDF：上传至 Supabase Storage (按 user_id 目录隔离)
  ├── 4. 发起对话请求：携带 Supabase JWT 请求 Go 网关 (统一 SSE 事件流)
  └── 5. (可选) 本地文件执行器：仅在授权工作区目录内执行 read/write/list 工具调用
            │
            ▼  HTTPS / SSE (统一内部事件: delta / tool_call / usage / done / error)
[Go 多模型网关中间件 (Gin + pgx/v5)]
  ├── JWT 鉴权：校验 Supabase Access Token，提取 auth.uid() 作为 user_id
  ├── 配额与归属校验：检查 profiles.is_active、当月剩余 Token、conversation 归属权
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
3. **默认最小权限**：Supabase 所有业务表开启 RLS（Row Level Security），`provider_keys` 对普通用户完全不可见。

---

## 2. 第一步：Supabase 数据库与存储配置

登录 Supabase Dashboard → **SQL Editor**，依次执行以下 SQL。

### 2.1 建表与索引

```sql
-- 1. 团队成员档案与配额表（与 auth.users 一一对应）
create table public.profiles (
  id uuid primary key references auth.users(id) on delete cascade,
  email text not null,
  display_name text not null default '',
  role text not null default 'member' check (role in ('admin', 'member')),
  monthly_token_limit bigint not null default 5000000,
  tokens_used_month bigint not null default 0,
  billing_month text not null default to_char(now() at time zone 'UTC', 'YYYY-MM'),
  is_active boolean not null default true,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);

-- 新用户注册时自动创建 profiles 记录
create or replace function public.handle_new_user()
returns trigger
language plpgsql
security definer
set search_path = public
as $$
begin
  insert into public.profiles (id, email, display_name)
  values (
    new.id,
    coalesce(new.email, ''),
    coalesce(new.raw_user_meta_data->>'display_name', split_part(coalesce(new.email, ''), '@', 1))
  );
  return new;
end;
$$;

drop trigger if exists on_auth_user_created on auth.users;
create trigger on_auth_user_created
  after insert on auth.users
  for each row execute procedure public.handle_new_user();

-- 2. 模型注册与统一定价表（客户端通过 GET /v1/models 读取启用列表）
create table public.model_pricing (
  model text primary key, -- 例如: claude-sonnet-4-5, gpt-4.1, gemini-2.5-pro
  provider text not null check (provider in ('anthropic', 'openai', 'google')),
  display_name text not null,
  supports_image boolean not null default true,
  supports_pdf boolean not null default true,
  supports_tools boolean not null default true,
  max_output_tokens integer not null default 8192,
  -- 统一用微美元 / 1M Tokens 存储，避免浮点误差 (1 USD = 1,000,000 micro_usd)
  input_micro_usd_per_1m bigint not null default 0,
  output_micro_usd_per_1m bigint not null default 0,
  cache_read_micro_usd_per_1m bigint not null default 0,
  cache_write_micro_usd_per_1m bigint not null default 0,
  credit_multiplier numeric(6,2) not null default 1.00,
  sort_order integer not null default 100,
  is_enabled boolean not null default true,
  updated_at timestamptz not null default now()
);

-- 3. 多厂商 Key 池管理表（仅服务端 service_role 可访问，绝不对客户端开放）
create table public.provider_keys (
  id uuid primary key default gen_random_uuid(),
  provider text not null check (provider in ('anthropic', 'openai', 'google')),
  label text not null, -- 例如: anthropic-main-1, openai-backup-2
  api_key_encrypted text not null, -- Go 服务端 AES-GCM 加密后的密文
  base_url text, -- 可选：自定义兼容端点或中转地址
  proxy_url text, -- 可选：按 Key 绑定的独立出口代理
  priority integer not null default 10, -- 越小优先级越高
  weight integer not null default 1, -- 同优先级轮询权重
  rpm_limit integer, -- 可选：单 Key 限流参考
  status text not null default 'active' check (status in ('active', 'disabled', 'exhausted')),
  cooldown_until timestamptz, -- 触发 429/临时故障时的冷却截止时间
  last_error text,
  last_used_at timestamptz,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index idx_provider_keys_lookup on public.provider_keys(provider, status, priority);

-- 4. 会话表（归属个人）
create table public.conversations (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references public.profiles(id) on delete cascade,
  title text not null default '新对话',
  model text not null references public.model_pricing(model),
  system_prompt text,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index idx_conversations_user_updated on public.conversations(user_id, updated_at desc);

-- 5. 消息表（统一内部结构，切模型时不污染原厂专有块）
create table public.messages (
  id uuid primary key default gen_random_uuid(),
  conversation_id uuid not null references public.conversations(id) on delete cascade,
  user_id uuid not null references public.profiles(id) on delete cascade,
  role text not null check (role in ('user', 'assistant', 'tool')),
  model text, -- assistant 消息记录实际生成使用的模型
  content_text text not null default '',
  -- 附件元数据: [{"path":"uid/cid/a.png","mime_type":"image/png","name":"a.png","kind":"image"}]
  attachments jsonb not null default '[]'::jsonb,
  -- 工具调用信息 (可选，用于本地文件 Tool Use)
  tool_calls jsonb not null default '[]'::jsonb,
  input_tokens integer not null default 0,
  output_tokens integer not null default 0,
  cache_read_tokens integer not null default 0,
  cache_creation_tokens integer not null default 0,
  created_at timestamptz not null default now()
);
create index idx_messages_conv_created on public.messages(conversation_id, created_at asc);
create index idx_messages_user_created on public.messages(user_id, created_at desc);

-- 6. Token 计量与对账流水表（支持按人、模型、Provider、Key 四维对账）
create table public.usage_logs (
  id bigserial primary key,
  user_id uuid not null references public.profiles(id) on delete cascade,
  conversation_id uuid references public.conversations(id) on delete set null,
  message_id uuid references public.messages(id) on delete set null,
  provider text not null,
  model text not null,
  provider_key_id uuid references public.provider_keys(id) on delete set null,
  input_tokens integer not null default 0,
  output_tokens integer not null default 0,
  cache_read_tokens integer not null default 0,
  cache_creation_tokens integer not null default 0,
  cost_micro_usd bigint not null default 0,
  billing_month text not null default to_char(now() at time zone 'UTC', 'YYYY-MM'),
  created_at timestamptz not null default now()
);
create index idx_usage_logs_user_month on public.usage_logs(user_id, billing_month);
create index idx_usage_logs_provider_month on public.usage_logs(provider, billing_month);
create index idx_usage_logs_month on public.usage_logs(billing_month);
```

### 2.2 行级安全策略（RLS）

```sql
alter table public.profiles enable row level security;
alter table public.model_pricing enable row level security;
alter table public.provider_keys enable row level security;
alter table public.conversations enable row level security;
alter table public.messages enable row level security;
alter table public.usage_logs enable row level security;

-- 判断当前用户是否为 admin
create or replace function public.is_admin()
returns boolean
language sql
stable
security definer
set search_path = public
as $$
  select exists (
    select 1 from public.profiles
    where id = auth.uid() and role = 'admin'
  );
$$;

-- profiles: 自己可读，admin 可读全部
create policy "profiles_select_own_or_admin"
  on public.profiles for select
  using (id = auth.uid() or public.is_admin());

-- model_pricing: 已登录用户可查看启用的模型列表（用于下拉菜单）
create policy "model_pricing_select_authenticated"
  on public.model_pricing for select
  to authenticated
  using (is_enabled = true or public.is_admin());

-- provider_keys: 不创建任何普通用户策略，默认拒绝一切客户端访问（仅服务端 service_role 可读写）

-- conversations: 仅本人可增删改查
create policy "conversations_all_own"
  on public.conversations for all
  using (user_id = auth.uid())
  with check (user_id = auth.uid());

-- messages: 仅本人或 admin 可读，本人可删
create policy "messages_select_own"
  on public.messages for select
  using (user_id = auth.uid() or public.is_admin());

create policy "messages_delete_own"
  on public.messages for delete
  using (user_id = auth.uid());

-- usage_logs: 本人查自己流水，admin 查全队
create policy "usage_logs_select_own_or_admin"
  on public.usage_logs for select
  using (user_id = auth.uid() or public.is_admin());
```

### 2.3 Supabase Storage 存储桶配置

1. 在 Dashboard → **Storage** 创建私有桶：`chat-attachments`（关闭 Public）。
2. 添加按 `{user_id}/{conversation_id}/{filename}` 隔离的策略：

```sql
create policy "attachments_upload_own_folder"
  on storage.objects for insert
  to authenticated
  with check (
    bucket_id = 'chat-attachments'
    and (storage.foldername(name))[1] = auth.uid()::text
  );

create policy "attachments_select_own_folder"
  on storage.objects for select
  to authenticated
  using (
    bucket_id = 'chat-attachments'
    and (storage.foldername(name))[1] = auth.uid()::text
  );

create policy "attachments_delete_own_folder"
  on storage.objects for delete
  to authenticated
  using (
    bucket_id = 'chat-attachments'
    and (storage.foldername(name))[1] = auth.uid()::text
  );
```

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
│   ├── db/store.go               # PostgreSQL (pgxpool) 读写与事务记账
│   ├── keypool/pool.go           # 多 Key 池缓存、轮询/权重选择、429 自动冷却
│   ├── llm/
│   │   ├── types.go              # 统一 Message / Attachment / Tool / StreamEvent 定义
│   │   ├── provider.go           # LLMProvider 接口定义
│   │   ├── anthropic.go          # Claude Messages API 适配器
│   │   ├── openai.go             # OpenAI API 适配器
│   │   └── gemini.go             # Google Gemini API 适配器
│   ├── storage/supabase.go       # 拉取私有桶附件并转 Base64
│   └── handler/
│       ├── models.go             # GET /v1/models
│       ├── chat.go               # POST /v1/chat/stream
│       └── admin.go              # GET /v1/admin/usage、Key 池管理接口
├── .env.example
├── go.mod
└── Dockerfile
```

### 3.2 环境变量配置（`.env.example`）

```env
PORT=8080
# 用于加解密 provider_keys.api_key_encrypted 的 32 字节密钥 (Base64 或 Hex)
KEY_ENCRYPTION_MASTER_KEY=your-32-byte-secret-key

SUPABASE_URL=https://your-project.supabase.co
SUPABASE_SERVICE_ROLE_KEY=eyJhbGciOi...
SUPABASE_JWT_SECRET=your-supabase-jwt-secret
DATABASE_URL=postgres://postgres:password@db.your-project.supabase.co:5432/postgres?sslmode=require

# 默认上下文控制与冷却时间
MAX_HISTORY_MESSAGES=20
KEY_COOLDOWN_SECONDS=60
```

### 3.3 统一协议抽象层（`internal/llm/provider.go`）

所有厂商的请求与流式响应都在服务端归一化为同一套内部结构，确保 Flutter 客户端零感知：

```go
package llm

import "context"

type EventType string

const (
	EventTextDelta EventType = "delta"
	EventToolCall  EventType = "tool_call"
	EventUsage     EventType = "usage"
	EventDone      EventType = "done"
	EventError     EventType = "error"
)

type StreamEvent struct {
	Type     EventType
	Text     string
	ToolCall *ToolCall
	Usage    *Usage
	Err      error
}

type Usage struct {
	InputTokens         int
	OutputTokens        int
	CacheReadTokens     int
	CacheCreationTokens int
}

type ChatRequest struct {
	Model        string
	SystemPrompt string
	MaxTokens    int
	Messages     []UnifiedMessage
	Tools        []ToolDef
}

type ProviderKey struct {
	ID       string
	Provider string
	APIKey   string
	BaseURL  string
	ProxyURL string
}

// LLMProvider：所有大模型厂商适配器必须实现此接口
type LLMProvider interface {
	Name() string
	StreamChat(ctx context.Context, key ProviderKey, req ChatRequest, onEvent func(StreamEvent)) error
}
```

### 3.4 多 Key 池与故障转移逻辑（`internal/keypool/pool.go`）

1. **启动加载与热刷新**：启动时从 `provider_keys` 读取 `status = 'active'` 的 Key，用 `KEY_ENCRYPTION_MASTER_KEY` 解密到内存；每 60 秒或管理员调用刷新接口时重新同步。
2. **选 Key 策略（`Pick(provider, excludeIDs)`）**：
   - 过滤掉 `cooldown_until > now()` 或已在 `excludeIDs` 中的 Key。
   - 按 `priority` 升序分组，在最高可用优先级内按 `weight` 做加权轮询。
3. **首包前容错重试**：
   - 若请求在**还没向客户端发送任何 `delta` 文本前**遇到 `401` / `403` / `429` / `5xx`：
     - 立即将该 Key 标记冷却（例如 `429` 冷却 60 秒，`401/403` 标记异常或长冷却），并异步回写数据库 `last_error` 与 `cooldown_until`。
     - 将该 Key 加入 `excludeIDs`，自动换同 Provider 下一个可用 Key 重试（最多 3 次）。
   - 若流**已经推了一半**才断开，不再静默重试（避免文本重复拼接），而是向客户端下发 `event: error` 并记录日志。

### 3.5 三家适配器必须兜住的协议差异

| 差异项 | 后端 Adapter 统一处理方式 |
| :--- | :--- |
| **流式事件格式** | Anthropic（`message_start` / `content_block_delta` / `message_delta`）、OpenAI、Gemini 各自解析，统一输出 `StreamEvent{Type: EventTextDelta / EventToolCall / EventUsage}`。 |
| **参数与能力过滤** | 若模型在 `model_pricing` 中 `supports_pdf = false` 或 `supports_tools = false`，Adapter 自动过滤不兼容参数或提前返回 `400` 明确提示。 |
| **跨模型切换历史** | 数据库 `messages` 始终存统一内部结构；会话中从 Claude 切到 GPT 再切到 Gemini 时，由当前目标 Adapter 重新渲染为目标厂商格式。 |
| **Token 计费对齐** | 统一提取 `input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_creation_tokens`，按 `model_pricing` 计算 `cost_micro_usd` 落库 `usage_logs`。 |

---

### 3.6 对外接口契约（供 Flutter 调用）

| 方法 | 路径 | 鉴权 | 说明 |
| :--- | :--- | :--- | :--- |
| `GET` | `/health` | 无 | 健康检查 |
| `GET` | `/v1/models` | Bearer JWT | 获取当前启用的模型列表、能力标签与倍率 |
| `POST` | `/v1/chat/stream` | Bearer JWT | 发送消息（可指定 `model`、附件、`tool_results`）并接收统一 SSE 流 |
| `GET` | `/v1/me/usage` | Bearer JWT | 获取本人当月总消耗及按模型分布 |
| `GET` | `/v1/admin/usage?month=YYYY-MM` | Bearer JWT (`admin`) | 按成员、模型、Provider 汇总全队用量与成本 |
| `POST` | `/v1/admin/keys` | Bearer JWT (`admin`) | 新增/加密写入某厂商 API Key 并刷新内存 Key 池 |
| `PATCH` | `/v1/admin/keys/:id` | Bearer JWT (`admin`) | 启用/禁用 Key、调整权重或代理地址 |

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
  ]
}
```

#### 统一 SSE 响应事件格式（无论后端是 Claude / GPT / Gemini）

```text
event: delta
data: {"text":"从截图"}

event: tool_call
data: {"id":"call_abc123","name":"read_local_file","arguments":{"path":"config.yaml"}}

event: done
data: {"message_id":"uuid","model":"claude-sonnet-4-5","input_tokens":1240,"output_tokens":380,"cost_micro_usd":9420}
```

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
│   └── usage_summary.dart        # 个人/全队用量统计
├── services/
│   ├── supabase_service.dart     # 登录、会话 CRUD、Storage 上传
│   ├── gateway_service.dart      # 拉取模型列表、SSE 流解析、用量查询
│   └── local_tool_executor.dart  # (可选) 白名单目录内的本地文件读写执行器
├── providers/
│   ├── auth_provider.dart
│   ├── models_provider.dart      # 缓存可用模型列表
│   └── chat_provider.dart        # 维护流式文本、模型切换与工具调用状态机
└── screens/
    ├── login_screen.dart
    ├── chat_screen.dart          # 顶部统一模型选择器 + 侧边栏会话 + 消息流
    ├── usage_screen.dart         # 个人 Token 分布 & 管理员看板
    └── admin_keys_screen.dart    # (仅 admin 可见) 管理多家 Key 池与冷却状态
```

### 4.2 统一模型选择体验

1. **启动拉取**：登录成功后调用 `GET /v1/models`，按 `provider` 分组或按 `sort_order` 平铺展示。
2. **能力联动**：选中某个模型后，根据 `supports_image` / `supports_pdf` 动态启用或禁用输入框的附件按钮。
3. **无感切换**：用户在会话中切换模型时，仅更新当前 `conversations.model`（下一次发消息自动带上新 `model`），聊天界面、历史记录、流式渲染逻辑完全不需要改动。

### 4.3 Flutter 统一 SSE 流解析（含 `tool_call`）

```dart
String currentEvent = '';
await for (final line in response.data!.stream.transform(utf8.decoder).transform(const LineSplitter())) {
  if (line.startsWith('event:')) {
    currentEvent = line.substring(6).trim();
  } else if (line.startsWith('data:')) {
    final jsonStr = line.substring(5).trim();
    if (jsonStr.isEmpty) continue;
    final data = jsonDecode(jsonStr) as Map<String, dynamic>;
    switch (currentEvent) {
      case 'delta':
        onDelta(data['text'] as String);
        break;
      case 'tool_call':
        onToolCall(data); // 交由 local_tool_executor 校验白名单后执行并回传
        break;
      case 'done':
        onDone(data);
        break;
      case 'error':
        onError(data['message'] as String? ?? 'unknown error');
        break;
    }
  }
}
```

### 4.4 本地文件操作安全边界（桌面端推荐）
* **工作区白名单**：用户必须先通过系统目录选择器授权一个文件夹，执行任何读写前先做路径规范化（`p.normalize`）并校验前缀在白名单内，防止 `../` 路径穿越。
* **平台差异**：macOS / Windows / Linux 桌面端最适合；iOS / Android 受沙箱限制仅适合操作应用目录或用户显式选中的文件；Web 端不支持直接读写本地目录。

---

## 5. 第四步：单机部署与验收检查清单

### 5.1 Nginx 反向代理（关键：关闭缓冲）

```nginx
server {
    listen 443 ssl http2;
    server_name ai-gateway.your-team.com;

    ssl_certificate     /etc/letsencrypt/live/ai-gateway.your-team.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/ai-gateway.your-team.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header Connection "";

        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 300s;
    }
}
```

### 5.2 验收检查清单

- [ ] **Supabase**：6 张表（含 `model_pricing` 和 `provider_keys`）建好、RLS 已开启、普通用户无法直接查询 `provider_keys`。
- [ ] **多 Key 加密与轮询**：为至少一家 Provider 录入 2 个 Key，模拟其中一个返回 `429`，确认首包前能自动冷却并切到备用 Key。
- [ ] **跨模型切换**：同一会话先用 Claude 提问，再切换到 GPT / Gemini 继续追问，上下文连贯且前端无任何异常。
- [ ] **多模态与能力拦截**：上传图片/PDF 测试各模型表现；不支持的附件类型能给出清晰提示。
- [ ] **精确记账与对账**：生成中断时服务端仍能落库；`admin` 在 `/v1/admin/usage` 能分别按“成员”、“模型”、“Provider”核对总 Token 与费用。