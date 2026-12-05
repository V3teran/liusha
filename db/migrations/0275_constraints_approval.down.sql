DROP TRIGGER trg_expl_node_withdraw_approval ON public.exploration_node;
DROP FUNCTION public.withdraw_pending_approval();
DROP TABLE public.approval;
UPDATE public.exploration_node SET state = 'aborted' WHERE state = 'awaiting_approval';
UPDATE public.exploration_node SET metadata = jsonb_set(metadata, '{verification_status}', '"pending"')
 WHERE metadata->>'verification_status' = 'awaiting_approval';
ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_verification_status;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_verification_status CHECK (
        NOT (metadata ? 'verification_status')
        OR (kind = 'observation'
            AND metadata->>'verification_status' IN ('pending', 'confirmed', 'refuted')));
COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/confirmed/refuted，见 ck_exploration_node_verification_status）与证伪原因 refute_reason、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed';
ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_state;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_state CHECK ((state IS NULL) OR (state = ANY (ARRAY['open'::text, 'running'::text, 'completed'::text, 'failed'::text, 'exhausted'::text, 'aborted'::text, 'rejected'::text])));
ALTER TABLE public.cron_schedule DROP COLUMN constraints;
ALTER TABLE public.assignment DROP COLUMN constraints;
DROP TABLE public.approval_rule;
DROP TABLE public.standing_constraint;
