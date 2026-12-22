// Package dispatch 实现平台的下发域：把用户意图（单发扫描 / 任务批次 / 定时模板 /
// 会话消息）展开成 assignment → task → agent run，并入 asynq 队列交付 runner 执行；
// 同时承担会话内消息的意图分流（action → 下发/续接，ask → 助手回答）。
//
// 依赖方向：dispatch → httpapi（实现其窄接口）→ 各 store；httpapi 不感知本包。
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/finding"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/httpapi"
	"github.com/V3teran/liusha/internal/intent"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/textx"
	"github.com/V3teran/liusha/internal/worker"
)

// auditLog 专记审计写入的 best-effort 失败——审计是安全/合规轨迹，
// 失败不阻塞业务但必须留可见日志（不能完全静默吞掉）。
var auditLog = logx.New("api.audit")

// dispatchLog 记任务下发的结果踪迹——下发是平台首要写操作，此前除审计表外
// 零日志（Service 无 logger），排障「这批发出去没有」只能查库。
var dispatchLog = logx.New("api.dispatch")

// conversationLog 记助手回答的 best-effort 失败——会话与用户消息已落库，回答缺失不阻断会话创建。
var conversationLog = logx.New("api.conversation")

// TaskStatusAdapter 把 task store 适配到 httpapi.TaskStatusResolver：
// 凭证详情里每个会话身份标注归属任务的当前状态。
type TaskStatusAdapter struct {
	Tasks *task.Store
}

// TaskStatus 返回任务状态与存在性（行不存在 = 已级联删除）。
func (a TaskStatusAdapter) TaskStatus(ctx context.Context, taskID string) (string, bool) {
	t, err := a.Tasks.GetByID(ctx, taskID)
	if err != nil {
		return "", false
	}
	return string(t.Status), true
}

// EventStreamAdapter 把 convstream 订阅适配成 httpapi.EventStream（SSE handler 用）。
// convstream.Subscription 自带 Events()/Close()，满足 httpapi.EventSubscription。
type EventStreamAdapter struct{ Rdb *redis.Client }

// Subscribe 满足 httpapi.EventStream：按会话订阅 convstream 的 SSE 事件流。
func (e EventStreamAdapter) Subscribe(ctx context.Context, conversationID string) httpapi.EventSubscription {
	return convstream.Subscribe(ctx, e.Rdb, conversationID)
}

// Service 是下发域的一站式服务：建 scan → 建 agent run → 入 asynq 队列；
// 并实现 httpapi 的会话面窄接口（ConversationStarter/FollowUp/Deleter/TaskDispatch/TaskControl）
// 与 assistant 的 Deps（消息被判为提问时由助手回答）。
//
// 任一步失败都不留中间状态（前面失败直接返错；task 已建但 enqueue 失败会留
// task，由用户手动停止或僵尸 run 回收兜底——保持简单不上事务，与
// ingestor.enqueueProxyTask 一致语义）。task.Store 管任务生命周期，agentrun.Store 建 run。
type Service struct {
	DB            *pgxpool.Pool // 运行中引导的事务（任务行、探索图与时间线回执同事务）
	Assignments   *assignment.Store
	Tasks         *task.Store
	AgentRuns     *agentrun.Store
	Enq           *worker.Client
	Audit         *audit.Store        // 建任务、对话里追加要求落操作审计（见 auditTask）；nil 跳过
	Conversations *conversation.Store // 每个任务绑定一个会话：下发入口建会话并落用户 brief
	Schedules     *cronschedule.Store // 任务模块「定时执行」：CreateSchedule 建模板

	Router    *RoleRouter           // 多轮：意图分类 + 问答（assistant 角色 → framework Router 按模型池选成员）
	Findings  *finding.Store        // 问答读 task 的漏洞台账
	Publisher *convstream.Publisher // 助手回答的实时推送

	// Attachments 是附件域窄接口（*attachment.Store 满足；nil = 附件能力关闭，
	// 引用按空处理）。职责：下发收口点把暂存件搬进任务 inbox + 对话回答内联小文本。
	Attachments AttachmentStore

	// Sandboxes 是沙盒池里的沙盒名（配置 sandboxes）：建任务时从中挑负载最轻的一台钉上。
	Sandboxes []string

	// Scenarios 解析建任务所用的场景（*configstore.Store 满足；nil = 不带场景，测试替身用）。
	Scenarios ScenarioResolver

	// LLM 是下发边界的就绪校验（nil = 跳过，测试替身/纯存储用法）。任务创建前
	// 必须确认 LLM 可服务——否则任务入队后 planner 拿到「未配置」错误无限重试、
	// 永挂 active。api 组件以 Router.For(simple) 适配（simple 是全部档位的降级
	// 兜底：它可解析 ⟺ 任意档位可解析）。
	LLM LLMReadiness

	// Approvals 读任务的审批（*explorationgraph.Store 满足；nil = 人的决定只落定那一次审批）：
	// 人决定一次审批时，本任务里同一个操作的别的申请一并落定，不再问第二遍。
	Approvals TaskApprovalReader

	// Graph 按编号取任务里的工作项（*explorationgraph.Store 满足；nil = 消息不能引用工作项）：
	// 人发消息时引用的探索图节点，服务端核对归属并取定标题，引用随消息落库。
	Graph WorkItemReader

	// ActionStates 报告任务里有没有在途动作（*explorationgraph.Store 满足；nil = 一律按有在途动作）：
	// 群主只 @监察者请它复核时，有在途动作才请它在运行里复核，没有就由它以回应轮读图给意见。
	ActionStates ActionStateReader

	// AgentNames 给出各智能体的生效配置（*configstore.Store 满足；nil = 沿用出厂名册，见 Service.team）：
	// 助手的成员名册与公开记录里，成员按显示名出现，与工作群名册、@ 选择器同一个来源；群里手敲的点名也按显示名认。
	AgentNames AgentNamer

	// Wakes 在任务的唤醒频道上发事件（nil = 不发，只靠轮询）：接口层改了任务，在跑的那一轮立刻知道。
	Wakes *taskwake.Publisher
}

// WorkItemReader 按编号取一个任务里的工作项，给消息引用（与 httpapi.WorkItemResolver 同一个形状：
// 讨论消息走接口层，普通消息走这里，核对的是同一份探索图）。
type WorkItemReader interface {
	WorkItems(ctx context.Context, taskID string, ids []string) ([]workgroup.Ref, error)
}

// ActionStateReader 读任务里的动作是否在途，给「请监察者复核」选路（与监察者评估的前提是同一个判定）。
type ActionStateReader interface {
	ActionsInFlight(ctx context.Context, taskID string) (bool, error)
}

// AgentNamer 是助手读取成员显示名的窄接口（*configstore.Store 满足）。
type AgentNamer interface {
	Agents(ctx context.Context) ([]agent.Agent, error)
}

// TaskApprovalReader 读任务的全部审批（*explorationgraph.Store 满足）。
type TaskApprovalReader interface {
	TaskApprovals(ctx context.Context, taskID string) ([]approval.Request, error)
}

// ScenarioResolver 解析建任务所用的场景（*configstore.Store 满足）。
type ScenarioResolver interface {
	// UsableScenario 返回点名的场景：存在且启用，否则 scenariostore.ErrUnavailable（400）。
	UsableScenario(ctx context.Context, code string) (scenariostore.Scenario, error)
	// DefaultScenario 返回缺省场景；它被停用或删除时为 nil（缺省即无场景）。
	DefaultScenario(ctx context.Context) (*scenariostore.Scenario, error)
}

// resolveScenarioCode 把入口对场景的选择落定为场景 code（空 = 无场景）：choice 为 nil（请求没
// 指定）取缺省场景，缺省不可用时为无场景；否则即点名的 code（是否可用由调用方核对）。
func (s *Service) resolveScenarioCode(ctx context.Context, choice *string) (string, error) {
	if choice != nil {
		return strings.TrimSpace(*choice), nil
	}
	if s.Scenarios == nil {
		return "", nil
	}
	def, err := s.Scenarios.DefaultScenario(ctx)
	if err != nil || def == nil {
		return "", err
	}
	return def.Code, nil
}

// resolveScenario 把入口对场景的选择落定为任务的场景快照（nil = 无场景）。入口在建会话、落消息
// 之前调用：点名的场景用不了时直接拒绝，不留半截状态，也不悄悄换成别的场景。
func (s *Service) resolveScenario(ctx context.Context, choice *string) (*task.Scenario, error) {
	code, err := s.resolveScenarioCode(ctx, choice)
	if err != nil || code == "" || s.Scenarios == nil {
		return nil, err
	}
	sc, err := s.Scenarios.UsableScenario(ctx, code)
	if err != nil {
		return nil, err
	}
	return &task.Scenario{Code: sc.Code, Name: sc.Name, Body: sc.Body}, nil
}

