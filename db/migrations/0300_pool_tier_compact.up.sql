-- 0300 模型池的顺位合上空档。
--
-- 顺位是同一角色内从 1 起的完整次序：取模型只看谁顺位小，空档没有含义。此前池页面移除成员时，
-- 后面的成员留在原来的顺位上（删掉顺位 1 的成员，顺位 2 的原地不动），库里因此留下空档，页面上
-- 是一个配不了的「顺位 1」。存量按角色重新编号：先后不变，只把空档合上。此后保存模型池时校验
-- 顺位从 1 起连续（llmconfig 的 SetPool），池页面上的操作也不再留空档。

WITH ranked AS (
    SELECT role, provider_code, dense_rank() OVER (PARTITION BY role ORDER BY tier) AS tier
    FROM public.llm_pool_member
)
UPDATE public.llm_pool_member AS m
SET tier = ranked.tier
FROM ranked
WHERE m.role = ranked.role AND m.provider_code = ranked.provider_code AND m.tier <> ranked.tier;

COMMENT ON COLUMN public.llm_pool_member.tier IS '同一角色内的顺位：从 1 起连续（保存时校验），小的先用，同一顺位并行分担负载，下一顺位只在前一顺位整体不可用时启用';
