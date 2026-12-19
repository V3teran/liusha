-- 0299 知识的永久编号与采用回执。
--
-- 每条知识一个永久编号 K<seq>（建立时分配、不复用，与审批规则的 H、通用约束的 C 同一做法）：检索
-- 结果按它引用，规划者在动作上写下「这个做法出自哪几条知识」，不必照抄 UUID。存量条目按创建先后
-- 编号。
--
-- corpus_adoption 记下一次采用：哪个任务的哪个动作用到了哪条知识，后来做没做成。结局由动作在图上
-- 的结局判定（succeeded 做成 / failed 没做成），run 收尾时落定；unresolved 是还没了结——动作还在
-- 途，或没做成是因为人的决定（不算对知识的检验）。只记「检索过」说明不了知识有没有用：照它做的
-- 动作做没做成才是回执。检索结果里的「采用 N 次：做成 a、没做成 b」与经验沉淀的材料都读它。

ALTER TABLE public.corpus ADD COLUMN seq bigint;

WITH ordered AS (
    SELECT id, row_number() OVER (ORDER BY created_at, id) AS n FROM public.corpus
)
UPDATE public.corpus c SET seq = ordered.n FROM ordered WHERE c.id = ordered.id;

ALTER TABLE public.corpus ALTER COLUMN seq SET NOT NULL;
ALTER TABLE public.corpus ALTER COLUMN seq ADD GENERATED ALWAYS AS IDENTITY (SEQUENCE NAME public.corpus_seq_seq);
SELECT setval('public.corpus_seq_seq',
    coalesce((SELECT max(seq) FROM public.corpus), 1), (SELECT max(seq) IS NOT NULL FROM public.corpus));
ALTER TABLE public.corpus ADD CONSTRAINT corpus_seq_key UNIQUE (seq);

COMMENT ON TABLE public.corpus IS '跨任务长期知识：任务收尾沉淀与人工编写的方法、经验与教训；编号 K<seq>';
COMMENT ON COLUMN public.corpus.seq IS '永久编号的数字部分（K<seq>），建立时分配、不复用';

CREATE TABLE public.corpus_adoption (
    entry_id   uuid NOT NULL REFERENCES public.corpus(id) ON DELETE CASCADE,
    action_id  uuid NOT NULL REFERENCES public.exploration_node(id) ON DELETE CASCADE,
    task_id    uuid NOT NULL REFERENCES public.task(id) ON DELETE CASCADE,
    outcome    text NOT NULL DEFAULT 'unresolved',
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    settled_at timestamp with time zone,
    PRIMARY KEY (entry_id, action_id),
    CONSTRAINT corpus_adoption_outcome_check CHECK (outcome IN ('succeeded', 'failed', 'unresolved')),
    CONSTRAINT corpus_adoption_settled_check CHECK ((outcome = 'unresolved') = (settled_at IS NULL))
);

CREATE INDEX corpus_adoption_task_idx ON public.corpus_adoption (task_id);

COMMENT ON TABLE public.corpus_adoption IS '采用回执：哪个任务的哪个动作用到了哪条知识，后来做没做成。outcome：succeeded 做成 / failed 没做成 / unresolved 还没了结（动作在途，或没做成是因为人的决定）';
COMMENT ON COLUMN public.corpus_adoption.action_id IS '采用它的动作（探索图节点）；一个动作可以用到多条知识，一条知识也可以被一个任务的多个动作采用';
COMMENT ON COLUMN public.corpus_adoption.settled_at IS '结局落定的时刻（run 收尾时按动作在图上的结局判定）；未了结的为空';
