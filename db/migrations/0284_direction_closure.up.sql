-- 方向的关闭成为方向上的一条批注（metadata.direction_closed：类别、理由、达成时支撑它的结果），
-- 节点的终态是它的投影。开与关只看这条批注：任务结束不再替方向下结论。
--
-- 存量里关闭过的方向有两种来路：
--   - 规划者关闭的：终态加 state_reason（关闭的理由）——补上批注，类别按终态读回
--     （completed 达成、exhausted 走到头、aborted 放弃）；
--   - 任务结束时被系统改写的：终态而没有 state_reason（完成落 exhausted、终止落 aborted）——
--     那不是谁交代过的结论，回到 open：它们就是任务结束时没有交代的方向，结算里如实列出，
--     任务重开后接着交代。
UPDATE exploration_node
   SET metadata = metadata || jsonb_build_object('direction_closed', jsonb_build_object(
           'kind', CASE state WHEN 'completed' THEN 'reached' WHEN 'exhausted' THEN 'exhausted' ELSE 'abandoned' END,
           'reason', metadata->>'state_reason'))
            - 'state_reason'
 WHERE kind = 'objective' AND metadata->>'source_type' = 'planner'
   AND state <> 'open' AND coalesce(metadata->>'state_reason', '') <> '';

UPDATE exploration_node
   SET state = 'open'
 WHERE kind = 'objective' AND metadata->>'source_type' = 'planner'
   AND state <> 'open' AND NOT (metadata ? 'direction_closed');
