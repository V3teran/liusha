-- 0303 回滚：模型池的角色 assistant 改回 chat。

ALTER TABLE public.llm_pool_member DROP CONSTRAINT ck_llm_pool_member_role;

UPDATE public.llm_pool_member SET role = 'chat' WHERE role = 'assistant';
UPDATE public.llm_invocation SET role = 'chat' WHERE role = 'assistant';

ALTER TABLE public.llm_pool_member
    ADD CONSTRAINT ck_llm_pool_member_role CHECK (role = ANY (ARRAY[
        'planner', 'executor', 'evaluator', 'monitor',
        'compaction', 'distill', 'chat', 'default'
    ]));
