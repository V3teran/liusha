-- 0293 模型池：调用者角色 → 有序成员，取代「角色 → 三档能力 → 一个模型」。
--
-- 1. 新表 llm_pool_member(role, provider_code, tier)：一个角色的模型池就是它的全部行。
--    tier 是同一角色内的顺位（1 优先），同一顺位并行分担负载，下一顺位只在前一顺位整体
--    不可用时启用。role 是调用者角色，取值与 llm_invocation.role 同一套词（见 framework/llm
--    的 CallRole），另加 default 作为缺省池——角色没配自己的池时用它。
-- 2. llm_provider 新列 concurrency：这一行所在账号的同时在途请求上限（0 = 不限）。账号由
--    服务地址 + 密钥派生，同一账号的多个 provider 共用一份名额，所以同一账号的行要填同一个值。
-- 3. 按现有 llm_role_route 还原等价池：每个调用者角色按其原档位、原「就近降级」次序成为
--    顺位 1、2、3。
-- 4. 删掉能力档这一层：llm_role_route 表、agent_override 里残留的 complexity 自定义。
-- 5. llm_invocation.role 的 inspector 改名 chat（这个词腾出来，与模型池的角色同一套）。

-- ── 1. 模型池 ────────────────────────────────────────────────────────

CREATE TABLE public.llm_pool_member (
    role text NOT NULL,
    provider_code text NOT NULL,
    tier integer DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT llm_pool_member_pkey PRIMARY KEY (role, provider_code),
    CONSTRAINT ck_llm_pool_member_tier CHECK (tier >= 1),
    CONSTRAINT ck_llm_pool_member_role CHECK (role = ANY (ARRAY[
        'planner', 'executor', 'evaluator', 'monitor',
        'compaction', 'distill', 'chat', 'default'
    ])),
    CONSTRAINT llm_pool_member_provider_code_fkey
        FOREIGN KEY (provider_code) REFERENCES public.llm_provider(code) ON DELETE RESTRICT
);

CREATE INDEX idx_llm_pool_member_role_tier ON public.llm_pool_member (role, tier);

COMMENT ON TABLE public.llm_pool_member IS '模型池：调用者角色 → 有序成员（tier 是同一角色内的顺位，1 优先；同一顺位并行分担负载）。role 取值与 llm_invocation.role 同一套词，另加 default 作为缺省池';
COMMENT ON COLUMN public.llm_pool_member.tier IS '同一角色内的顺位：小的先用，同一顺位并行分担负载，下一顺位只在前一顺位整体不可用时启用';
COMMENT ON COLUMN public.llm_pool_member.provider_code IS '成员 provider；被模型池引用的 provider 不能删除（RESTRICT）';

-- ── 2. provider 的账号并发上限 ───────────────────────────────────────

ALTER TABLE public.llm_provider
    ADD COLUMN concurrency integer DEFAULT 4 NOT NULL,
    ADD CONSTRAINT ck_llm_provider_concurrency CHECK (concurrency >= 0);

COMMENT ON COLUMN public.llm_provider.concurrency IS '这一行所在账号的同时在途请求上限（0 = 不限）。账号由服务地址 + 密钥派生，同一账号的多个 provider 共用一份名额，同一账号的行应填同一个值';

-- ── 3. 按现有路由还原等价池 ──────────────────────────────────────────
--
-- 原解析次序（framework 的 routeCandidates）：显式档 → 就近降级 →
--   complex: complex → medium → simple
--   medium : medium  → complex → simple
--   simple : simple  → medium → complex
-- 每个调用者角色按它当时的档位取这条次序，命中的档所绑定的 provider 依次成为顺位 1、2、3。
--
-- 角色的原档位：
--   - 四个 agent 取 agent_override 里的自定义，没有则取出厂值（internal/builtin/agents/*.md：
--     planner complex、executor medium、evaluator complex、monitor medium）；
--   - compaction / distill 原为 medium（cognition 的蒸馏器与 distill 服务固定 medium）；
--   - chat 原为 simple（llmconfig 的 roleComplexityTable 里 inspector → simple）；
--   - default（缺省池）按 medium 的次序。

CREATE TEMP TABLE pool_role_complexity (role text PRIMARY KEY, complexity text NOT NULL) ON COMMIT DROP;
INSERT INTO pool_role_complexity (role, complexity) VALUES
    ('planner',    COALESCE((SELECT fields->'complexity'->>'value' FROM public.agent_override
                              WHERE agent_code='planner' AND fields ? 'complexity'), 'complex')),
    ('executor',   COALESCE((SELECT fields->'complexity'->>'value' FROM public.agent_override
                              WHERE agent_code='executor' AND fields ? 'complexity'), 'medium')),
    ('evaluator',  COALESCE((SELECT fields->'complexity'->>'value' FROM public.agent_override
                              WHERE agent_code='evaluator' AND fields ? 'complexity'), 'complex')),
    ('monitor',    COALESCE((SELECT fields->'complexity'->>'value' FROM public.agent_override
                              WHERE agent_code='monitor' AND fields ? 'complexity'), 'medium')),
    ('compaction', 'medium'),
    ('distill',    'medium'),
    ('chat',       'simple'),
    ('default',    'medium');

-- 档位的降级次序：第几顺位用哪一档。顺序即 routeCandidates 的三个分支。
CREATE TEMP TABLE pool_ladder (complexity text NOT NULL, ord integer NOT NULL, tier text NOT NULL) ON COMMIT DROP;
INSERT INTO pool_ladder (complexity, ord, tier) VALUES
    ('complex', 1, 'complex'), ('complex', 2, 'medium'), ('complex', 3, 'simple'),
    ('medium',  1, 'medium'),  ('medium',  2, 'complex'), ('medium',  3, 'simple'),
    ('simple',  1, 'simple'),  ('simple',  2, 'medium'),  ('simple',  3, 'complex');

-- 每个角色按次序取命中的档；同一 provider 在一份池里重复命中的只留最靠前的那一次，
-- 再按剩下的次序重编连续顺位（1、2、3……，不留空位）。
INSERT INTO public.llm_pool_member (role, provider_code, tier)
SELECT role, provider_code,
       ROW_NUMBER() OVER (PARTITION BY role ORDER BY ord)::integer
FROM (
    SELECT DISTINCT ON (rc.role, r.provider_code)
           rc.role, r.provider_code, l.ord
    FROM pool_role_complexity rc
    JOIN pool_ladder l ON l.complexity = rc.complexity
    JOIN public.llm_role_route r ON r.role = l.tier
    ORDER BY rc.role, r.provider_code, l.ord
) picked
ORDER BY role, ord;

-- ── 4. 删掉能力档这一层 ──────────────────────────────────────────────

DROP TABLE public.llm_role_route;

-- agent 的档位自定义随之作废：字段已不存在，保留只会让「出厂值 + 自定义」的读出多一条死键。
UPDATE public.agent_override
SET fields = fields - 'complexity', updated_at = now()
WHERE fields ? 'complexity';

DELETE FROM public.agent_override WHERE fields = '{}'::jsonb;

-- ── 5. inspector 改名 chat ──────────────────────────────────────────
--
-- 与模型池的角色同一套词：同一个调用方在审计里叫什么，就在池里叫什么。

UPDATE public.llm_invocation SET role = 'chat' WHERE role = 'inspector';
