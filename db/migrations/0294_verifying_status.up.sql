-- 0294 评估者验证状态落图：「验证中」状态 + 失败次数 metadata
--
-- 1. 验证状态新增 verifying（验证中）：评估者从 pending 抢占到 verifying，完成后迁移到
--    confirmed/refuted/inconclusive，失败超上限迁移到 inconclusive(judge_unavailable)。
--    与动作的 running 同一模式——新 run 开始时把本任务遗留的 verifying 交还 pending，
--    恢复监控把它算作在途，不会重投正在验证的假设。
-- 2. verify_attempts 记在节点 metadata 上（同 state_reason）：评估者每次失败递增，达上限即
--    标记出圈；结论沿用时不递增——它是节省模型调用的缓存，不是对主张的评判。
--    进程内计数（verifyAttempts map）不跨 run，重启后从 0 开始，导致同一假设无限重试；
--    写进节点后整个任务共享同一份计数，重试上限跨 run 有效。
-- 3. verify_claimed_by 记认领者（agent_run.id），新 run 开始时按它交还。

ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_verification_status;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_verification_status CHECK (
        NOT (metadata ? 'verification_status')
        OR (kind = 'observation'
            AND metadata->>'verification_status' IN (
                'pending', 'awaiting_approval', 'verifying',
                'confirmed', 'refuted', 'inconclusive'
            )));

COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/awaiting_approval/verifying/confirmed/refuted/inconclusive，见 ck_exploration_node_verification_status）——verifying 时 verify_claimed_by 记认领者 agent_run.id，verify_attempts 记累计失败次数；可沿用的结论另记验证键 claim_hash（陈述+配方的哈希，同键的假设沿用这条结论）；证伪的原因 refute_reason / 理由 refute_detail、无定论的原因 inconclusive_reason / 说明 inconclusive_detail、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed、动作与假设最近一次审批的 approval_id（见 approval 表）';
