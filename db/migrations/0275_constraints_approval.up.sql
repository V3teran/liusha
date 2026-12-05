-- 0275 约束与人工审批。
--
-- 约束：工作必须守在什么边界内、要注意什么。四个智能体都遵守，监察者否决违反约束的动作。
--   通用约束（standing_constraint）对全部任务生效，按条目管理；批次约束是新建任务时为这一批
--   写的一段文字（assignment.constraints），定时模板带一份、每次触发复制进新批次。
-- 审批规则（approval_rule）：做哪类操作之前要先经人批准。执行者只能引用一条适用于本任务的
--   规则发起审批，系统当场校验——没有规则就没有审批。
-- 审批（approval）：一次具体的申请。动作的申请带着要执行的那一个工具调用与挂起时的检查点
--   （接着跑所需的对话，由运行时交出），
--   人决定后执行者从断点继续：批准则系统原样执行这一个调用，驳回则这一调用不执行、执行者带着
--   理由做完动作的其余部分（驳回的是这一次调用，不是动作）；假设的申请审的是它的复现配方——
--   执行者上报时申请，执行者没申请的由评估者在复现之前核对、补上（人批准之前不复现）。
--
-- 约束与规则的编号（C1… / H1…）取自 identity 列：建立时分配、永不复用——运行中调整顺序或
-- 删掉一条，已经写进提示词与申请里的编号也不会改指别的条目。

CREATE TABLE public.standing_constraint (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    seq bigint GENERATED ALWAYS AS IDENTITY,
    body text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT standing_constraint_pkey PRIMARY KEY (id),
    CONSTRAINT standing_constraint_seq_key UNIQUE (seq),
    CONSTRAINT ck_standing_constraint_body CHECK (btrim(body) <> '' AND char_length(body) <= 500)
);

COMMENT ON TABLE public.standing_constraint IS '通用约束：全部任务、四个智能体都遵守；编号 C<seq>';
COMMENT ON COLUMN public.standing_constraint.seq IS '永久编号的数字部分（C<seq>），建立时分配、不复用';

CREATE TABLE public.approval_rule (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    seq bigint GENERATED ALWAYS AS IDENTITY,
    name text NOT NULL,
    condition text NOT NULL,
    scenarios text[],
    enabled boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT approval_rule_pkey PRIMARY KEY (id),
    CONSTRAINT approval_rule_seq_key UNIQUE (seq),
    CONSTRAINT ck_approval_rule_name CHECK (btrim(name) <> '' AND char_length(name) <= 40),
    CONSTRAINT ck_approval_rule_condition CHECK (btrim(condition) <> '' AND char_length(condition) <= 500),
    CONSTRAINT ck_approval_rule_scenarios CHECK (scenarios IS NULL OR cardinality(scenarios) > 0)
);

COMMENT ON TABLE public.approval_rule IS '审批规则：哪类操作执行前要先经人批准；编号 H<seq>';
COMMENT ON COLUMN public.approval_rule.condition IS '触发条件：什么样的操作要先申请批准';
COMMENT ON COLUMN public.approval_rule.scenarios IS '适用场景的 code；NULL = 全部任务（含无场景的任务）。被引用的场景不能删除';

ALTER TABLE public.assignment ADD COLUMN constraints text DEFAULT ''::text NOT NULL;
ALTER TABLE public.assignment ADD CONSTRAINT ck_assignment_constraints CHECK (char_length(constraints) <= 2000);
COMMENT ON COLUMN public.assignment.constraints IS '批次约束：这一批任务的范围与注意点；空 = 只遵守通用约束';

ALTER TABLE public.cron_schedule ADD COLUMN constraints text DEFAULT ''::text NOT NULL;
ALTER TABLE public.cron_schedule ADD CONSTRAINT ck_cron_schedule_constraints CHECK (char_length(constraints) <= 2000);
COMMENT ON COLUMN public.cron_schedule.constraints IS '每次触发复制进新批次的批次约束';

ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_state;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_state CHECK ((state IS NULL) OR (state = ANY (ARRAY['open'::text, 'running'::text, 'awaiting_approval'::text, 'completed'::text, 'failed'::text, 'exhausted'::text, 'aborted'::text, 'rejected'::text])));
COMMENT ON COLUMN public.exploration_node.state IS 'action/objective 的状态：open/running/awaiting_approval（action 专用：执行者申请批准后挂起，等人决定）/completed/failed/exhausted/aborted（没做完即被收回，不含对错判断）/rejected（action 专用：被监察者或用户否决，见 metadata.rejected_by）';

ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_verification_status;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_verification_status CHECK (
        NOT (metadata ? 'verification_status')
        OR (kind = 'observation'
            AND metadata->>'verification_status' IN ('pending', 'awaiting_approval', 'confirmed', 'refuted')));
COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/awaiting_approval/confirmed/refuted，见 ck_exploration_node_verification_status）与证伪原因 refute_reason、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed、动作与假设最近一次审批的 approval_id（见 approval 表）';

CREATE TABLE public.approval (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    task_id uuid NOT NULL,
    node_id uuid NOT NULL,
    subject text NOT NULL,
    requested_by text NOT NULL,
    rule_id uuid,
    rule_code text NOT NULL,
    rule_name text NOT NULL,
    rule_condition text NOT NULL,
    reason text NOT NULL,
    call jsonb,
    checkpoint jsonb,
    status text DEFAULT 'pending'::text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    decided_by text,
    decided_at timestamp with time zone,
    resumed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT approval_pkey PRIMARY KEY (id),
    CONSTRAINT approval_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.task(id) ON DELETE CASCADE,
    CONSTRAINT approval_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.exploration_node(id) ON DELETE CASCADE,
    CONSTRAINT approval_rule_id_fkey FOREIGN KEY (rule_id) REFERENCES public.approval_rule(id) ON DELETE SET NULL,
    CONSTRAINT ck_approval_subject CHECK (subject IN ('action', 'claim')),
    CONSTRAINT ck_approval_requested_by CHECK (requested_by = 'executor' OR (requested_by = 'evaluator' AND subject = 'claim')),
    CONSTRAINT ck_approval_status CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn')),
    CONSTRAINT ck_approval_call CHECK ((subject = 'action') = (call IS NOT NULL)),
    CONSTRAINT ck_approval_decided CHECK ((status = 'pending') = (decided_at IS NULL)),
    CONSTRAINT ck_approval_resumed CHECK (resumed_at IS NULL OR (subject = 'action' AND status IN ('approved', 'rejected')))
);

CREATE UNIQUE INDEX approval_one_pending_per_node ON public.approval USING btree (node_id) WHERE (status = 'pending');
CREATE INDEX approval_pending_idx ON public.approval USING btree (created_at) WHERE (status = 'pending');
CREATE INDEX approval_task_idx ON public.approval USING btree (task_id, created_at);

COMMENT ON TABLE public.approval IS '审批：执行者引用审批规则发起的一次申请；节点的「待批准」状态与本表的 pending 在同一事务里写入';
COMMENT ON COLUMN public.approval.subject IS 'action：执行前申请，审的是 call；claim：假设的复现配方含规则所指的操作，审的是配方（复现会按它执行其中的操作，可能不止一次）';
COMMENT ON COLUMN public.approval.requested_by IS 'executor：执行者写下具体操作时申请；evaluator：评估者复现前核对配方，替执行者没申请的假设补上（只审假设）';
COMMENT ON COLUMN public.approval.rule_code IS '申请时引用的规则编号（H<seq>）；rule_name / rule_condition 是申请时的规则原文快照';
COMMENT ON COLUMN public.approval.call IS 'action：申请执行的工具调用 {"tool": 名称, "arguments": 参数}，批准后系统原样执行';
COMMENT ON COLUMN public.approval.checkpoint IS 'action：挂起时运行时交出的检查点（接着跑所需的对话，不含系统提示），人决定后执行者据此从断点继续；取走或收回后清空';
COMMENT ON COLUMN public.approval.status IS 'pending 待批准 / approved 已批准 / rejected 已驳回 / withdrawn 已收回（目标调整、方向关闭、任务结束等）';
COMMENT ON COLUMN public.approval.resumed_at IS 'action：执行者取走决定、从断点继续的时刻（批准的调用此刻开始执行）——每个决定至多续跑一次，运行中断后不重放';

-- 「待处理的审批」与「节点在等批准」是同一个事实：节点离开待批准状态而审批还没有决定（目标调整
-- 撤回、方向关闭、停止探索、任务结束……），审批即为已收回。收回的路径分散在各处，由触发器在
-- 节点状态变化的同一事务里落定，任何一条路径都不会留下「节点已不在等、审批仍待处理」的记录。
-- 人的决定先改审批、再改节点，触发器到时已无待处理的审批可改。
CREATE FUNCTION public.withdraw_pending_approval() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE public.approval
       SET status = 'withdrawn', decided_at = now(), checkpoint = NULL
     WHERE node_id = NEW.id AND status = 'pending';
    RETURN NULL;
END;
$$;

CREATE TRIGGER trg_expl_node_withdraw_approval
    AFTER UPDATE ON public.exploration_node
    FOR EACH ROW
    WHEN ((OLD.state = 'awaiting_approval' AND NEW.state IS DISTINCT FROM 'awaiting_approval')
       OR (OLD.metadata->>'verification_status' = 'awaiting_approval'
           AND NEW.metadata->>'verification_status' IS DISTINCT FROM 'awaiting_approval'))
    EXECUTE FUNCTION public.withdraw_pending_approval();

