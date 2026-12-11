-- 人停止任务在各层只有一个名字 stop：控制接口的 action（原 terminate）、任务的结束原因（stopped，
-- 迁移 0283 已定）、审计动作（原 task.abort）。存量审计记录同一迁移改写，不留旧值；
-- 列注释里的示例也换成现行的动作。
UPDATE audit_log SET action = 'task.stop' WHERE action = 'task.abort';

COMMENT ON COLUMN audit_log.action IS '命名空间动词，示例: task.stop / credential.set';
