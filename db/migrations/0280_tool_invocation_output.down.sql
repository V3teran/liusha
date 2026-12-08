-- 0280 的回退：恢复只存预览的旧列名。存量行原样留下（旧版本不读这一列），完整与否的标记随列丢弃。
ALTER TABLE public.tool_invocation DROP COLUMN output_truncated_bytes;
ALTER TABLE public.tool_invocation RENAME COLUMN output TO output_preview;

COMMENT ON TABLE public.tool_invocation IS '每次 ReAct 工具调用的 telemetry：哪个 tool / 参数 / 耗时 / 输出大小 / 错误';
COMMENT ON COLUMN public.tool_invocation.output_preview IS 'output 首 4096 字符；完整 output 在 LLM message history 里';
COMMENT ON COLUMN public.tool_invocation.output_size IS NULL;