// LLMReadiness 报告当前部署能否解析出可用的 LLM provider（消费者定义的窄接口）。
type LLMReadiness interface {
	Ready(ctx context.Context) error
}

// requireLLMReady 是任务创建类入口的公共前置：未就绪错误透传
// framework/llm.ErrNotConfigured 哨兵链，HTTP 层据此映射 400 与配置指引。
func (s *Service) requireLLMReady(ctx context.Context) error {
	if s.LLM == nil {
		return nil
	}
	if err := s.LLM.Ready(ctx); err != nil {
		return fmt.Errorf("LLM 尚未就绪，任务无法下发: %w", err)
	}
	return nil
}

// AttachmentStore 是 dispatch 对附件域的最小依赖（internal/attachment.Store 满足）。
// 接口化是为了测试替身与「附件能力可整体缺席」——store 未装配时消息引用按空处理。
type AttachmentStore interface {
	Materialize(ctx context.Context, dest attachment.Dest, refs []attachment.Ref) ([]attachment.Ref, error)
	RemoveStaging(conversationID string) error
	InlineTexts(ctx context.Context, dest attachment.Dest, refs []attachment.Ref) (string, error)
	Manifest(ctx context.Context, dest attachment.Dest, refs []attachment.Ref) (string, error)
}

// createTask 是建任务的核心：建 assignment + task + agent run + 入 asynq 队列（带
// conversationID）。会话发起（StartConversation）与会话内追加下发（HandleMessage）共用。
// 会话发起时随入队成功落 dispatched 状态节点（时间线任务边界：何时下发）。
func (s *Service) createTask(ctx context.Context, brief, conversationID string, attachments []attachment.Ref, userMsgSeq int64, sc *task.Scenario) (string, string, error) {
	if err := task.ValidateGoal(brief); err != nil {
		return "", "", err
	}
	// 一切下发皆走 assignment：单发 = 单元素 assignment(direct) → 1 task。
	asg, err := s.Assignments.Create(ctx, assignment.NewParams{
		Source: assignment.SourceDirect,
		Title:  BriefTitle(brief),
	})
	if err != nil {
		return "", "", fmt.Errorf("create assignment: %w", err)
	}
	taskID, runID, err := s.expandItem(ctx, asg.ID, brief, conversationID, attachments, userMsgSeq, sc)
	if err != nil {
		return "", "", err
	}
	if conversationID != "" {
		s.appendTaskStatus(ctx, conversationID, conversation.TaskStatusDispatched, conversation.TaskDispatchedSummary, nil)
	}
	return taskID, runID, nil
}

// DispatchAssignment 满足 httpapi.TaskDispatchAPI：任务模块「新建任务」弹层的立即下发。
//
// 1 assignment(direct) → N task → N conversation（1:1）：对每个 brief
// 复用 StartConversation 的会话语义（建会话 + 落用户 brief + dispatched 时间线节点 +
// 异步生成标题），展开走同一份 expandItem——批次内任务互不串扰，各绑独立对话。
func (s *Service) DispatchAssignment(ctx context.Context, b httpapi.Batch) (string, []httpapi.DispatchedTask, error) {
	briefs := b.Briefs
	if err := validateBriefs(briefs); err != nil {
		return "", nil, err
	}
	constraints, err := constraint.NormalizeBatch(b.Constraints)
	if err != nil {
		return "", nil, err
	}
	sc, err := s.resolveScenario(ctx, b.Scenario)
	if err != nil {
		return "", nil, err
	}
	asg, err := s.Assignments.Create(ctx, assignment.NewParams{
		Source:      assignment.SourceDirect,
		Title:       batchTitle(b.Title, briefs),
		Constraints: constraints,
	})
	if err != nil {
		return "", nil, fmt.Errorf("create assignment: %w", err)
	}
	dispatchLog.Info().Str("assignment_id", asg.ID).Int("task_count", len(briefs)).
		Msg("任务批次下发开始")

	out := make([]httpapi.DispatchedTask, 0, len(briefs))
	for _, brief := range briefs {
		created, err := s.Conversations.CreateConversation(ctx, BriefTitle(brief), "")
		if err != nil {
			return "", out, fmt.Errorf("create conversation: %w", err)
		}
		if _, err := s.Conversations.AppendMessage(ctx, created.ID, conversation.RoleUser, conversation.KindMessage, brief, humanMessageMeta(ctx, nil, nil, false, nil)); err != nil {
			return asg.ID, out, fmt.Errorf("append user message: %w", err)
		}
		taskID, _, err := s.expandItem(ctx, asg.ID, brief, created.ID, nil, 0, sc)
		if err != nil {
			return asg.ID, out, err
		}
		s.appendTaskStatus(ctx, created.ID, conversation.TaskStatusDispatched, conversation.TaskDispatchedSummary, nil)
		go s.genTitle(created.ID, brief) //nolint:gosec // G118：标题生成独立生命周期
		out = append(out, httpapi.DispatchedTask{TaskID: taskID, ConversationID: created.ID})
		dispatchLog.Info().
			Str("assignment_id", asg.ID).
			Str("task_id", taskID).
			Str("conversation_id", created.ID).
			Msg("任务已展开入队")
	}
	return asg.ID, out, nil
}

// CreateSchedule 满足 httpapi.TaskDispatchAPI：定时执行——只建 cron_schedule 模板
// （含批次名/描述与目标清单），不立即执行；到点由 Scheduler 克隆 assignment 展开
// （见 Scheduler.fireOne）。cron 表达式当场校验（cronschedule.NextRun）。返回建好的模板。
func (s *Service) CreateSchedule(ctx context.Context, b httpapi.Batch, cronExpr string) (cronschedule.Schedule, error) {
	briefs := b.Briefs
	if err := validateBriefs(briefs); err != nil {
		return cronschedule.Schedule{}, err
	}
	constraints, err := constraint.NormalizeBatch(b.Constraints)
	if err != nil {
		return cronschedule.Schedule{}, err
	}
	// 模板创建时就校验：不许创建到点必败的模板（LLM 未配置时每次触发都失败）。
	if err := s.requireLLMReady(ctx); err != nil {
		return cronschedule.Schedule{}, err
	}
	// 模板引用活场景：没指定就记下此刻的缺省场景（缺省不可用即无场景），到点按它当时的内容快照。
	scenarioCode, err := s.resolveScenarioCode(ctx, b.Scenario)
	if err != nil {
		return cronschedule.Schedule{}, err
	}
	items := make([]cronschedule.Item, 0, len(briefs))
	for _, brief := range briefs {
		items = append(items, cronschedule.Item{Brief: brief})
	}
	sched, err := s.Schedules.Create(ctx, cronschedule.NewParams{
		CronExpr:    cronExpr,
		Items:       items,
		Title:       batchTitle(b.Title, briefs),
		Description: b.Description,
		Scenario:    scenarioCode,
		Constraints: constraints,
	})
	if err != nil {
		return cronschedule.Schedule{}, err
	}
	next := time.Time{}
	if sched.NextRunAt != nil {
		next = *sched.NextRunAt
	}
	dispatchLog.Info().
		Str("schedule_id", sched.ID).
		Int("task_count", len(briefs)).
		Time("next_run_at", next).
		Msg("定时下发模板已创建")
	return sched, nil
}

// appendTaskStatus 落一条任务生命周期状态节点并广播 SSE（迁移写者共用；
// best-effort——落库失败仅告警，不阻断状态迁移本体）。
func (s *Service) appendTaskStatus(ctx context.Context, conversationID, status, summary string, fields map[string]any) {
	msg, err := s.Conversations.AppendMessage(ctx, conversationID,
		conversation.RoleAssistant, conversation.KindEvent,
		summary, conversation.TaskStatusMeta(status, fields))
	if err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Str("status", status).Msg("任务状态节点落库失败")
		return
	}
	_ = s.Publisher.PublishMessage(ctx, conversationID, msg)
}

