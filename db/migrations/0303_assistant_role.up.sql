-- 0303 模型池的角色 chat 改名 assistant。
--
-- 会话里回答问题的成员统一叫助手（assistant）：回答、意图分类与会话标题这三个调用都走助手的模型池。
-- 池的角色与调用记录里的调用方标签（llm_invocation.role）是同一套词，一并改名，不留旧名。
-- llm_invocation.role 没有词表约束（取值随代码词表走），只改写存量；模型池的词表约束先删、改名后再按新词表建。

ALTER TABLE public.llm_pool_member DROP CONSTRAINT ck_llm_pool_member_role;

UPDATE public.llm_pool_member SET role = 'assistant' WHERE role = 'chat';
UPDATE public.llm_invocation SET role = 'assistant' WHERE role = 'chat';

ALTER TABLE public.llm_pool_member
    ADD CONSTRAINT ck_llm_pool_member_role CHECK (role = ANY (ARRAY[
        'planner', 'executor', 'evaluator', 'monitor',
        'compaction', 'distill', 'assistant', 'default'
    ]));
