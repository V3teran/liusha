-- 0304 回滚：工具调用记录必须属于一轮运行。回滚前先丢掉不属于任何一轮的记录（回应轮的调用）。

DELETE FROM public.tool_invocation WHERE agent_run_id IS NULL;

ALTER TABLE public.tool_invocation ALTER COLUMN agent_run_id SET NOT NULL;
