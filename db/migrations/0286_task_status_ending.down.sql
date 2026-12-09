-- 0286 的回退：节点上的结束原因换回认知循环的停止原因（只有完成与超时节点曾经带它）。
UPDATE message
   SET metadata = (metadata - 'ending') || jsonb_build_object('stop_reason',
       CASE WHEN metadata->>'ending' = 'budget' THEN 'action_budget_reached' ELSE 'task_converged' END)
 WHERE metadata->>'kind' = 'task_status' AND metadata->>'status' = 'completed';

UPDATE message
   SET metadata = (metadata - 'ending') || jsonb_build_object('stop_reason', 'context_cancelled')
 WHERE metadata->>'kind' = 'task_status' AND metadata->>'status' = 'aborted' AND metadata->>'ending' = 'timeout';

UPDATE message
   SET metadata = metadata - 'ending'
 WHERE metadata->>'kind' = 'task_status' AND metadata ? 'ending';

-- 轮数换回步数的名字。
UPDATE message
   SET metadata = (metadata - 'rounds') || jsonb_build_object('steps', metadata->'rounds')
 WHERE metadata->>'kind' = 'task_status' AND metadata ? 'rounds';
