-- 0276 假设的「无定论」：没被检验就出圈的主张单独成一个验证状态，不再混在「已证伪」里。
--
-- 已证伪（refuted）是主张连同它的配方经检验没有成立；无定论（inconclusive）是主张没有被检验——
-- 验证要做的一步被人驳回（not_approved）、评估环节没跑通（judge_unavailable）——既不是真也不是假。
-- 此前两者同为 refuted，靠 refute_reason 区分：界面把人不允许复现的主张标成「已证伪」，经验
-- 沉淀把一次评估超时当作走错了的弯路学进知识库。无定论的原因与说明记在 inconclusive_reason /
-- inconclusive_detail，与证伪的 refute_reason / refute_detail 分开：读的人从键名就知道主张检验过没有。

ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_verification_status;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_verification_status CHECK (
        NOT (metadata ? 'verification_status')
        OR (kind = 'observation'
            AND metadata->>'verification_status' IN ('pending', 'awaiting_approval', 'confirmed', 'refuted', 'inconclusive')));

UPDATE public.exploration_node
   SET metadata = (metadata - 'refute_reason' - 'refute_detail')
                  || jsonb_build_object('verification_status', 'inconclusive', 'inconclusive_reason', metadata->>'refute_reason')
                  || CASE WHEN metadata ? 'refute_detail'
                          THEN jsonb_build_object('inconclusive_detail', metadata->>'refute_detail')
                          ELSE '{}'::jsonb END
 WHERE kind = 'observation'
   AND metadata->>'verification_status' = 'refuted'
   AND metadata->>'refute_reason' IN ('judge_unavailable', 'not_approved');

COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/awaiting_approval/confirmed/refuted/inconclusive，见 ck_exploration_node_verification_status）与证伪的原因 refute_reason / 理由 refute_detail、无定论的原因 inconclusive_reason / 说明 inconclusive_detail、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed、动作与假设最近一次审批的 approval_id（见 approval 表）';

ALTER TABLE public.exploration_verification DROP CONSTRAINT ck_exploration_verification_outcome;
ALTER TABLE public.exploration_verification
    ADD CONSTRAINT ck_exploration_verification_outcome CHECK (outcome IN ('confirmed', 'refuted', 'inconclusive'));

UPDATE public.exploration_verification
   SET outcome = 'inconclusive',
       evidence = (evidence - 'refute_reason') || jsonb_build_object('inconclusive_reason', evidence->>'refute_reason')
 WHERE outcome = 'refuted' AND evidence->>'refute_reason' = 'judge_unavailable';

COMMENT ON COLUMN public.exploration_verification.outcome IS '验证结果：confirmed(坐实)/refuted(证伪：检验过、没成立)/inconclusive(无定论：评估环节没跑通，主张没被检验)';
