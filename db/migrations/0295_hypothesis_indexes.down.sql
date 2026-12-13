-- 0295 回滚：删除假设的部分索引
DROP INDEX IF EXISTS public.idx_expl_node_claim_hash;
DROP INDEX IF EXISTS public.idx_expl_node_hyp_verifying;
DROP INDEX IF EXISTS public.idx_expl_node_hyp_pending;
