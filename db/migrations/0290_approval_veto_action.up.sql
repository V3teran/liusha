-- 0290 驳回时可以连动作一起否决。
--
-- 人驳回执行者的一次申请时，此前只有一种含义：这一调用不做，动作的其余部分照常做完。有些申请
-- 人不要的不是这一步，而是整个动作（例如动作的一半就是这一步）；此前只能驳回，动作带着理由继续
-- 做，要拦住它得等它回到待执行或执行中再去探索图里否决。现在审批处可以直接「否决动作」：审批照常
-- 记成已驳回（同样的操作在本任务里不再执行），veto_action 记下人连动作一起否决了，执行者认领后
-- 只交回已经查明的事实，动作以被人否决收尾。只有驳回执行者的申请可以这样记（假设的申请驳回后
-- 本来就落为无定论）。存量为 false：此前的驳回都只是驳回那一调用。

ALTER TABLE public.approval ADD COLUMN veto_action boolean DEFAULT false NOT NULL;

-- 连动作一起否决只对执行者的已驳回审批成立：约束把它钉在数据上。
ALTER TABLE public.approval
    ADD CONSTRAINT ck_approval_veto_action CHECK (NOT veto_action OR (requested_by = 'executor' AND status = 'rejected'));

COMMENT ON COLUMN public.approval.veto_action IS '人驳回这次申请时连动作一起否决了：只对执行者的已驳回审批为真；执行者认领后只交回已查明的事实，动作以被人否决收尾';
