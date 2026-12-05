UPDATE public.exploration_verification
   SET outcome = 'refuted',
       evidence = (evidence - 'inconclusive_reason') || jsonb_build_object('refute_reason', evidence->>'inconclusive_reason')
 WHERE outcome = 'inconclusive';

ALTER TABLE public.exploration_verification DROP CONSTRAINT ck_exploration_verification_outcome;
ALTER TABLE public.exploration_verification
    ADD CONSTRAINT ck_exploration_verification_outcome CHECK ((outcome = ANY (ARRAY['confirmed'::text, 'refuted'::text])));

COMMENT ON COLUMN public.exploration_verification.outcome IS '验证结果：confirmed(确认)/refuted(反驳)';

UPDATE public.exploration_node
   SET metadata = (metadata - 'inconclusive_reason' - 'inconclusive_detail')
                  || jsonb_build_object('verification_status', 'refuted', 'refute_reason', metadata->>'inconclusive_reason')
                  || CASE WHEN metadata ? 'inconclusive_detail'
                          THEN jsonb_build_object('refute_detail', metadata->>'inconclusive_detail')
                          ELSE '{}'::jsonb END
 WHERE kind = 'observation' AND metadata->>'verification_status' = 'inconclusive';

ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_verification_status;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_verification_status CHECK (
        NOT (metadata ? 'verification_status')
        OR (kind = 'observation'
            AND metadata->>'verification_status' IN ('pending', 'awaiting_approval', 'confirmed', 'refuted')));

COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/awaiting_approval/confirmed/refuted，见 ck_exploration_node_verification_status）与证伪原因 refute_reason、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed、动作与假设最近一次审批的 approval_id（见 approval 表）';