// expandItem 把 assignment 下的一个 item（brief）展开成 task + agent run + enqueue。
// 单发（createTask，建单元素 assignment 后展开 1 条）与批量/定时（Scheduler，建多元素
// assignment 后逐条展开）复用同一份展开逻辑，只是 assignment 的建法不同（单发 vs 批量/cron）。
//
// 任务目标 = brief + 附件清单。attachments 是随消息提交的附件引用（可空）：先定下任务 ID、
// 把附件整批搬进它的 inbox（路径含任务 ID），清单（沙盒路径）追加进目标，再以完整目标建
// 任务——agent 从目标里直接拿到可读路径。任务一入库就是可领取、可恢复的：先建任务再补
// 清单，落位或补写失败时请求报错，运行恢复器却会把这条目标残缺的任务当成搁浅任务开跑。
// 标题与批次名取自 brief，不含清单。
// userMsgSeq 是携带这批附件的用户消息 seq（0 = 无会话消息）：落位后据它改写
// 消息 metadata 的引用路径（暂存 → inbox），时间线芯片随之指向文件的新家。
func (s *Service) expandItem(ctx context.Context, assignmentID, brief, conversationID string, attachments []attachment.Ref, userMsgSeq int64, sc *task.Scenario) (string, string, error) {
	// expandItem 是全部任务展开的统一收口点（单发批次 / 定时克隆 / 会话发起都经此），
	// 就绪校验挂这里才能覆盖全部入口。
	if err := s.requireLLMReady(ctx); err != nil {
		return "", "", err
	}
	taskID := uuid.NewString()
	// 先挑定所属沙盒：附件要在任务建立之前落到它的盘上
	sandboxName, err := s.Tasks.PickSandbox(ctx, s.Sandboxes)
	if err != nil {
		return "", "", err
	}
	goal := brief
	var materialized []attachment.Ref
	if len(attachments) > 0 {
		dest := attachment.Dest{ConversationID: conversationID, AssignmentID: assignmentID, TaskID: taskID, Sandbox: sandboxName}
		if materialized, err = s.materialize(ctx, dest, attachments); err != nil {
			return "", "", err
		}
		manifest, err := s.Attachments.Manifest(ctx, dest, materialized)
		if err != nil {
			return "", "", err
		}
		goal += manifest
		if err := task.ValidateGoal(goal); err != nil {
			return "", "", err
		}
	}
	tk, err := s.Tasks.Create(ctx, task.NewParams{
		ID:           taskID,
		AssignmentID: assignmentID,
		Goal:         goal,
		Scenario:     sc,
		Sandbox:      sandboxName,
	})
	if err != nil {
		return "", "", fmt.Errorf("create task: %w", err)
	}
	// 建好即链会话（任务与对话只在这里关联）：后续任一步（落位/入队）失败时任务已留存，
	// 链上会话才能从任务详情跳回会话看到失败现场。
	if conversationID != "" {
		if err := s.Conversations.LinkTask(ctx, conversationID, tk.ID); err != nil {
			conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Str("task", tk.ID).Msg("link task 失败")
		}
	}

	s.relinkMessageAttachments(ctx, conversationID, userMsgSeq, materialized)

	tid, err := s.enqueuePlannerRun(ctx, tk.ID, conversationID)
	if err != nil {
		return "", "", err
	}

	// task 创建成功 → 审计事件。metadata 记目标预览便于事后查（完整目标在 task.goal 列）。
	s.auditTask(ctx, audit.ActionTaskCreate, tk.ID, map[string]any{audit.GoalPreviewKey: audit.Preview(goal), "agent_run_id": tid})

	return tk.ID, tid, nil
}

// auditTask 落一条任务上的操作审计（建任务、对话里追加要求）。操作者取自上下文：HTTP 层与
// 对话消息的异步分发都带着认证层写入的操作者（user:名），定时下发等系统路径没有操作者 → system，
// 如实区分「谁」发起而不是统一贴静态标签。best-effort：审计失败不阻塞业务，但记 Warn 留可见痕迹。
func (s *Service) auditTask(ctx context.Context, action, taskID string, meta map[string]any) {
	if s.Audit == nil {
		return
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		auditLog.Warn().Err(err).Str("action", action).Str("target", taskID).Msg("任务审计详情序列化失败")
		return
	}
	actor := audit.ActorSystem
	if a, ok := audit.ActorFromContext(ctx); ok {
		actor = a
	}
	event := audit.Event{Actor: actor, Action: action, TargetKind: "task", TargetID: taskID, Metadata: raw}
	if _, err := s.Audit.Append(ctx, event); err != nil {
		auditLog.Warn().Err(err).Str("action", action).Str("target", taskID).Msg("任务审计写入失败（不阻塞业务）")
	}
}

// enqueuePlannerRun 建 planner agent run 并入队——首跑（expandItem）、继续（ResumeTask）与
// 续接已结束的任务（appendRequirement）共用。入队语义（不重试、队列层不截断）由
// worker.Client.Enqueue 统一给出。
func (s *Service) enqueuePlannerRun(ctx context.Context, taskID, conversationID string) (string, error) {
	tid, err := s.AgentRuns.Create(ctx, agentrun.NewParams{
		TaskID: taskID,
	})
	if err != nil {
		return "", fmt.Errorf("create agent run: %w", err)
	}
	if _, _, err := s.Enq.Enqueue(ctx, worker.RoleAgent, worker.Payload{
		AgentRunID:     tid,
		TaskID:         taskID,
		ConversationID: conversationID, // 会话发起时非空 → runner 发过程事件
		TaskRole:       worker.RoleAgent,
	}); err != nil {
		// 未入队的 pending 行会让 runner 恢复巡检误判「有存活 run」，任务永久卡在 active。
		// 标 aborted（从未执行）后，巡检把它识别为搁浅任务并自动重投。
		if aerr := s.AgentRuns.SetAborted(context.WithoutCancel(ctx), tid); aerr != nil {
			return "", fmt.Errorf("enqueue: %w（撤销未入队 run %s 失败: %w）", err, tid, aerr)
		}
		return "", fmt.Errorf("enqueue: %w", err)
	}
	return tid, nil
}

// PauseTask 把进行中的任务置为暂停中（task.paused CAS，同步生效——列表即刻
// 翻转）。运行中的认知循环在下一个控制轮询周期（≤5s）观察到标记：停 agents、
// 以 user_paused 结束本 run。任务行保持 active，探索图/工作区/会话身份原样
// 保留，worker 槽位即刻释放。已暂停的任务幂等返回（不重复落时间线）。
func (s *Service) PauseTask(ctx context.Context, taskID string) error {
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil {
		return err
	}
	if tk.Status != task.StatusActive {
		return task.ErrNotActive
	}
	changed, err := s.Tasks.MarkPaused(ctx, taskID)
	if err != nil {
		return fmt.Errorf("dispatch: pause task: %w", err)
	}
	if !changed {
		return nil
	}
	if convID, rErr := s.Conversations.ResolveConversationByTask(ctx, taskID); rErr == nil && convID != "" {
		s.appendTaskStatus(ctx, convID, conversation.TaskStatusPaused, "任务已暂停（进度保留）", nil)
	}
	s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindControl})
	return nil
}

// ResumeTask 解除暂停并恢复执行：CAS 清除 task.paused 后，若上一 run 已因暂停
// 退出（无 pending/running run）则重投全新 planner run——认知循环从探索图历史
// 续跑（与断点恢复同一形态，不做原地解冻）。暂停尚未传导到循环（run 仍在跑）
// 时不重投：循环下一轮看到标记已清除，原地继续，天然避免双 run 并发。
// 未暂停的任务幂等返回。
func (s *Service) ResumeTask(ctx context.Context, taskID string) error {
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil {
		return err
	}
	if tk.Status != task.StatusActive {
		return task.ErrNotActive
	}
	if !tk.Paused {
		return nil
	}
	if changed, err := s.Tasks.MarkResumed(ctx, taskID); err != nil {
		return fmt.Errorf("dispatch: resume task: %w", err)
	} else if !changed {
		return nil // 并发的继续请求已处理
	}
	// 「任务已继续」是人的操作的回执：任务行改了就落，不看之后是重投一轮还是原地继续。
	// 只在重投时落的话，暂停后很快点继续的那一次没有回执，时间线上最后一条停着「任务已暂停」，
	// 而任务其实已经在跑（实测：暂停 5 秒内继续，运行还没观察到暂停标记）。
	conversationID := ""
	if id, rErr := s.Conversations.ResolveConversationByTask(ctx, taskID); rErr == nil {
		conversationID = id
	}
	if conversationID != "" {
		s.appendTaskStatus(ctx, conversationID, conversation.TaskStatusResumed, "任务已继续", nil)
	}
	if latest, lErr := s.AgentRuns.LatestByTask(ctx, taskID); lErr == nil {
		if latest.Status == agentrun.StatusPending || latest.Status == agentrun.StatusRunning {
			return nil // 上一 run 还活着（暂停未传导）：它看到标记清除后原地继续
		}
	} else if !errors.Is(lErr, agentrun.ErrNoRun) {
		return fmt.Errorf("dispatch: resume task: %w", lErr)
	}
	if _, err := s.enqueuePlannerRun(ctx, taskID, conversationID); err != nil {
		if errors.Is(err, agentrun.ErrLiveRunExists) {
			// 与运行恢复器的同 tick 重投竞争（毫秒级窗口）：任务已被并发生产者
			// 拉起，「继续」的目的已达成，幂等返回。
			dispatchLog.Info().Str("task", taskID).Msg("继续与并发重投竞争，复用已存活 run")
			return nil
		}
		return fmt.Errorf("dispatch: resume task: %w", err)
	}
	return nil
}

