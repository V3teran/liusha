-- 0280 工具调用记录存完整输出。此前只存 4 KB 的预览（output_preview），完整输出被认为「在模型的
-- 对话历史里」——但对话历史是按模型调用组织的，取不出「某一次工具调用交回了什么」，智能体没有
-- 办法按需读到别人已经取回的内容，只能重新去取。
--
-- 输出一律完整保存，每行都有：读的时候只有一条路径。多数工具就是交给模型的那一份；工具取回得
-- 多、只给模型看一段的（如 web_fetch 的长网页），留下的是取回的全部。超过留存上限的截断，没存
-- 进来的字节数记在 output_truncated_bytes 里。
--
-- 存量的预览原样转进新列：没有省略标记的本来就是完整输出；带标记的那 4 KB 之外的原文已经取不
-- 回来，output_truncated_bytes 记下它标称省略的字节数，不冒充完整。
ALTER TABLE public.tool_invocation RENAME COLUMN output_preview TO output;
ALTER TABLE public.tool_invocation ADD COLUMN output_truncated_bytes bigint DEFAULT 0 NOT NULL;

UPDATE public.tool_invocation
   SET output_truncated_bytes = COALESCE(
       (SELECT (m[1])::bigint FROM regexp_matches(output, '…（中间省略 (\d+) 字节）…', 'g') AS m LIMIT 1), 0)
 WHERE output LIKE '%…（中间省略%字节）…%';

COMMENT ON TABLE public.tool_invocation IS '每次工具调用的记录：哪个工具、参数、耗时、这次调用的完整输出、错误。智能体按编号读某一次调用的输出（invocation_read）——别人已经取回的内容不必重新去取';
COMMENT ON COLUMN public.tool_invocation.output IS '这次调用的完整输出：多数工具就是交给模型的那一份，工具取回得多、只给模型看一段时是取回的全部；超过留存上限被截断时 output_truncated_bytes 大于 0';
COMMENT ON COLUMN public.tool_invocation.output_size IS '输出的字节数（留存时被截断的，是截断前的完整大小）';
COMMENT ON COLUMN public.tool_invocation.output_truncated_bytes IS '输出超过留存上限、没有存进来的字节数；0 = 完整';
