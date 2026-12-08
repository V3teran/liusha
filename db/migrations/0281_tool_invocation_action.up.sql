-- 0281 工具调用记录记下是哪个动作调的。观察由动作产出，动作做过哪些调用此前只能靠模型在观察里
-- 写明出处——实测引用了同一份资料的 6 条观察里只有 1 条写了。归属由系统在调用发生时记下：从一条
-- 观察（或结果）沿推导关系找到产出它的动作，就能列出它背后的调用，不靠模型自觉。
--
-- 只有执行者的调用属于某个动作；评估者、规划者、监察者的调用为空。节点被删除时只清掉归属，
-- 记录本身照留。
ALTER TABLE public.tool_invocation
    ADD COLUMN action_id uuid REFERENCES public.exploration_node(id) ON DELETE SET NULL;

CREATE INDEX tool_invocation_action_idx ON public.tool_invocation USING btree (action_id) WHERE action_id IS NOT NULL;

COMMENT ON COLUMN public.tool_invocation.action_id IS '做这次调用的动作（执行者执行动作时的调用）；其余角色的调用为空';
