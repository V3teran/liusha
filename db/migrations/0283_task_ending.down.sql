-- 0283 的回退：只留终止原因的文字。
ALTER TABLE task DROP CONSTRAINT ck_task_ending;
UPDATE task SET ending_note = '' WHERE status <> 'aborted';
ALTER TABLE task DROP COLUMN ending;
ALTER TABLE task RENAME COLUMN ending_note TO abort_reason;
COMMENT ON COLUMN task.abort_reason IS '任务终止（aborted）的原因；进行中与已完成的任务为空，续接重开时清空';
