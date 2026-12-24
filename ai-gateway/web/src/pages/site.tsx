import { useEffect, useState } from 'react';
import { Link } from 'react-router';
import { site, vendor } from '../api';
import { Bird, Code, Copy } from '../ui';

const base = `${location.origin}/v1`;

function Nav({ signedIn }: { signedIn: boolean }) {
  return (
    <nav className="site-nav" aria-label="主导航">
      <Link to="/" className="brand"><Bird /><b>Magpie</b></Link>
      <Link to="/docs">接入文档</Link>
      <Link to={signedIn ? '/console' : '/login'} className="nav-cta">{signedIn ? '进入控制台' : '登录'}</Link>
    </nav>
  );
}

const Foot = () => <footer className="site-foot"><Bird /><span>Magpie，团队自用的大模型网关</span><Link to="/docs">接入文档</Link></footer>;

/** 鹊桥：喜鹊沿弧线排开，把客户端与三家厂商连起来。 */
function Bridge() {
  const n = 11;
  return (
    <div className="bridge" role="img" aria-label="喜鹊搭成的桥，左端是你的客户端，右端是 Claude、GPT 和 Gemini">
      {Array.from({ length: n }, (_, i) => {
        const t = i / (n - 1);
        const a = (t - 0.5) * 2;
        return <span key={i} style={{ left: `${t * 100}%`, top: `${a * a * 100}%`, rotate: `${a * 24}deg`, animationDelay: `${i * 70}ms` }}><Bird /></span>;
      })}
    </div>
  );
}

export function Home({ signedIn }: { signedIn: boolean }) {
  useEffect(() => { document.title = 'Magpie · 团队大模型网关'; }, []);
  const groups = Object.entries(vendor).map(([id, name]) => ({ name, models: site.models.filter((m) => m.provider === id) })).filter((g) => g.models.length);
  return (
    <>
      <div className="hero">
        <Nav signedIn={signedIn} />
        <main>
          <h1>搭一座桥，<br />接上所有大模型</h1>
          <p>你常用的客户端只需填一个地址和一把 Key，就能调用 Claude、GPT 和 Gemini。换模型时，改个名字就行。</p>
          <div className="hero-actions">
            <Link className="button primary" to={signedIn ? '/console/keys' : '/login'}>{signedIn ? '创建 API Key' : '登录并创建 Key'}</Link>
            <Link className="button ghost" to="/docs">查看接入方法</Link>
          </div>
        </main>
        <Bridge />
        <div className="banks">
          <dl>
            <div><dt>Base URL</dt><dd><code>{base}</code><Copy text={base} /></dd></div>
            <div><dt>API Key</dt><dd><code>sk-magpie-••••••••</code></dd></div>
          </dl>
          <ul>{(groups.length ? groups.map((g) => g.name) : Object.values(vendor)).map((v) => <li key={v}>{v}</li>)}</ul>
        </div>
      </div>

      <section className="site-section">
        <h2>为团队共用而设计</h2>
        <div className="points">
          <article><h3>一把 Key 出问题，不影响使用</h3><p>每家厂商可以配置多把 Key。遇到限流或余额不足时，会在回复开始前自动换下一把，你不会察觉。</p></article>
          <article><h3>每个人用了多少，都有数</h3><p>按成员、模型和 API Key 统计 Token 与费用。每把 Key 可以单独设置额度、频率、可用模型和有效期。</p></article>
          <article><h3>厂商 Key 不外传</h3><p>厂商 Key 加密保存，成员只会拿到自己的 Magpie Key。停用一位成员，他的所有 Key 立即失效。</p></article>
          <article><h3>API 对话不留存</h3><p>通过 API Key 发送的内容只转发给模型厂商，网关只记录用量，不保存提问和回复。</p></article>
        </div>
      </section>

      {groups.length > 0 && (
        <section className="site-section">
          <h2>现在可用的模型</h2>
          <div className="model-list">
            {groups.map((g) => (
              <div key={g.name}><h3>{g.name}</h3><ul>{g.models.map((m) => <li key={m.model}><b>{m.display_name}</b><code>{m.model}</code></li>)}</ul></div>
            ))}
          </div>
        </section>
      )}
      <Foot />
    </>
  );
}

const model = () => site.models[0]?.model ?? 'claude-sonnet-4-5';
const samples: Record<string, () => string> = {
  curl: () => `curl ${base}/chat/completions \\
  -H "Authorization: Bearer $MAGPIE_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{
    "model": "${model()}",
    "messages": [{"role": "user", "content": "你好"}]
  }'`,
  Python: () => `# pip install openai
import os
from openai import OpenAI

client = OpenAI(
    base_url="${base}",
    api_key=os.environ["MAGPIE_API_KEY"],
)

stream = client.chat.completions.create(
    model="${model()}",
    messages=[{"role": "user", "content": "你好"}],
    stream=True,
)
for chunk in stream:
    if chunk.choices:
        print(chunk.choices[0].delta.content or "", end="")`,
  'Node.js': () => `// npm install openai
import OpenAI from 'openai';

const client = new OpenAI({
  baseURL: '${base}',
  apiKey: process.env.MAGPIE_API_KEY,
});

const res = await client.chat.completions.create({
  model: '${model()}',
  messages: [{ role: 'user', content: '你好' }],
});
console.log(res.choices[0].message.content);`,
};