// StopTask 按 taskID 停止（任务页与对话页的「停止」同此入口），两件事一体：
//  1. task 置 aborted（DB 终态，幂等/守卫见 task.Store.Abort）；
//  2. 真正完成迁移时，关联会话时间线落 aborted 节点（用户可见的停止边界；重复停止不重复落）。
//
// 运行中的循环由任务行观察停摆（≤一个控制轮询周期）——行状态与 API 响应同事务生效，
// 没有事件投递失败的停摆缺口。
func (s *Service) StopTask(ctx context.Context, taskID string) error {
	applied, err := s.Tasks.Abort(ctx, taskID, task.EndingStopped, "")
	if err != nil || !applied {
		return err
	}
	if convID, err := s.Conversations.ResolveConversationByTask(ctx, taskID); err == nil && convID != "" {
		s.appendTaskStatus(ctx, convID, conversation.TaskStatusAborted, "任务已停止",
			map[string]any{"ending": string(task.EndingStopped)})
	}
	s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindControl})
	return nil
}

// DeleteConversation 满足 httpapi.ConversationDeleter：删会话+消息，但关联 task 仍在跑时拒删。
// 「先停后删」的服务端把关——返回 httpapi.ErrConversationTaskActive → handler 映射 409。
// 防「删了会话、任务脱缰后台跑、UI 再停不掉、还在烧 token」的孤儿：不变量在服务端守，不靠前端；
// 判定与删除同事务、与续接串行（见 conversation.Store.DeleteConversation）。
// 返回被删的对话（标题、关联的任务）：行已经不在了，操作审计靠它说清删的是哪一个。
func (s *Service) DeleteConversation(ctx context.Context, conversationID string) (conversation.Conversation, error) {
	deleted, err := s.Conversations.DeleteConversation(ctx, conversationID)
	if err != nil {
		if errors.Is(err, conversation.ErrTaskActive) {
			return conversation.Conversation{}, httpapi.ErrConversationTaskActive
		}
		return conversation.Conversation{}, err
	}
	// 会话删除收口：暂存区附件随会话消失（从未随消息下发的中转件没有存在意义）。
	// best-effort——删除失败不回滚会话删除，仅留 Warn 痕迹。
	if s.Attachments != nil {
		if err := s.Attachments.RemoveStaging(conversationID); err != nil {
			conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("清理会话暂存附件失败")
		}
	}
	return deleted, nil
}

// dispatchAnswerTimeout 是异步分发的总预算：意图分类（秒级）+ 一次完整回答生成。
// 独立于 HTTP 请求——浏览器断开/刷新不取消，回答仍落库，重连补历史可见。
const dispatchAnswerTimeout = 5 * time.Minute

// HandleMessage 满足 httpapi.FollowUpAPI：落 user 消息后立即返回（请求路径零 LLM 调用），
// 意图分类与分流全部异步（dispatchFollowUp）：要执行的指令追加到任务目标（回执落时间线），
// 写不进去时异步分支往时间线落提示——前端拿到 200 即清空输入框、追加的消息立即出现在
// 时间线，回答/扫描进展经 SSE 流出。
//
// scenario 是会话尚未绑定任务时选定的场景（nil = 这次没选，"" = 无场景）：助手按它带着场景背景，这条
// 消息若被判为要执行，所建的任务也用它。场景跟着会话走——带了选择就记在会话上，没带就沿用会话上一次
// 选的，从没选过才是缺省场景。已绑定任务的会话沿用任务自己的场景，忽略它。
func (s *Service) HandleMessage(ctx context.Context, conversationID, content string, attachments []attachment.Ref, scenario *string, askOnly bool, refs, mentions []string) (string, error) {
	// 意图分类与问答生成同样依赖 LLM：未配置时在此拒绝（400 指引），不落到
	// 分类器 provider 错误的 500。
	if err := s.requireLLMReady(ctx); err != nil {
		return "", err
	}
	fetched, err := s.Conversations.GetConversation(ctx, conversationID)
	if err != nil {
		return "", err
	}
	var sc *task.Scenario
	if fetched.TaskID == "" {
		choice := scenario
		if choice == nil {
			choice = fetched.Scenario
		}
		// 先核对再用、用成才记：点名的场景用不了时这条消息就不发，会话上也不留下一个用不了的场景。
		if sc, err = s.resolveScenario(ctx, choice); err != nil {
			return "", err
		}
		if scenario != nil {
			if _, err := s.Conversations.SetScenario(ctx, conversationID, *scenario); err != nil {
				return "", err
			}
		}
	}
	// 引用的工作项先核对再落消息：消息里不留指向别的任务、或根本不存在的引用。
	items, err := s.resolveRefs(ctx, fetched.TaskID, refs)
	if err != nil {
		return "", err
	}
	// 随消息留下的点名是这条消息实际写到、本群又点得到的那些（含正文里手敲的）：时间线上看得出问的是谁
	found := s.groupOf(ctx, fetched.TaskID != "").address(mentions, content).found
	msg, err := s.Conversations.AppendMessage(ctx, conversationID, conversation.RoleUser, conversation.KindMessage, content, humanMessageMeta(ctx, items, attachments, askOnly, found))
	if err != nil {
		return "", err
	}
	// 人的消息同样经实时流推给这个对话的其它订阅者（另一个标签页、另一个人）：不推的话那边要
	// 刷新才看得见，而紧随其后的回答却推过去了。发出它的那一页按序号去重，重复收到不多显示。
	if err := s.Publisher.PublishMessage(ctx, conversationID, msg); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("人的消息广播失败（已落库，刷新可见）")
	}
	// 异步分发脱离请求生命周期：操作者（认证层写在请求上下文里）要显式带过去，
	// 分发里建任务、追加要求的审计才记得是谁做的
	actor, _ := audit.ActorFromContext(ctx)
	go s.dispatchFollowUp(conversationID, fetched.TaskID, content, attachments, msg.Seq, msg.CreatedAt, sc, actor, askOnly, items, mentions) //nolint:gosec // G118：分发独立于请求生命周期
	return "accepted", nil
}

// followUpContext 是对话消息异步分发的上下文：独立于请求生命周期（请求 ctx 随响应返回被取消，
// 不能用于 LLM / 落库），但操作者要带进来——分发里建任务、追加要求的审计靠它记下是谁。
// 请求上下文里没有账号（actor 为空）就不带，下游照「没有操作者」处理。
func followUpContext(conversationID, actor string) (context.Context, context.CancelFunc) {
	ctx := withConversation(context.Background(), conversationID)
	if actor != "" {
		ctx = audit.WithActor(ctx, actor)
	}
	return context.WithTimeout(ctx, dispatchAnswerTimeout)
}

