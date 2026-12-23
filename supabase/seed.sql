-- 示例模型。价格和模型名会变，上线前请对照各厂商官网核对，再按需修改。
insert into public.model_pricing
  (model, provider, display_name, context_window, max_output_tokens,
   input_micro_usd_per_1m, output_micro_usd_per_1m, cache_read_micro_usd_per_1m, cache_write_micro_usd_per_1m, sort_order)
values
  ('claude-sonnet-4-5', 'anthropic', 'Claude Sonnet 4.5', 200000, 8192, 3000000, 15000000, 300000, 3750000, 10),
  ('gpt-4.1',           'openai',    'GPT-4.1',          1000000, 8192, 2000000,  8000000, 500000,       0, 20),
  ('gemini-2.5-pro',    'google',    'Gemini 2.5 Pro',   1000000, 8192, 1250000, 10000000, 125000,       0, 30)
on conflict (model) do nothing;
