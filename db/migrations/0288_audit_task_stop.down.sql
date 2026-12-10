UPDATE audit_log SET action = 'task.abort' WHERE action = 'task.stop';

COMMENT ON COLUMN audit_log.action IS '命名空间动词，示例: owner.abort / credential.set';