// dispatchFollowUp 追加消息的异步分发：意图闸 → 分流。
// attachments 随消息元数据已落库；分流到这里只决定它们的去向——
// 问助手时内联小文本进回答 prompt，action 随下发 / 追加要求收口进任务 inbox。
// sentAt 是这条消息落库的时刻：追加要求时据此判「人是不是在消息之后停了任务」（见 appendRequirement）。
// actor 是发这条消息的操作者（见 followUpContext）。
func (s *Service) dispatchFollowUp(conversationID, taskID, content string, attachments []attachment.Ref, userMsgSeq int64, sentAt time.Time, sc *task.Scenario, actor string, askOnly bool, refs []workgroup.Ref, mentions []string) {
	ctx, cancel := followUpContext(conversationID, actor)
	defer cancel()

	// 纯附件消息先折算再分类——空文本分类是噪音输入，且必须与 StartConversation
	// 同一口径（同一份折算规则喂给意图闸，两条入口不各判各的）。
	written := content // 人写下的那一段：点名只认它，系统附上的引用清单与附件说明里出现的「@」不算
	content = withRefs(effectiveBrief(content, attachments), refs)
	kind, err := s.messageIntent(ctx, conversationID, userMsgSeq, content, askOnly)
	if err != nil {
		// 会话内入口无 HTTP 响应可承载失败——发可见提示，不静默降级成提问
		// （那会把用户的动作请求悄悄变成助手回答）。
		s.publishNotice(ctx, conversationID, "（没能判断这条消息是要执行还是提问，请重试）")
		return
	}
	isAction := kind == intent.Action

	// 普通会话（无 task）：action 升级为任务（建 task + 绑会话）；否则通用助手回答。
	if taskID == "" {
		if !isAction {
			message := s.withInlineTexts(ctx, content, attachment.Dest{ConversationID: conversationID}, attachments)
			if err := s.answer(ctx, conversationID, "", sc, func(a *assistant.Service) error {
				return a.Answer(ctx, conversationID, userMsgSeq, message)
			}); err != nil {
				conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("助手回答失败")
				s.publishNotice(ctx, conversationID, "（回答生成失败，请重试）")
			}
			return
		}
		linked, err := s.startTaskForConversation(ctx, conversationID, content, attachments, userMsgSeq, sc)
		if err != nil {
			conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("任务下发失败")
			s.publishNotice(ctx, conversationID, "（任务下发失败："+err.Error()+"）")
			return
		}
		if linked == "" {
			go s.genTitle(conversationID, content) //nolint:gosec // G118：标题生成独立生命周期
			return
		}
		// 同一对话里先到的消息已建了任务：这条按已绑任务的追加语义处理
		taskID = linked
	}

	// 已绑 task 的会话：要执行的走正式的入口，提问的由被点到的工作成员回应或助手回答（规则见
	// addressing.go）。
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("读取 task 失败")
		s.publishNotice(ctx, conversationID, "（服务暂不可用，请稍后重试）")
		return
	}
	group := s.groupOf(ctx, true)
	who := group.address(mentions, written)
	if isAction {
		body := group.body(written)
		switch who.formal() {
		case handleAssign:
			if err := s.assignFromMessage(ctx, taskID, body, attachments, userMsgSeq, sentAt); err != nil {
				s.requirementFailed(ctx, conversationID, err)
			}
		case handleReview:
			s.reviewFromMessage(ctx, conversationID, taskID, body, userMsgSeq)
		default:
			if err := s.appendRequirement(ctx, taskID, body, attachments, userMsgSeq, sentAt); err != nil {
				s.requirementFailed(ctx, conversationID, err)
			}
		}
		return
	}
	for _, member := range who.responders {
		s.requestRespond(ctx, conversationID, taskID, member, userMsgSeq)
	}
	if !who.assistant {
		return
	}
	question := s.withInlineTexts(ctx, content, attachment.Dest{ConversationID: conversationID, AssignmentID: tk.AssignmentID, TaskID: taskID, Sandbox: tk.Sandbox}, attachments)
	// 回答挂回那条消息（reply_to）：工作群的时间线上成员的卡片会插在问题与回答之间，挂着才看得出
	// 是在答哪一条——与公开讨论里助手的回答同一个做法
	if err := s.answer(ctx, conversationID, taskID, tk.Scenario, func(a *assistant.Service) error {
		return a.AnswerTask(ctx, conversationID, taskID, userMsgSeq, question, assistant.AsReply())
	}); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("助手回答失败")
		s.publishNotice(ctx, conversationID, "（回答生成失败，请重试）")
	}
}

// requirementFailed 是一条要执行的消息没能成为正式要求时，往时间线落的提示。
func (s *Service) requirementFailed(ctx context.Context, conversationID string, err error) {
	switch {
	case errors.Is(err, errStoppedAfterMessage):
		// 人的两个动作的先后，不是故障：停止是更晚的决定，这条要求让位。
		s.publishNotice(ctx, conversationID, "（任务在这条消息之后被停止，本条要求没有写入；要继续请重新发送）")
	case errors.Is(err, errGoalTooLong):
		s.publishNotice(ctx, conversationID, fmt.Sprintf("（追加后任务目标超过 %d 字上限，本条要求未写入；请精简后重发）", task.MaxGoalRunes))
	default:
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("写入任务要求失败")
		s.publishNotice(ctx, conversationID, "（本条要求未能写入任务："+err.Error()+"）")
	}
}

// startTaskForConversation 在对话级分流锁下为普通会话建任务：先重读对话，若同一对话里
// 先到的消息已经建了任务（两条要执行的消息接连发出，分类时都读到「还没有任务」），不再另建，
// 返回那个任务的 ID 交调用方按追加语义处理；否则建任务并返回空串。
func (s *Service) startTaskForConversation(ctx context.Context, conversationID, content string, attachments []attachment.Ref, userMsgSeq int64, sc *task.Scenario) (string, error) {
	linked := ""
	err := s.Conversations.ExclusiveDispatch(ctx, conversationID, func(ctx context.Context) error {
		fetched, err := s.Conversations.GetConversation(ctx, conversationID)
		if err != nil {
			return err
		}
		if fetched.TaskID != "" {
			linked = fetched.TaskID
			return nil
		}
		_, _, err = s.createTask(ctx, content, conversationID, attachments, userMsgSeq, sc)
		return err
	})
	return linked, err
}

// 明确的问答绝不进意图分类，不能因为模型判断而改变任务。
func (s *Service) messageIntent(ctx context.Context, id string, seq int64, text string, askOnly bool) (intent.Kind, error) {
	if askOnly {
		return intent.Ask, nil
	}
	kind, err := s.classifyIntent(ctx, id, seq, text)
	if err != nil {
		// 判不出来，这条消息就没有被处理（既不执行也不回答）：照实记下，时间线上不把它标成指令
		s.recordIntent(ctx, id, seq, intent.Undetermined)
		return kind, err
	}
	s.recordIntent(ctx, id, seq, kind)
	return kind, nil
}

// recordIntent 把自动识别的结论记在那条消息上并重新广播：时间线上它是「指令」「提问」还是「未处理」
// 照实际怎么处理的写，不照输入框当时选的用途写。用自己的短 ctx——消息已经在时间线上，结论记不记
// 得上不该取决于发消息的请求还在不在；记不上只记日志，处理照常进行。
func (s *Service) recordIntent(ctx context.Context, conversationID string, seq int64, kind intent.Kind) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noticeWriteTimeout)
	defer cancel()
	meta, _ := json.Marshal(map[string]string{"intent": string(kind)})
	if err := s.Conversations.SetMessageMetadata(ctx, conversationID, seq, meta); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Int64("seq", seq).Msg("意图结论没有记到消息上")
		return
	}
	if s.Publisher == nil {
		return
	}
	msg, err := s.Conversations.GetMessage(ctx, conversationID, seq)
	if err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Int64("seq", seq).Msg("读取记了意图的消息失败")
		return
	}
	if err := s.Publisher.PublishMessage(ctx, conversationID, msg); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("意图结论推送失败（已落库，刷新可见）")
	}
}

// resolveRefs 把请求里的引用编号核对成本任务的工作项。普通会话没有任务，也就没有可引用的东西。
func (s *Service) resolveRefs(ctx context.Context, taskID string, ids []string) ([]workgroup.Ref, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if taskID == "" || s.Graph == nil {
		return nil, workgroup.ErrNoWorkItems
	}
	items, err := s.Graph.WorkItems(ctx, taskID, ids)
	if err != nil {
		return nil, err
	}
	return items, nil
}

// workItemKinds 是工作项类别的说法，与探索图上的词一致。
var workItemKinds = map[string]string{"objective": "目标", "action": "动作", "observation": "观察", "hypothesis": "假设", "result": "结果"}

// withRefs 把引用的工作项附在交给模型或写入目标的正文之后：正文要自包含，引用的名称与编号
// 也写成文字，读到这条消息的不必先去图上查「引用的是什么」。
func withRefs(content string, refs []workgroup.Ref) string {
	if len(refs) == 0 {
		return content
	}
	var b strings.Builder
	b.WriteString(content)
	b.WriteString("\n\n引用的工作项：")
	for _, ref := range refs {
		kind := workItemKinds[ref.Kind]
		if kind == "" {
			kind = ref.Kind
		}
		fmt.Fprintf(&b, "\n- %s（%s）%s", ref.Title, kind, ref.ID)
	}
	return b.String()
}

func humanMessageMeta(ctx context.Context, refs []workgroup.Ref, attachments []attachment.Ref, askOnly bool, mentions []string) json.RawMessage {
	raw, _ := audit.ActorFromContext(ctx)
	actor, ok := strings.CutPrefix(raw, "user:")
	fields := map[string]any{}
	if ok && actor != "" {
		fields["actor"] = actor
	}
	if len(mentions) > 0 {
		fields["mentions"] = mentions
	} else if askOnly {
		// 问助手：点名里带上助手，时间线上看得出这条是问它的
		fields["mentions"] = []string{assistant.MemberCode}
	}
	if len(refs) > 0 {
		fields["refs"] = refs
	}
	if len(attachments) > 0 {
		fields["attachments"] = attachments
	}
	if askOnly {
		// 这条消息的用途是问：即使点到了工作成员，它也不是指令
		fields["ask_only"] = true
	}
	if len(fields) == 0 {
		return nil
	}
	b, _ := json.Marshal(fields)
	return b
}

// attachmentMeta 把附件引用序列化进用户消息 metadata（时间线渲染芯片 + 回看）。
// 空引用/序列化失败返回 nil（metadata 列保持 NULL，与 thinking 同一纪律）。
func attachmentMeta(refs []attachment.Ref) json.RawMessage {
	if len(refs) == 0 {
		return nil
	}
	b, err := json.Marshal(map[string]any{"attachments": refs})
	if err != nil {
		return nil
	}
	return b
}

