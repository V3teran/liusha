-- 0295 假设的两类查询补部分索引（迁移在事务里执行，不用 CONCURRENTLY）。
--
-- 1. 评估者批量认领（ClaimPendingHypotheses）：
--      SELECT … WHERE task_id=$1 AND kind='observation'
--        AND metadata->>'verification_status' = 'pending'
--      ORDER BY created_at, id LIMIT $2 FOR UPDATE SKIP LOCKED
--    新 run 交还遗留的 verifying 假设同理。此前走 idx_expl_node_task_kind，扫遍任务的
--    全部观察再按 metadata 过滤。
CREATE INDEX idx_expl_node_hyp_pending
    ON public.exploration_node (task_id, created_at, id)
    WHERE kind = 'observation'
      AND metadata->>'verification_status' = 'pending';

CREATE INDEX idx_expl_node_hyp_verifying
    ON public.exploration_node (task_id, created_at, id)
    WHERE kind = 'observation'
      AND metadata->>'verification_status' = 'verifying';

-- 2. 按验证键沿用既有结论（FindSettledByClaimHash）：每验证一条假设查一次
--      WHERE task_id=$1 AND kind='observation' AND metadata->>'claim_hash' = $2
--    键只写在可沿用的结论上，索引只收带键的假设。
CREATE INDEX idx_expl_node_claim_hash
    ON public.exploration_node (task_id, (metadata->>'claim_hash'))
    WHERE kind = 'observation'
      AND metadata->>'claim_hash' IS NOT NULL;
