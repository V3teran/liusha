-- 时间线上任务结束的节点改记任务的结束原因（ending，与 task.ending 同一组取值），不再记认知循环
-- 内部的停止原因（stop_reason）。
--
-- 此前完成与超时节点带的是循环的停止原因：超时终止的任务，循环看到的是 ctx 被取消，节点写着
-- 「执行被取消」，读起来像被人停掉；人停止与中断次数达上限的节点什么原因都不带。结束原因是任务
-- 自己记下的结局，节点照它写。
--
-- 存量按节点自己能推出的事实换算：完成节点按原停止原因分规划收敛与动作预算用尽；终止节点的
-- 正文各写者不同——人停止写「任务已停止」，中断次数达上限的说明以「runner 连续中断」开头，
-- 其余「任务已终止」来自运行超时。
--
-- 同一批节点上的推理步数（steps）改称轮数（rounds）：一个智能体的一次运行是一轮，里面一步一步，
-- 这个数数的一直是轮。计数的口径没变，只换名字。
UPDATE message
   SET metadata = (metadata - 'steps') || jsonb_build_object('rounds', metadata->'steps')
 WHERE metadata->>'kind' = 'task_status' AND metadata ? 'steps';

UPDATE message
   SET metadata = (metadata - 'stop_reason') || jsonb_build_object('ending',
       CASE WHEN metadata->>'stop_reason' = 'action_budget_reached' THEN 'budget' ELSE 'converged' END)
 WHERE metadata->>'kind' = 'task_status' AND metadata->>'status' = 'completed';

UPDATE message
   SET metadata = (metadata - 'stop_reason') || jsonb_build_object('ending',
       CASE
           WHEN content = '任务已停止' THEN 'stopped'
           WHEN metadata->>'reason' LIKE 'runner 连续中断%' THEN 'retries'
           ELSE 'timeout'
       END)
 WHERE metadata->>'kind' = 'task_status' AND metadata->>'status' = 'aborted';

UPDATE message
   SET metadata = metadata - 'stop_reason'
 WHERE metadata->>'kind' = 'task_status' AND metadata ? 'stop_reason';