// effectiveBrief 把「纯附件消息」折算成可校验的 brief：文本为空但带附件时，
// 用附件名列表占位——标题/批次名/任务目标/意图分类都取它（任务目标在此之上再追加
// 沙盒路径清单）。有文本或无附件时原样返回。
func effectiveBrief(content string, refs []attachment.Ref) string {
	if strings.TrimSpace(content) != "" || len(refs) == 0 {
		return content
	}
	names := make([]string, 0, len(refs))
	for _, r := range refs {
		names = append(names, r.Name)
	}
	return "[附件] " + strings.Join(names, "、")
}

// withInlineTexts 把可内联的附件文本拼进对话 prompt 内容（助手回答的上下文；
// 对话侧无沙盒工具，读盘上的文件只能走内联这一条通道）。dest 界定引用的
// 合法根（本会话暂存 / pending / 本任务 inbox），与落位同源校验。
func (s *Service) withInlineTexts(ctx context.Context, content string, dest attachment.Dest, refs []attachment.Ref) string {
	if s.Attachments == nil || len(refs) == 0 {
		return content
	}
	inline, err := s.Attachments.InlineTexts(ctx, dest, refs)
	if err != nil {
		conversationLog.Warn().Err(err).Msg("附件内联渲染失败（回答退化为仅指令文本）")
		return content
	}
	if inline == "" {
		return content
	}
	return content + "\n\n" + inline
}

// materialize 是下发的附件收口点：把随消息提交的引用整批落位任务 inbox。
// Attachments 未装配时是调用方的 bug（引用只会在装配了上传通道的部署里出现）——
// 明确报错而非静默丢引用（丢引用 = agent 看不到承诺过的附件）。
func (s *Service) materialize(ctx context.Context, dest attachment.Dest, refs []attachment.Ref) ([]attachment.Ref, error) {
	if s.Attachments == nil {
		return nil, fmt.Errorf("attachment: 附件能力未装配，无法处理随消息附件")
	}
	materialized, err := s.Attachments.Materialize(ctx, dest, refs)
	if err != nil {
		return nil, err // 错误文本已带 attachment: 域前缀，不再叠一层
	}
	return materialized, nil
}

// relinkMessageAttachments 把用户消息 metadata 里的附件引用改写为落位后路径
// （暂存 → inbox）。引用落库先于落位（消息先行、下发异步），落库那一刻的路径
// 只是中转态；时间线芯片的下载通道以改写后的为准。best-effort——改写失败仅
// 芯片下载 404（属数据错，刷新无效），文件本体无损，故留 Warn 不阻断下发。
func (s *Service) relinkMessageAttachments(ctx context.Context, conversationID string, userMsgSeq int64, refs []attachment.Ref) {
	if conversationID == "" || userMsgSeq <= 0 || len(refs) == 0 {
		return
	}
	if err := s.Conversations.SetMessageMetadata(ctx, conversationID, userMsgSeq, attachmentMeta(refs)); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Int64("seq", userMsgSeq).
			Msg("附件引用落位改写失败（时间线芯片仍指暂存路径）")
	}
}

// ---- assistant.Deps 实现 ----

// FindingsSummary 满足 assistant.Deps：把 task 的 finding 渲染成文本摘要。
func (s *Service) FindingsSummary(ctx context.Context, _, taskID string) (string, error) {
	fs, err := s.Findings.ListByTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	return renderFindingsSummary(fs), nil
}

// findingsTopN 是问答上下文携带的 finding 条数上限：清单型输入按 top-k +
// 溢出行治理——持续探索模式的 finding 随任务时长线性增长，全量渲染会无界
// 吃掉问答调用的输入预算。
const findingsTopN = 20

// severityRank 给自由文本 severity 定序（大小写不敏感前缀匹配，与 finding
// 模型的建议值对齐）：问答最相关的是最严重的成果而非最新的，截断只丢低危。
// 同级保持 ListByTask 的 created_at DESC 稳定序。
func severityRank(sev string) int {
	l := strings.ToLower(sev)
	switch {
	case strings.HasPrefix(l, "critical"):
		return 5
	case strings.HasPrefix(l, "high"):
		return 4
	case strings.HasPrefix(l, "medium"):
		return 3
	case strings.HasPrefix(l, "low"):
		return 2
	case strings.HasPrefix(l, "info"):
		return 1
	default:
		return 0
	}
}

// renderFindingsSummary 渲染问答用的 finding 摘要：严重度降序取 top-N，
// 溢出以计数行显式留痕（不静默）。
func renderFindingsSummary(fs []finding.Finding) string {
	if len(fs) == 0 {
		return "（暂无 finding）"
	}
	sorted := make([]finding.Finding, len(fs))
	copy(sorted, fs)
	sort.SliceStable(sorted, func(i, j int) bool {
		return severityRank(sorted[i].Severity) > severityRank(sorted[j].Severity)
	})
	shown := sorted
	if len(sorted) > findingsTopN {
		shown = sorted[:findingsTopN]
	}
	var b strings.Builder
	for i, f := range shown {
		fmt.Fprintf(&b, "%d. [%s] %s\n", i+1, f.Severity, f.Summary)
	}
	if len(sorted) > len(shown) {
		fmt.Fprintf(&b, "（另有 %d 条较低严重度的 finding，完整清单见漏洞页）\n", len(sorted)-len(shown))
	}
	return b.String()
}

// validateBriefs 逐条校验一批下发输入：brief 就是任务目标的主体，守目标的长度契约
// （task.ValidateGoal）。任何一条不合格整批拒绝，错误带上行号。
func validateBriefs(briefs []string) error {
	for i, b := range briefs {
		if err := task.ValidateGoal(b); err != nil {
			return fmt.Errorf("第 %d 行：%w", i+1, err)
		}
	}
	return nil
}

// RoleRouter 按调用者角色取模型：角色即模型池的键（framework Router 按它选成员，带
// retry/审计包装）。唯一职责是把业务侧的角色名接到模型池上。
type RoleRouter struct {
	Router *fwllm.Router
}

// withConversation 记下对话内调用的审计归属：入口（意图分类、问答、标题生成）调用，
// 之后这条调用链上的 LLM 调用都记到这个对话下（智能体运行的调用归属任务，不经这里）。
func withConversation(ctx context.Context, conversationID string) context.Context {
	meta := fwllm.CallMetaFromContext(ctx)
	meta.ConversationID = conversationID
	return fwllm.WithCallMeta(ctx, meta)
}

// auditContext 给本次调用补上角色标签，保留入口记下的归属（对话）。
func auditContext(ctx context.Context, role string) context.Context {
	meta := fwllm.CallMetaFromContext(ctx)
	meta.Role = role
	return fwllm.WithCallMeta(ctx, meta)
}

// providerGen 是 RoleRouter 解析出的生成器：把 Router 侧已包好 retry 的 Provider
// 适配成 Generator 形状（assistant/intent 的最小依赖接口），审计角色随生成器携带——
// 调用时补进 ctx（归属由入口经 withConversation 记下）。
type providerGen struct {
	p         fwllm.Provider
	auditRole string // llm_invocation.role 标签（assistant 等）
}

func (g providerGen) Generate(ctx context.Context, msgs []fwllm.Message, tools []fwllm.ToolSchema) (fwllm.Result, error) {
	if g.auditRole != "" {
		ctx = auditContext(ctx, g.auditRole)
	}
	resp, err := g.p.Complete(ctx, fwllm.Request{Messages: msgs, Tools: tools})
	if err != nil {
		return fwllm.Result{}, err
	}
	return g.resultOf(resp), nil
}

// resultOf 把非流式 Response 收敛成 Generator Result（附 provider/model 归属）。
func (g providerGen) resultOf(resp fwllm.Response) fwllm.Result {
	return fwllm.Result{
		Content: resp.Content, ToolCalls: resp.ToolCalls, Usage: resp.Usage,
		FinishReason: resp.FinishReason, Thinking: resp.Thinking,
		Provider: g.p.ProviderID(), Model: g.p.ModelID(),
	}
}

// generateStream 流式生成：正文与扩展思考增量分别回调（可空；provider 不支持
// 流式时退化为无增量的一次性返回）。返回值与 generate 同构。
func (r *RoleRouter) generateStream(ctx context.Context, role string, msgs []fwllm.Message, tools []fwllm.ToolSchema, onText, onThinking func(chunk string)) (fwllm.Result, error) {
	p, err := r.Router.For(ctx, fwllm.CallRole(role))
	if err != nil {
		return fwllm.Result{}, err
	}
	ctx = auditContext(ctx, role)
	ch, err := p.Stream(ctx, fwllm.Request{Messages: msgs, Tools: tools})
	if err != nil {
		if errors.Is(err, fwllm.ErrStreamingUnsupported) {
			resp, cerr := p.Complete(ctx, fwllm.Request{Messages: msgs, Tools: tools})
			if cerr != nil {
				return fwllm.Result{}, cerr
			}
			return providerGen{p: p}.resultOf(resp), nil
		}
		return fwllm.Result{}, err
	}
	resp, err := fwllm.CollectStream(ctx, ch, onText, onThinking)
	if err != nil {
		return fwllm.Result{}, err
	}
	return providerGen{p: p}.resultOf(resp), nil
}

