-- 只重建空表：0201 归档的旧提示词在升级时已随表删除，降级找不回。
CREATE TABLE public.agent_prompt_archive (
    agent_code text NOT NULL PRIMARY KEY,
    prompt text NOT NULL,
    archived_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT agent_prompt_archive_agent_code_check CHECK ((agent_code = ANY (ARRAY['planner'::text, 'executor'::text, 'evaluator'::text, 'monitor'::text])))
);
COMMENT ON TABLE public.agent_prompt_archive IS '升级前用户自定义过的整份提示词：提示词拆分为章程与契约后无法自动拆分，归档原文待用户对照处理';
