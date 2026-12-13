-- 0293 回滚：恢复「角色 → 三档能力 → 一个模型」。
--
-- 模型池到档位是一对多的反解，必然有损：这里按「各档位当时最可能的归属角色」取它的首名
-- 成员——complex 取 planner 的首名、medium 取 executor（没有则 monitor）的首名、simple 取 chat
-- 的首名。丢掉的是同一档里的备份成员与各角色的差别配置；它们在旧模型里本来也表达不出来。
-- agent_override 里被清掉的 complexity 自定义不恢复（旧值不必留，按出厂值起算）。

UPDATE public.llm_invocation SET role = 'inspector' WHERE role = 'chat';

CREATE TABLE public.llm_role_route (
    role text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    provider_code text NOT NULL,
    CONSTRAINT llm_role_route_pkey PRIMARY KEY (role),
    CONSTRAINT llm_role_route_role_check CHECK (role = ANY (ARRAY['simple', 'medium', 'complex'])),
    CONSTRAINT llm_role_route_provider_code_fkey
        FOREIGN KEY (provider_code) REFERENCES public.llm_provider(code) ON DELETE RESTRICT
);

WITH first_member AS (
    SELECT DISTINCT ON (role) role, provider_code
    FROM public.llm_pool_member
    WHERE role IN ('planner', 'executor', 'monitor', 'chat')
    ORDER BY role, tier ASC, provider_code ASC
)
INSERT INTO public.llm_role_route (role, provider_code)
SELECT 'complex', provider_code FROM first_member WHERE role = 'planner'
UNION ALL
SELECT 'medium', provider_code FROM first_member WHERE role = 'executor'
UNION ALL
SELECT 'medium', provider_code FROM first_member WHERE role = 'monitor'
    AND NOT EXISTS (SELECT 1 FROM first_member WHERE role = 'executor')
UNION ALL
SELECT 'simple', provider_code FROM first_member WHERE role = 'chat';

DROP TABLE public.llm_pool_member;

ALTER TABLE public.llm_provider
    DROP CONSTRAINT ck_llm_provider_concurrency,
    DROP COLUMN concurrency;
