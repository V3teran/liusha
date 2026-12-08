-- 0282 的回退：输出搬回每条调用自己的列。
ALTER TABLE public.tool_invocation ADD COLUMN output text DEFAULT ''::text NOT NULL;
UPDATE public.tool_invocation i SET output = o.content FROM public.tool_output o WHERE o.digest = i.output_digest;
DROP INDEX public.tool_invocation_output_digest_idx;
ALTER TABLE public.tool_invocation DROP COLUMN output_digest;
DROP TABLE public.tool_output;

COMMENT ON TABLE public.tool_invocation IS '每次工具调用的记录：哪个工具、参数、耗时、这次调用的完整输出、错误。智能体按编号读某一次调用的输出（invocation_read）——别人已经取回的内容不必重新去取';
COMMENT ON COLUMN public.tool_invocation.output IS '这次调用的完整输出：多数工具就是交给模型的那一份，工具取回得多、只给模型看一段时是取回的全部；超过留存上限被截断时 output_truncated_bytes 大于 0';
