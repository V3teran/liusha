-- 任务结束的原因成为一个类别（ending），与它的说明（ending_note）分开记。
--
-- 此前只有被终止的任务记原因（abort_reason，一段文字），正常结束的什么都不记：动作预算用尽
-- 与规划收敛都落 completed，看任务行分不出「做完了」与「预算到了被迫停下」。现在每个结束的
-- 任务都有类别：converged（规划收敛）、budget（动作预算用尽）、timeout（运行超时）、stopped
-- （人停止）、failed（执行出错、无法开始）、retries（中断次数达上限）。说明是给人看的细节
-- （出错的原因、超时的阶段），类别才是程序判断的依据。状态（active / completed / aborted）
-- 不变：它驱动流程，类别说明结局。
ALTER TABLE task RENAME COLUMN abort_reason TO ending_note;
ALTER TABLE task ADD COLUMN ending text DEFAULT ''::text NOT NULL;

-- 存量：已结束的任务按时间线上最后一个终态节点的停止原因与原来的终止原因推断类别。
UPDATE task t SET ending = CASE
    WHEN t.status = 'completed' AND EXISTS (
        SELECT 1 FROM conversation c JOIN message m ON m.conversation_id = c.id
         WHERE c.task_id = t.id AND m.metadata->>'kind' = 'task_status'
           AND m.metadata->>'stop_reason' = 'action_budget_reached') THEN 'budget'
    WHEN t.status = 'completed' THEN 'converged'
    WHEN t.ending_note = '用户手动停止' THEN 'stopped'
    WHEN t.ending_note LIKE '任务运行超时%' THEN 'timeout'
    WHEN t.ending_note LIKE 'runner 连续中断%' THEN 'retries'
    ELSE 'failed'
END
WHERE t.status <> 'active';

ALTER TABLE task ADD CONSTRAINT ck_task_ending CHECK (
    (status = 'active' AND ending = '')
    OR (status = 'completed' AND ending IN ('converged', 'budget'))
    OR (status = 'aborted' AND ending IN ('timeout', 'stopped', 'failed', 'retries'))
);

COMMENT ON COLUMN task.ending IS '任务结束的原因：converged（规划收敛）/ budget（动作预算用尽）落 completed；timeout / stopped / failed / retries 落 aborted；进行中为空，续接重开时清空（见 ck_task_ending）';
COMMENT ON COLUMN task.ending_note IS '结束原因的说明（出错的原因、超时的阶段等，给人看）；进行中为空，续接重开时清空';
