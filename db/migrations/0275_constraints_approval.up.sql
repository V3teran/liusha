-- 0275 约束与人工审批。
--
-- 约束：探索要守在什么范围里（不碰什么）。拼进四个智能体的系统提示词，由它们自己守，监察者
--   另以违反约束否决动作。通用约束（standing_constraint）对全部任务生效，按条目管理；批次约束是
--   新建任务时为这一批写的一段文字（assignment.constraints），定时模板带一份、每次触发复制进新批次。
-- 审批规则（approval_rule）：哪些操作做之前要先经人批准——哪个工具、参数满足什么条件。执行者与
--   评估者会作用到外部的调用执行之前，系统拿规则逐条比（不调用模型），比中的停下来问人。出厂带
--   几条（种子编译在程序里，迁移后同步进表：没改过的随新版更新，改过的不动，删除的留标记、
--   不补回、可恢复）。
-- 审批（approval）：一次调用被拦下，等人决定。记着被拦下的调用、其中比中规则的操作与挂起时的
--   检查点（接着跑所需的对话，由运行时交出）。人决定后从断点继续：批准则系统原样执行这一个调用，
--   驳回则不执行——执行者带着理由做完动作的其余部分，评估者的验证落为无定论（验证要的正是这一步）。
--   人对一个操作的决定在本任务里作数：之后同样的操作，批准过的直接做，驳回过的不做，都不再问。
--
-- 约束与规则的编号（C1… / H1…）取自 identity 列：建立时分配、永不复用——运行中调整顺序或
-- 删掉一条，已经写进提示词与审批里的编号也不会改指别的条目。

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
    code text,
    name text NOT NULL,
    description text NOT NULL,
    body text NOT NULL,
    scenarios text[],
    enabled boolean DEFAULT true NOT NULL,
    is_builtin boolean DEFAULT false NOT NULL,
    seed_hash text,
    deleted_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT approval_rule_pkey PRIMARY KEY (id),
    CONSTRAINT approval_rule_seq_key UNIQUE (seq),
    CONSTRAINT approval_rule_code_key UNIQUE (code),
    CONSTRAINT ck_approval_rule_name CHECK (btrim(name) <> '' AND char_length(name) <= 40),
    CONSTRAINT ck_approval_rule_description CHECK (btrim(description) <> '' AND char_length(description) <= 300),
    CONSTRAINT ck_approval_rule_body CHECK (jsonb_typeof(body::jsonb) = 'array' AND jsonb_array_length(body::jsonb) > 0),
    CONSTRAINT ck_approval_rule_scenarios CHECK (scenarios IS NULL OR cardinality(scenarios) > 0),
    CONSTRAINT ck_approval_rule_builtin CHECK (NOT is_builtin OR code IS NOT NULL),
    CONSTRAINT ck_approval_rule_deleted CHECK (deleted_at IS NULL OR is_builtin)
);

COMMENT ON TABLE public.approval_rule IS '审批规则：哪些操作做之前要先经人批准；编号 H<seq>。出厂规则（is_builtin）与技能、场景同一套同步：没改过的随新版更新，改过的不动，删除留标记、不补回、可恢复';
COMMENT ON COLUMN public.approval_rule.code IS '出厂规则的标识（种子文件里的 code，同步按它对应）；自建规则为 NULL';
COMMENT ON COLUMN public.approval_rule.description IS '为什么这类操作要先问人：拼进执行者与评估者的系统提示词，也写在规则页上';
COMMENT ON COLUMN public.approval_rule.body IS '触发条件（JSON 数组，按 approval.Trigger 写）：[{tool, conditions: [{field, match, values}]}]——tool 空 = 任意工具，field 空 = 任意参数，match 为 is / contains / regex；满足任意一条即拦';
COMMENT ON COLUMN public.approval_rule.seed_hash IS '出厂规则最近一次写入的出厂内容的哈希：与当前内容的哈希相同即用户没改过，升级时随新版更新';
COMMENT ON COLUMN public.approval_rule.deleted_at IS '出厂规则被用户删除的时刻：留标记，同步不补回，可恢复';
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
COMMENT ON COLUMN public.exploration_node.state IS 'action/objective 的状态：open/running/awaiting_approval（action 专用：调用须人批准、运行挂起，等人决定）/completed/failed/exhausted/aborted（没做完即被收回，不含对错判断）/rejected（action 专用：被监察者或用户否决，见 metadata.rejected_by）';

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
    requested_by text NOT NULL,
    rule_id uuid,
    rule_code text NOT NULL,
    rule_name text NOT NULL,
    reason text NOT NULL,
    call jsonb NOT NULL,
    operations jsonb NOT NULL,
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
    CONSTRAINT ck_approval_requested_by CHECK (requested_by IN ('executor', 'evaluator')),
    CONSTRAINT ck_approval_status CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn')),
    CONSTRAINT ck_approval_operations CHECK (jsonb_typeof(operations) = 'array' AND jsonb_array_length(operations) > 0),
    CONSTRAINT ck_approval_decided CHECK ((status = 'pending') = (decided_at IS NULL)),
    CONSTRAINT ck_approval_resumed CHECK (resumed_at IS NULL OR status IN ('approved', 'rejected'))
);

CREATE UNIQUE INDEX approval_one_pending_per_node ON public.approval USING btree (node_id) WHERE (status = 'pending');
CREATE INDEX approval_pending_idx ON public.approval USING btree (created_at) WHERE (status = 'pending');
CREATE INDEX approval_task_idx ON public.approval USING btree (task_id, created_at);

COMMENT ON TABLE public.approval IS '审批：一次调用比中审批规则被拦下，等人决定；节点的「待批准」状态与本表的 pending 在同一事务里写入';
COMMENT ON COLUMN public.approval.requested_by IS '被拦下的一方，也决定审批建在哪种节点上：executor（执行者，建在它正在做的动作上）/ evaluator（评估者，建在它正在验证的假设上）';
COMMENT ON COLUMN public.approval.rule_code IS '拦下它的规则编号（H<seq>）；rule_name 是当时的规则名称快照，reason 写明比中了哪条触发条件';
COMMENT ON COLUMN public.approval.call IS '被拦下的工具调用 {"tool": 名称, "arguments": 参数}，批准后系统原样执行';
COMMENT ON COLUMN public.approval.operations IS '调用里比中规则的操作 [{"tool", "fields"}]：人决定的就是它们，决定在本任务里对同样的操作作数（批准过的不再问，驳回过的不再做）';
COMMENT ON COLUMN public.approval.checkpoint IS '挂起时运行时交出的检查点（接着跑所需的对话，不含系统提示），人决定后据此从断点继续；还没开始运行就被拦下的（评估者复现之前的机器预跑）为空，批准后从头开始；取走或收回后清空';
COMMENT ON COLUMN public.approval.status IS 'pending 待批准 / approved 已批准 / rejected 已驳回 / withdrawn 已收回（目标调整、方向关闭、任务结束等）';
COMMENT ON COLUMN public.approval.resumed_at IS '被拦下的一方取走决定、从断点继续的时刻——每个决定至多续跑一次';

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

