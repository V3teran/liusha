-- 漏洞台账加一个类别 asset（资产信息）：任务目标点名要的清单或版本（如「列出全部接口及是否
-- 需要登录」）坐实后进台账，优先级为 info。此前词表里只有风险类别，这类结论只能归「其他」。
ALTER TABLE finding DROP CONSTRAINT finding_class_check;
ALTER TABLE finding ADD CONSTRAINT finding_class_check
    CHECK (class IN (
        'reflected_xss', 'stored_xss', 'dom_xss', 'sql_injection', 'command_injection', 'ssti',
        'path_traversal', 'arbitrary_file_upload', 'ssrf', 'auth_bypass', 'access_control',
        'info_disclosure', 'security_misconfiguration', 'weak_credential', 'deserialization',
        'xxe', 'csrf', 'flag', 'asset', 'other'
    ));
