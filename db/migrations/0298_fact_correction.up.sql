-- 0298 事实的更正批注（节点 metadata 的 fact_corrected）。
--
-- 事实写入即终态，但「写入时成立」不等于「此后一直成立」：身份失效、入口关闭之后，旧事实若仍
-- 摆在规划者眼前当真用，据它排的动作白跑。规划层判定一条事实不再成立时给它加批注
-- （{"by_observation": …, "reason": …, "at": …}），旧值不删不改——它是写入那一刻的世界状态；
-- 被更正的事实退出规划的基底，它上面的线索按「前提已证伪」关闭。
--
-- 批注只落在事实观察上（没有验证状态的观察），且必须带更正者与理由。

ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_fact_corrected CHECK (
        NOT (metadata ? 'fact_corrected')
        OR (kind = 'observation'
            AND NOT (metadata ? 'verification_status')
            AND jsonb_typeof(metadata -> 'fact_corrected') = 'object'
            AND metadata -> 'fact_corrected' ? 'by_observation'
            AND metadata -> 'fact_corrected' ? 'reason'
            AND metadata -> 'fact_corrected' ? 'at'));

COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/awaiting_approval/verifying/confirmed/refuted/inconclusive，见 ck_exploration_node_verification_status）——verifying 时 verify_claimed_by 记认领者 agent_run.id，verify_attempts 记累计失败次数；可沿用的结论另记验证键 claim_hash（陈述+配方的哈希，同键的假设沿用这条结论）；证伪的原因 refute_reason / 理由 refute_detail、无定论的原因 inconclusive_reason / 说明 inconclusive_detail、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed、事实观察的更正批注 fact_corrected（更正者 / 理由 / 时刻，见 ck_exploration_node_fact_corrected）、动作与假设最近一次审批的 approval_id（见 approval 表）';
