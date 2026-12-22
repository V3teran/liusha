-- 群主绑定账号主键。不从历史消息或当前登录人推测创建者；账号删除后，同名新账号不继承管理权。
ALTER TABLE conversation ADD COLUMN owner_account_id bigint REFERENCES account(id) ON DELETE SET NULL;

-- 升级前建立的会话没有记下创建者。控制面是单管理员的：账号表里恰好只有一行时，这些会话没有别的
-- 归属——人工发起的只能是它登录建的，系统代建的（定时下发、代理捕获）也归它——所以归它，不留给
-- 「群主待确认」、谁都没法在这些工作群里发公告。账号不是恰好一个（零个或多个）就没有可靠的归属，
-- 留空。
UPDATE conversation SET owner_account_id = (SELECT id FROM account)
WHERE (SELECT count(*) FROM account) = 1;

-- 删除也是一次变更，旧版本不能在删除后重新生效。
CREATE TABLE conversation_announcement (
    conversation_id uuid NOT NULL REFERENCES conversation(id) ON DELETE CASCADE,
    version bigint NOT NULL CHECK (version > 0),
    content text NOT NULL,
    actor text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    deleted boolean NOT NULL,
    PRIMARY KEY (conversation_id, version),
    CHECK (deleted = (content = ''))
);
