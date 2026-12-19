-- 0298 回滚：删除事实更正批注的约束（节点上已有的批注键一并清掉，回滚到「事实写入即终态」）
ALTER TABLE public.exploration_node DROP CONSTRAINT IF EXISTS ck_exploration_node_fact_corrected;
UPDATE public.exploration_node SET metadata = metadata - 'fact_corrected' WHERE metadata ? 'fact_corrected';
