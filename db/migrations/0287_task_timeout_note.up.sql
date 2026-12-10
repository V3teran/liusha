-- 超时结束的任务，结束说明（ending_note，给人看的）曾写进认知循环内部的停止原因：0.20 起是
-- 「context_cancelled」，此前是「任务运行超时（context_cancelled）」——超时时循环看到的只是 ctx
-- 被取消，读起来像被人停掉。存量改写成人话：到了哪个上限、改哪个配置（当时的上限值已不可考）。
UPDATE task
   SET ending_note = '运行时长达到上限（配置项 runner.agent_run_timeout_seconds）'
 WHERE ending = 'timeout'
   AND (ending_note = 'context_cancelled' OR ending_note LIKE '任务运行超时%');
