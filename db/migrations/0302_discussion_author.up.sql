-- 作者名留作展示快照，撤回权限只认账号主键。同名新账号不能撤回旧消息。
ALTER TABLE message ADD COLUMN discussion_author_id bigint REFERENCES account(id) ON DELETE SET NULL;
CREATE INDEX message_discussion_author_idx ON message (discussion_author_id) WHERE discussion_author_id IS NOT NULL;
