-- 0281 的回退：去掉动作归属列（索引与外键随列删除）。
ALTER TABLE public.tool_invocation DROP COLUMN action_id;
