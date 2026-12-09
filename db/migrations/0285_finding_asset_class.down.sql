-- 0285 的回退：资产信息类的发现归「其他」，约束去掉 asset。
UPDATE finding SET class = 'other' WHERE class = 'asset';
ALTER TABLE finding DROP CONSTRAINT finding_class_check;
ALTER TABLE finding ADD CONSTRAINT finding_class_check
    CHECK (class IN (
        'reflected_xss', 'stored_xss', 'dom_xss', 'sql_injection', 'command_injection', 'ssti',
        'path_traversal', 'arbitrary_file_upload', 'ssrf', 'auth_bypass', 'access_control',
        'info_disclosure', 'security_misconfiguration', 'weak_credential', 'deserialization',
        'xxe', 'csrf', 'flag', 'other'
    ));
