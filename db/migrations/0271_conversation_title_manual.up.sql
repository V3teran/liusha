-- 0271 对话记下标题是不是人改的。
--
-- 对话升级成任务时由模型生成标题、异步回填。此前回填的前提是「标题仍是生成开始时那一版」：
-- 防住了生成期间的改名，防不住生成开始之前的改名——纯聊天对话先被改过名、之后在对话里升级成
-- 任务，生成开始时读到的就是手工标题，照样被覆盖。改为标题记下是谁写的：人改过的，自动生成的
-- 一律不覆盖（生成期间改名也由这一条拦下，不再另比对标题）。
--
-- 存量回填：库里没记过标题是谁写的，只能推断。往后还会生成标题的只有没有任务的对话（升级成任务
-- 时生成）；它们的标题是建对话时取的首条消息摘要（前 40 字；纯附件消息取「[附件] 文件名、…」，
-- 与 dispatch.BriefTitle / effectiveBrief 同一规则），从没被生成过——与摘要不同的只能是人改的。
-- 有任务的对话标题已经生成过、也不会再生成，自动与手工分不清，按自动记。推断宁可多记人工：
-- 误记的代价只是这个对话升级时不换成生成的标题（如任务被删后的对话留着当初生成的标题）。

ALTER TABLE public.conversation ADD COLUMN title_manual boolean NOT NULL DEFAULT false;

WITH first_message AS (
    SELECT DISTINCT ON (m.conversation_id) m.conversation_id, m.content, m.metadata
    FROM public.message m
    WHERE m.role = 'user' AND m.kind = 'message'
    ORDER BY m.conversation_id, m.seq
), brief AS (
    SELECT f.conversation_id,
        CASE
            WHEN btrim(f.content, E' \t\n\r\f\v') = ''
                AND jsonb_typeof(f.metadata -> 'attachments') = 'array'
                AND jsonb_array_length(f.metadata -> 'attachments') > 0
            THEN '[附件] ' || (
                SELECT string_agg(a.ref ->> 'name', '、' ORDER BY a.ord)
                FROM jsonb_array_elements(f.metadata -> 'attachments') WITH ORDINALITY AS a(ref, ord))
            ELSE f.content
        END AS text
    FROM first_message f
)
UPDATE public.conversation c
SET title_manual = true
FROM brief b
WHERE b.conversation_id = c.id
  AND c.task_id IS NULL
  AND c.title IS NOT NULL
  AND c.title IS DISTINCT FROM left(b.text, 40);

COMMENT ON COLUMN public.conversation.title_manual IS '标题是人改的（PATCH /conversations/:id）；为 true 时自动生成的标题不回填';
