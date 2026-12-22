-- 0306 回滚：去掉会话给助手选的模型与思考深度。

ALTER TABLE public.conversation
    DROP CONSTRAINT ck_conversation_assistant_reasoning_effort,
    DROP COLUMN assistant_reasoning_effort,
    DROP COLUMN assistant_model;