// generator 解析 role 对应的 Generator（Provider 已在 Router 侧包好 retry）。
func (r *RoleRouter) generator(ctx context.Context, role string) (providerGen, error) {
	p, err := r.Router.For(ctx, fwllm.CallRole(role))
	if err != nil {
		return providerGen{}, err
	}
	return providerGen{p: p, auditRole: role}, nil
}

// GenerateStream 满足 assistant.Deps：流式生成（assistant 角色），正文/思考增量分别回调广播。
func (s *Service) GenerateStream(ctx context.Context, msgs []fwllm.Message, tools []fwllm.ToolSchema, onText, onThinking func(chunk string)) (fwllm.Result, error) {
	return s.Router.generateStream(ctx, string(fwllm.CallAssistant), msgs, tools, onText, onThinking)
}

// PublishDelta 满足 assistant.Deps：广播一帧回答增量（agent_name=assistant，
// channel ∈ {text, thinking}——前端 assistant 道的双通道）。
func (s *Service) PublishDelta(ctx context.Context, conversationID, channel, text string) error {
	return s.Publisher.PublishDelta(ctx, conversationID, assistant.MemberCode, "", channel, text)
}

// AppendAssistant 满足 assistant.Deps：落 assistant 消息（metadata.thinking 携带思考终稿），
// 返回 SSE payload。
//
// metadata 规范化：thinking 为空时不序列化该字段（保持 wire/数据库清洁），
// 避免前端收到 `{"thinking":""}` 空字符串或 `{"thinking":{}}` 空对象导致渲染异常。
func (s *Service) AppendAssistant(ctx context.Context, conversationID, content, thinking string, replyTo int64) ([]byte, error) {
	fields := map[string]any{}
	if thinking != "" {
		fields["thinking"] = thinking
	}
	if replyTo > 0 {
		fields["reply_to"] = replyTo
	}
	var meta json.RawMessage
	if len(fields) > 0 {
		// 只把有的字段序列化进 metadata，避免空字符串污染数据
		m, err := json.Marshal(fields)
		if err != nil {
			// 序列化失败（极端情况，如 thinking 含非法 UTF-8）：降级为 nil metadata，
			// 不阻断消息落库，但记录告警以便排查。
			conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("回答的 metadata 序列化失败，降级为 nil")
		} else {
			meta = m
		}
	}
	// thinking 为空或序列化失败时 meta=nil → metadata 列存 NULL → 前端 Metadata 为 null（符合类型契约）
	msg, err := s.Conversations.AppendMessage(ctx, conversationID, conversation.RoleAssistant, conversation.KindMessage, content, meta)
	if err != nil {
		return nil, err
	}
	return json.Marshal(msg)
}

// Publish 满足 assistant.Deps：推 SSE。
func (s *Service) Publish(ctx context.Context, conversationID string, payload []byte) error {
	err := s.Publisher.Publish(ctx, conversationID, payload)
	if err != nil {
		// 推送失败的用户端表现是「没有实时输出」——best-effort 不阻断，
		// 但必须留痕，否则无从排查（重连补历史是唯一恢复通道）。
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("SSE 推送失败（补历史可见，实时流缺失）")
	}
	return err
}

// StartConversation 满足 httpapi.ConversationStarter：建会话 + 落用户首条消息 + **同步意图闸**。
//
// 分类必须留在请求路径：StartResponse 的 task_id 是程序化调用方（e2e 触发器、
// API 集成）拿任务句柄的唯一通道，异步分发会让该字段结构性恒空（契约破裂，
// 消费方无从发现任务）。分类是单 token 的 simple 档调用（秒级），同步代价
// 可忽略；真正慢的是助手回答与扫描执行——两者保持异步（原「GLM 慢时浏览器
// 干等几十秒」的病灶在慢回答，不在分类）。
//
// scenario 是首条消息选定的场景（nil = 缺省，"" = 无场景）：助手按它带着场景背景，消息若被判为要执行，
// 所建的任务也用它。带了选择就记在会话上，之后这条会话里的消息没再选时沿用它。在建会话之前核对。
func (s *Service) StartConversation(ctx context.Context, brief string, attachments []attachment.Ref, scenario *string, askOnly bool, refs []string) (string, string, error) {
	// 新会话还没有任务，没有可引用的工作项；接口层已经拦下，这里再守一道。
	if len(refs) > 0 {
		return "", "", workgroup.ErrNoWorkItems
	}
	// 纯附件消息：时间线存原文（空文本 + 芯片），分类/标题/下发用附件名折算值。
	dispatchBrief := effectiveBrief(brief, attachments)
	// 目标长度在建会话、落消息、意图分类之前核对：超长的消息不该留下空会话、白付一次分类调用
	if err := task.ValidateGoal(dispatchBrief); err != nil {
		return "", "", err
	}
	sc, err := s.resolveScenario(ctx, scenario)
	if err != nil {
		return "", "", err
	}
	created, err := s.Conversations.CreateConversation(ctx, BriefTitle(dispatchBrief), "")
	if err != nil {
		return "", "", fmt.Errorf("create conversation: %w", err)
	}
	conversationID := created.ID
	if scenario != nil {
		if _, err := s.Conversations.SetScenario(ctx, conversationID, *scenario); err != nil {
			return "", "", err
		}
	}
	msg, err := s.Conversations.AppendMessage(ctx, conversationID, conversation.RoleUser, conversation.KindMessage, brief, humanMessageMeta(ctx, nil, attachments, askOnly, nil))
	if err != nil {
		return "", "", fmt.Errorf("append user message: %w", err)
	}

	kind, clsErr := s.messageIntent(ctx, conversationID, msg.Seq, dispatchBrief, askOnly)
	if clsErr != nil {
		return conversationID, "", clsErr
	}
	if kind != intent.Action {
		go s.answerAsync(conversationID, msg.Seq, sc, s.withInlineTexts(ctx, dispatchBrief, attachment.Dest{ConversationID: conversationID}, attachments)) //nolint:gosec // G118：回答独立于请求生命周期
		return conversationID, "", nil
	}

	taskID, _, err := s.createTask(ctx, dispatchBrief, conversationID, attachments, msg.Seq, sc)
	if err != nil {
		return conversationID, "", fmt.Errorf("dispatch task: %w", err)
	}
	go s.genTitle(conversationID, dispatchBrief) //nolint:gosec // G118：标题生成独立生命周期
	return conversationID, taskID, nil
}

// 会话上文参与 assistant/意图分类的体量钳制：轮次条数、单条 rune、总 token。
// 上文是增强不是主体——超出即丢最旧（对话记忆的价值重心在近端），绝不因
// 上文体量放大回答成本。
const (
	recentTurnCount    = 12   // 参与上文的 user/assistant 消息条数上限
	recentTurnTokens   = 4000 // 上文总 token 预算
	recentTurnMaxRunes = 4000 // 单条钳制 rune（与时间线落库截断同口径）
)

// History 满足 assistant.Deps：取会话里当前消息（序号 beforeSeq）之前的对话上文。LatestMessages
// 取最近 N 条真实对话消息（agent 过程事件天然排除），从最新往回收纳、超总预算丢最旧。当前
// 消息已由入口先落库，按序号截在它之前——不按正文排除：交给回答的文本可能拼接过附件，同一
// 对话也可能接连发出同文消息。
func (s *Service) History(ctx context.Context, conversationID string, beforeSeq int64) ([]fwllm.Message, error) {
	msgs, err := s.Conversations.LatestMessages(ctx, conversationID, beforeSeq, recentTurnCount)
	if err != nil {
		return nil, err
	}
	// 从最新往回收纳，超预算即止（丢最旧保最新）
	kept := make([]fwllm.Message, 0, len(msgs))
	used := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		content := textx.TruncateRunes(msgs[i].Content, recentTurnMaxRunes, "…（截断）")
		t := fwllm.EstimateTokens(content)
		if used+t > recentTurnTokens && len(kept) > 0 {
			break
		}
		used += t
		kept = append(kept, fwllm.Message{Role: fwllm.MessageRole(msgs[i].Role), Content: content})
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return kept, nil
}

