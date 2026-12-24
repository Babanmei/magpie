import assert from 'node:assert/strict';
import OpenAI from 'openai';

const ai = new OpenAI({ maxRetries: 0 });
const model = 'claude-sonnet-4-5';
const messages = [{ role: 'user', content: 'hi' }];
const parameters = { type: 'object', properties: { a: { type: 'number' } } };

const ids = [];
for await (const m of ai.models.list()) ids.push(m.id);
assert(ids.includes(model));

// Chat Completions
const plain = await ai.chat.completions.create({ model, messages });
assert.equal(plain.choices[0].message.content, '你好，世界');
assert.equal(plain.usage.total_tokens, 150);

let text = '', usage;
for await (const c of await ai.chat.completions.create({ model, messages, stream: true, stream_options: { include_usage: true } })) {
  text += c.choices[0]?.delta.content ?? '';
  usage = c.usage ?? usage;
}
assert.equal(text, '你好，世界');
assert.equal(usage.completion_tokens, 50);

// SDK 自带的工具循环：解析 tool_calls、执行、回传结果
let args;
const runner = ai.chat.completions.runTools({
  model, messages, stream: true,
  tools: [{ type: 'function', function: { name: 'add', parameters, parse: JSON.parse, function: (a) => { args = a; return '2'; } } }],
});
assert.equal(await runner.finalContent(), '你好，世界');
assert.deepEqual(args, { a: 1 });

// Responses
const r = await ai.responses.create({ model, input: 'hi', instructions: 's' });
assert.equal(r.output_text, '你好，世界');
assert.equal(r.usage.total_tokens, 150);
const tools = [{ type: 'function', name: 'add', parameters, strict: false }, { type: 'web_search' }];
const stream = ai.responses.stream({ model, input: 'hi', tools });
const events = [];
for await (const e of stream) events.push(e.type);
const final = await stream.finalResponse();
assert.equal(final.output[0].type, 'function_call');
assert.deepEqual(JSON.parse(final.output[0].arguments), { a: 1 });
assert(events.includes('response.function_call_arguments.done'));
const next = ai.responses.stream({
  model, tools,
  input: [{ role: 'user', content: 'hi' }, ...final.output, { type: 'function_call_output', call_id: final.output[0].call_id, output: '2' }],
});
assert.equal((await next.finalResponse()).output_text, '你好，世界');

await assert.rejects(ai.chat.completions.create({ model: 'nope', messages }), (e) => e instanceof OpenAI.NotFoundError && e.code === 'model_not_found');
await assert.rejects(new OpenAI({ apiKey: 'sk-magpie-bad' }).models.list(), OpenAI.AuthenticationError);
