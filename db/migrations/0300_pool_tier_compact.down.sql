-- 0300 回滚：回到不校验顺位连续之前。合上的空档没有含义，不恢复。

COMMENT ON COLUMN public.llm_pool_member.tier IS '同一角色内的顺位：小的先用，同一顺位并行分担负载，下一顺位只在前一顺位整体不可用时启用';