const codex = () => `# ~/.codex/config.toml
model = "${site.models.find((m) => m.provider === 'openai')?.model ?? model()}"
model_provider = "magpie"

[model_providers.magpie]
name = "Magpie"
base_url = "${base}"
env_key = "MAGPIE_API_KEY"
wire_api = "responses"`;

export function Docs({ signedIn }: { signedIn: boolean }) {
  const [lang, setLang] = useState('curl');
  useEffect(() => { document.title = '接入文档 · Magpie'; }, []);
  return (
    <>
      <div className="docs-top"><Nav signedIn={signedIn} /></div>
      <main className="docs">
        <h1>接入文档</h1>
        <p>接口兼容 OpenAI 协议。大多数支持“自定义 OpenAI 地址”的软件，填好下面两项就能使用。</p>
        <dl className="kv">
          <div><dt>Base URL</dt><dd><code>{base}</code><Copy text={base} /></dd></div>
          <div><dt>API Key</dt><dd>在<Link to="/console/keys">控制台</Link>创建，以 <code>sk-magpie-</code> 开头</dd></div>
        </dl>

        <h2>代码调用</h2>
        <p>先把 Key 放进环境变量 <code>MAGPIE_API_KEY</code>，不要写进代码。</p>
        <div className="tabs" role="tablist">
          {Object.keys(samples).map((k) => <button key={k} role="tab" aria-selected={lang === k} onClick={() => setLang(k)}>{k}</button>)}
        </div>
        <Code>{samples[lang]()}</Code>

        <h2>配置客户端</h2>
        <h3>Cherry Studio</h3>
        <p>在“模型服务”中添加提供商，类型选 OpenAI。API 地址填 <code>{location.origin}</code>（软件会自动补上 <code>/v1</code>），再填入 Key 并获取模型列表。</p>
        <h3>Cline / Roo Code</h3>
        <p>API Provider 选 OpenAI Compatible，Base URL 填 <code>{base}</code>，Model ID 填下方的模型名。</p>
        <h3>Codex CLI</h3>
        <p>Codex 使用 Responses 接口，把下面的内容加入配置文件：</p>
        <Code>{codex()}</Code>
        <h3>其他软件</h3>
        <p>找到“OpenAI 兼容”或“自定义接口地址”选项。如果提示 404，多半是地址里多了或少了 <code>/v1</code>。</p>

        <h2>可用模型</h2>
        <ul className="plain">{site.models.map((m) => <li key={m.model}><code>{m.model}</code> {m.display_name}</li>)}</ul>

        <h2>支持范围</h2>
        <table>
          <thead><tr><th>接口</th><th>说明</th></tr></thead>
          <tbody>
            <tr><td><code>GET /models</code></td><td>只返回当前 Key 可用的模型</td></tr>
            <tr><td><code>POST /chat/completions</code></td><td>流式与非流式、图片与 PDF、工具调用、JSON 输出</td></tr>
            <tr><td><code>POST /responses</code></td><td>流式与非流式、函数工具。不保存对话，因此不支持 <code>previous_response_id</code></td></tr>
          </tbody>
        </table>
        <ul className="plain">
          <li>图片和 PDF 必须以 base64 data URL 发送，单次合计不超过 20MB。</li>
          <li>不支持 <code>n &gt; 1</code>、<code>logprobs</code>、语音、向量和图片生成。</li>
          <li><code>web_search</code> 等 OpenAI 托管工具在 Responses 接口中会被忽略，在 Chat Completions 中会报错。</li>
          <li><code>reasoning_effort</code> 只对 OpenAI 模型生效。</li>
          <li>Claude 没有原生的 JSON 模式，网关通过提示词要求它输出 JSON，请自行校验结果。</li>
          <li>断开连接会立即停止生成，已生成的部分照常计费。</li>
        </ul>

        <h2>常见错误</h2>
        <table>
          <thead><tr><th>错误码</th><th>原因与处理</th></tr></thead>
          <tbody>
            <tr><td><code>invalid_api_key</code></td><td>Key 填错、已停用或已过期</td></tr>
            <tr><td><code>model_not_found</code></td><td>模型名有误，或这把 Key 未获授权使用它</td></tr>
            <tr><td><code>insufficient_quota</code></td><td>你或这把 Key 的本月额度已用完</td></tr>
            <tr><td><code>rate_limit_exceeded</code></td><td>请求过快，按 <code>Retry-After</code> 等待后重试</td></tr>
            <tr><td><code>upstream_rejected</code></td><td>模型厂商拒绝了参数，按错误说明修改请求</td></tr>
            <tr><td><code>no_available_key</code></td><td>厂商 Key 都不可用，请联系管理员</td></tr>
          </tbody>
        </table>
      </main>
      <Foot />
    </>
  );
}
