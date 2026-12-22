-- 0304 工具调用记录可以不属于任何一轮运行。
--
-- 工作成员被群里点名之后的回应（见 internal/discussion）是只读的一轮推理，不是任务的认知循环：
-- 它不持有任务、不计入运行恢复器的重投次数，没有 agent_run。它读图面、查记录的调用照样留档——
-- 回应说了什么、依据是哪次调用读到的，要查得到。agent_run_id 为空即「不属于一轮运行的调用」。

ALTER TABLE public.tool_invocation ALTER COLUMN agent_run_id DROP NOT NULL;