// classifyIntent 用 simple 档模型判定消息意图。provider 不可用返回显式 error
// （入口方自行决定报错还是提示），不静默降级成提问。会话上文读取失败仅告警并
// 去上文分类——分类闸失明才是主功能失效，上文只是指代消解的增强。
func (s *Service) classifyIntent(ctx context.Context, conversationID string, msgSeq int64, content string) (intent.Kind, error) {
	ctx = withConversation(ctx, conversationID)
	g, err := s.Router.generator(ctx, string(fwllm.CallAssistant))
	if err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("意图分类 provider 失败")
		return intent.Ask, fmt.Errorf("intent classify provider: %w", err)
	}
	recent, hErr := s.History(ctx, conversationID, msgSeq)
	if hErr != nil {
		conversationLog.Warn().Err(hErr).Str("conversation_id", conversationID).Msg("读会话上文失败，去上文分类")
		recent = nil
	}
	return intent.Classify(ctx, g, content, recent)
}

// answer 让助手回答一条消息。背景在读上文之前取定：场景与会话所选（或任务快照）的同一份、群里的成员
// （见 members）、群公告现取；哪一样读不到就报错，不带着残缺的背景回答。助手没有工具，背景只是资料。
// taskID 为空是普通会话。
func (s *Service) answer(ctx context.Context, conversationID, taskID string, sc *task.Scenario, reply func(a *assistant.Service) error) error {
	announcement, _, err := s.Conversations.CurrentAnnouncement(ctx, conversationID)
	if err != nil {
		return fmt.Errorf("读群公告: %w", err)
	}
	members, err := s.members(ctx, conversationID, taskID)
	if err != nil {
		return err
	}
	scene := assistant.Scene{Announcement: announcement, Members: members}
	if sc != nil {
		scene.ScenarioName, scene.ScenarioBody = sc.Name, sc.Body
	}
	return reply(assistant.New(s, scene))
}

// members 是助手回答时看到的群成员：普通会话只有提问的人与助手；工作群另有群主与四个工作成员。
// 成员的显示名与职责取自智能体的生效配置——与工作群名册同一个来源（agent.Team）。
func (s *Service) members(ctx context.Context, conversationID, taskID string) (*assistant.Members, error) {
	m := &assistant.Members{Workgroup: taskID != ""}
	if taskID != "" {
		owner, err := s.Conversations.OwnerName(ctx, conversationID)
		if err != nil {
			return nil, err
		}
		m.Owner = owner
	}
	team, err := s.team(ctx)
	if err != nil {
		return nil, fmt.Errorf("读工作成员: %w", err)
	}
	for _, a := range team {
		m.Team = append(m.Team, assistant.Member{Name: a.Name, Description: a.Description})
	}
	return m, nil
}

// team 给出四个工作成员的生效配置（名册的固定次序）。成员的显示名在 dispatch 里只从这里取：@ 选择器
// 展示的、手敲的点名识别的、助手的成员名册与公开记录里出现的，与工作群名册接口（agent.Team）是同一份，
// 改了角色名不会有哪一处对不上。没装配智能体配置时沿用出厂名册。
func (s *Service) team(ctx context.Context) ([]agent.Agent, error) {
	if s.AgentNames == nil {
		return agent.Team(nil), nil
	}
	configured, err := s.AgentNames.Agents(ctx)
	if err != nil {
		return nil, err
	}
	return agent.Team(configured), nil
}

// Record 满足 assistant.Deps：本会话当前的公开记录（讨论、各智能体一轮的结论、任务状态节点）。
// 成员按显示名出现，取各智能体的生效配置——与工作群名册同一个来源。
func (s *Service) Record(ctx context.Context, conversationID string, beforeSeq int64) (assistant.Record, error) {
	msgs, more, err := s.Conversations.LatestPublicRecord(ctx, conversationID, beforeSeq, assistant.RecordEntries)
	if err != nil {
		return assistant.Record{}, err
	}
	names, err := s.agentNames(ctx)
	if err != nil {
		return assistant.Record{}, err
	}
	out := assistant.Record{Entries: make([]assistant.Entry, 0, len(msgs)), More: more}
	for _, m := range msgs {
		var meta struct {
			Kind      string `json:"kind"`
			Actor     string `json:"actor"`
			AgentName string `json:"agent_name"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(m.Metadata, &meta); err != nil {
			return assistant.Record{}, fmt.Errorf("解析公开记录 %d: %w", m.Seq, err)
		}
		author, text := "系统", m.Content
		switch meta.Kind {
		case "reasoning":
			if name := names[meta.AgentName]; name != "" {
				author = name
			} else {
				author = meta.AgentName
			}
			if meta.Text != "" {
				text = meta.Text
			}
		case "discussion":
			author = meta.Actor
			if author == "" {
				// 工作成员的发言：作者在 agent_name 里，按显示名出现
				if author = names[meta.AgentName]; author == "" {
					author = "未知作者"
				}
			}
		}
		out.Entries = append(out.Entries, assistant.Entry{Seq: m.Seq, Author: author, Text: text})
	}
	return out, nil
}

func (s *Service) agentNames(ctx context.Context) (map[string]string, error) {
	team, err := s.team(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(team))
	for _, a := range team {
		names[a.Code] = a.Name
	}
	return names, nil
}

// answerAsync 助手回答的异步生成：增量经 SSE 打字机流出，全文落库兜底。
// 回答生成慢（数十秒级），独立 context 不随请求结束被 cancel。
func (s *Service) answerAsync(conversationID string, msgSeq int64, sc *task.Scenario, brief string) {
	ctx, cancel := context.WithTimeout(withConversation(context.Background(), conversationID), dispatchAnswerTimeout)
	defer cancel()
	if err := s.answer(ctx, conversationID, "", sc, func(a *assistant.Service) error {
		return a.Answer(ctx, conversationID, msgSeq, brief)
	}); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("助手回答失败")
		s.publishNotice(ctx, conversationID, "（回答生成失败，请重试）")
	}
}

// noticeWriteTimeout 是失败提示落库与广播的时限。
const noticeWriteTimeout = 5 * time.Second

// publishNotice 落一条系统提示并广播（异步分支失败/忙碌时给时间线的可见反馈，替代原 409/500
// 错误路径——异步分支没有 HTTP 响应可承载错误）。它是系统的交代，不挂在助手名下。用自己的时限、不随
// 调用方取消：失败常常正是调用方的预算耗尽，沿用那个已到期的 ctx 提示就写不进去。
func (s *Service) publishNotice(ctx context.Context, conversationID, text string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noticeWriteTimeout)
	defer cancel()
	msg, err := s.Conversations.AppendNotice(ctx, conversationID, text)
	if err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Str("text", text).Msg("提示消息落库失败")
		return
	}
	_ = s.Publisher.PublishMessage(ctx, conversationID, msg)
}

// genTitle 用 simple 档模型把 brief 总结成 ≤16 字的简短标题，回填 conversation.title（人改过的
// 标题不覆盖）。异步调用（独立 context，不随请求结束被 cancel）；失败静默（保留 BriefTitle 兜底）。
func (s *Service) genTitle(conversationID, brief string) {
	ctx, cancel := context.WithTimeout(withConversation(context.Background(), conversationID), 20*time.Second)
	defer cancel()
	g, err := s.Router.generator(ctx, string(fwllm.CallAssistant)) // 短调用，assistant 角色可以配便宜的小模型
	if err != nil {
		return
	}
	// 标题只需要大意：brief 钳长后进 prompt（标题生成是单发便宜档调用，
	// 不该为病态长 brief 买单）。
	prompt := "把下面的渗透测试任务描述总结成一个不超过 16 字的简短中文标题，" +
		"突出目标和测试类型（如「DVWA SQL注入渗透」）。只输出标题本身，不要引号、不要解释。\n\n任务：" + textx.TruncateRunes(brief, 2000, "…（截断）")
	res, err := g.Generate(ctx, []fwllm.Message{{Role: fwllm.RoleUser, Content: prompt}}, nil)
	if err != nil {
		return
	}
	title := strings.TrimSpace(strings.Trim(strings.TrimSpace(res.Content), `"'「」`))
	if r := []rune(title); len(r) > 24 { // 防 LLM 超长，硬截兜底
		title = string(r[:24])
	}
	if title == "" {
		return
	}
	// 人改过的标题不覆盖（改名在生成之前或期间都一样，见 SetGeneratedTitle）。
	if _, err := s.Conversations.SetGeneratedTitle(ctx, conversationID, title); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("回填生成的标题失败")
	}
}

// batchTitle 是批次（及定时模板）的名称：未填写时取首个目标的摘要，与对话发起的批次
// 同一规则。名称因此总在写入时确定（库里不为空），读取侧直接用，不再各自推导。
func batchTitle(title string, briefs []string) string {
	if title != "" || len(briefs) == 0 {
		return title
	}
	return BriefTitle(briefs[0])
}

// BriefTitle 取 brief 前 40 字（rune 安全，不截半个中文）作会话标题与默认批次名。
func BriefTitle(brief string) string {
	const maxRunes = 40
	r := []rune(brief)
	if len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return brief
}
