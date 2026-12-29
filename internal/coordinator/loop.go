// loop.go 认知循环的装配与驱动：四 Agent 组装、任务状态监视器，并把一轮交给运行协调器裁定结局。
// （裁定在 ruling.go；agent 启停 / 任务状态监视器 / 工具遥测分别见 lifecycle.go / task_state_watcher.go /
// telemetry.go。）
//
// 本包属于领域中立核心层：只认识四个角色、探索图与扩展插槽（工具构造、配方形状与复现通道、
// 交付管道），不引入任何具体业务领域或传输实现。具体部署的领域扩展由上层装配方（如
// internal/runner）经 Deps 注入。
package coordinator

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	configstore "github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/discussion"
	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/executor"
	"github.com/V3teran/liusha/internal/explorationgraph"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/monitor"
	"github.com/V3teran/liusha/internal/planner"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/repro"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// RunActivity 向所属 run 的存活心跳登记一个在途操作：until 是它最晚结束的时刻，返回的撤销函数
// 在操作结束时调用。运行恢复器只凭心跳判定一轮 run 是否还在被推进，所以凡是有期限的等待——
// 在途的工具调用、规划者失败后的冷却——都经它登记；接口在使用方定义，*runner.Heartbeats 满足它。
type RunActivity interface {
	Busy(runID string, until time.Time) (release func())
}

// Deps 是一次认知循环的全部外部依赖（由调用方装配注入；全部字段只读）。
// 显式依赖结构让循环装配可以脱离队列与领域实现单测。
type Deps struct {
	// AgentRunID 是本次认知循环所属的 agent_run.id：模型调用、工具调用与交付归属到它。
	// 由调用方按投递消息注入——一个任务可有多个 run（暂停后继续、停机中断续跑、僵尸回收重投），
	// 循环不能自行按任务反查。
	AgentRunID string
	// Scenario 是任务的场景块（scenario.Render，由调用方按任务行的场景快照渲染；空 = 无场景）：
	// 四个 agent 的系统提示词末尾拼同一份。与章程并列的独立输入，不拼进章程。
	Scenario string
	// Constraints 是约束块的来源（通用约束 + 本任务所属批次的约束，constraint.Render 的结果）：
	// 四个 agent 每次推理开始时现取，拼在场景块之后（nil = 无约束）。
	Constraints constraint.Source
	// Announcement 是群公告的来源（工作群当前的公告正文）：四个 agent 每次推理开始时现取，拼在
	// 约束块之后（nil = 这个任务没有工作群）。公告是群主写给全体成员的协作约定，对四个智能体
	// 同样生效；它覆盖不了约束，也代替不了审批。
	Announcement agentbase.AnnouncementSource
	// ApprovalRules 是适用于本任务的审批规则的来源：拼进执行者与评估者的系统提示词，会作用到
	// 外部的调用执行之前拿它比对（nil = 没有审批规则，也就没有审批）。
	ApprovalRules approval.RuleSource
	Graph         *explorationgraph.Store
	EventBus      bus.EventBus
	CfgStore      *configstore.Store
	Router        *fwllm.Router
	Logger        zerolog.Logger

	Skills        *skill.StoreReader
	ToolsManifest *manifest.ToolManifest

	// 领域与环境扩展插槽（由调用方按部署注入，核心层不感知具体领域实现）：
	//   - BuildTools：按该角色的 skill 视图与白名单构造外部工具（nil = 无外部工具）
	//   - FunctionAvailable / CLIAvailable：判定当前环境工具是否可用（nil = 全部可用）
	//   - Repro：可用的配方形状注册表（nil = 只含内置 steps）
	//   - Replayers：各配方形状对应的机器复现通道（按 kind 名索引）
	//   - ClaimSink：坐实主张的外部交付管道（nil = 不对外交付）
	BuildTools        func(skills skill.Reader, names []string) []registry.Tool
	FunctionAvailable func(name string) bool
	CLIAvailable      func(name string) bool
	Repro             *repro.Registry
	Replayers         map[string]evaluator.Replayer
	ClaimSink         evaluator.ClaimSink

	// 遥测与任务控制面后端
	ToolCalls ToolCallLog
	Tasks     *task.Store
	// Runs 是 agent_run 的行面：任务状态监视器据此发现本 run 已被运行恢复器回收（nil = 不监视，只供
	// 不经 runner 的调用方测试使用）。
	Runs RunStateReader

	MaxActionsPerTask int // 动作预算：一个任务最多执行多少个动作（0 = 不限）

	// 任务宽度与监察节律，取自部署配置（启动期快照，改后重启生效）：ActionParallelism
	// 是一个任务同时执行的动作数上限，VerificationParallelism 是评估者同时验证的假设数
	// 上限，MonitorInterval 是监察者两次全局评估的间隔。它们只表达一个任务想跑多宽；
	// 对模型账户的保护不在这三个数上——同一账户同时在途的请求数由 LLM 层按
	// 每个 provider 行声明的账号上限统一限制（「模型」页），超出的调用排队等名额。
	ActionParallelism       int
	VerificationParallelism int
	MonitorInterval         time.Duration

	// StepLLMTimeout 是单步 LLM 看门狗上限（系统配置 runtime 组快照，配置与热改都校验为正）：
	// 压缩链的时间预算由它推导，它与工具超时上限一起决定动作停摆的判定时长（executor.StallTimeout）。
	StepLLMTimeout time.Duration

	// RunActivity 把在途的工具调用与规划者的冷却登记到所属 run 的存活心跳（由调用方提供；
	// nil = 不登记）。模型调用由调用方在调用链上自行登记。
	RunActivity RunActivity

	// RecordAdoption 记下新排的动作用到了哪条知识（由调用方接到知识库；nil = 不记）：规划者在
	// 动作上写下做法出自哪条知识，动作了结后知识库据此落定这条知识被采用得做没做成。
	RecordAdoption planner.RecordAdoption

	// ContextRatios 是各角色的上下文历史预算占比（DB compaction 组在任务开始时
	// 的快照，装配层现读传入；预算 = 比例 × 本角色路由 provider 的 context_window，
	// 0 值由压缩器回退内置兜底）。
	ContextRatios ContextRatios

	// ToolLimits 是工具运行时限制（DB runtime 组任务开始时快照；0 值由使用点
	// 回退内置默认）。
	ToolLimits ToolLimits

	// 会话思考流（四 agent 推理实时进时间线）：两者齐备且 conversationID 非空才启用。
	Conversations  *conversation.Store
	EventPublisher *convstream.Publisher

	// Respond 把一次回应排进队列（群内求答要请被点到的成员回应；nil = 不装求答工具，只发言）。
	Respond discussion.RespondQueue
	// AskWait 是群内求答最多等多久（≤0 取缺省，见 discussion.NewAskTool）。
	AskWait time.Duration
	// Wakes 是任务唤醒事件的来源（见 internal/taskwake）：接口层改了任务，在跑的这一轮当场知道。
	// nil = 没有事件，任务行的变化只靠任务状态监视器按周期发现。
	Wakes TaskWakeSource
}

// TaskWakeSource 是任务唤醒事件的来源：订阅一个任务的事件，返回的通道在 ctx 结束时关闭。
// 事件只是加速，正确性不依赖它——任务行与探索图是事实源，轮询兜底。
type TaskWakeSource interface {
	Subscribe(ctx context.Context, taskID string) (<-chan taskwake.Event, error)
}

// ContextRatios 是各角色上下文历史预算占 config 比例（系统配置 compaction 组快照）。
type ContextRatios struct {
	Planner   float64
	Executor  float64
	Evaluator float64
	Monitor   float64
}

// ToolLimits 是工具运行时限制（系统配置 runtime 组快照）。
type ToolLimits struct {
	StepToolTimeoutSeconds int // 工具单步超时上限秒（参与推导执行者看门狗停摆时长）
	// ToolOutputWindowBytes 是单条工具结果进模型上下文的窗口（字节）：ReAct 运行时统一收口——超过时
	// 留开头与结尾、中间省略并写明省掉多少；工具自己不裁剪。
	ToolOutputWindowBytes int
}

// Ruling 是一次 run 的报告：调用方据此收尾，停止原因写入时间线终态节点。
type Ruling struct {
	RulingKind RulingKind // 停止原因
	// GoalBasis 是收敛所依据的目标（仅自然收敛时有值）：任务以它为前置落 completed，
	// 收敛之后目标被调整或又有了待执行动作则不结束（见 task.Store.Finish）。
	GoalBasis explorationgraph.GoalBasis
	// Note 是规划者对这次收敛的说明（仅自然收敛时有值）：任务的结束说明。
	Note            string
	WrapUpObjection *string
}

// Run 驱动一次任务的认知循环：四个领域 agent（planner/executor/evaluator/monitor）
// 经 bus 广播协作，探索图为共享状态面；运行协调器裁定出结局后返回。
//
// 任务要做什么在探索图上（根目标，随任务创建、经 task.Store 改写），run 不另带目标。
func Run(ctx context.Context, d *Deps, taskID, conversationID string) (Ruling, error) {
	return d.run(ctx, taskID, conversationID)
}

// run 是 Run 的内部实现（拆一层让 Run 的签名稳定、内部演进不惊动调用方）。
func (d *Deps) run(ctx context.Context, taskID, conversationID string) (Ruling, error) {
	d.Logger.Info().Str("task_id", taskID).Str("agent_run_id", d.AgentRunID).Msg("认知循环启动")

	if d.Graph == nil || taskID == "" || d.EventBus == nil {
		return Ruling{}, fmt.Errorf("graph and eventBus are required")
	}

	// 根目标代表任务本身，随任务创建（task.Store.Create）；没有根目标就无从规划。
	root, ok, err := d.Graph.RootObjectiveOf(ctx, taskID)
	if err != nil {
		return Ruling{}, err
	}
	if !ok {
		return Ruling{}, fmt.Errorf("任务 %s 没有根目标", taskID)
	}

	// 本 run 此刻独占任务：之前的 run 留下的在途动作（进程崩溃、或新旧 run 重叠时
	// 旧 run 尚未交还）交还 open 重新执行。旧 run 若仍活着，它迟到的结果因认领归属
	// 不符而落空。
	reclaimed, err := d.Graph.ReclaimRunningActions(ctx, taskID)
	if err != nil {
		return Ruling{}, fmt.Errorf("回收上一 run 的在途动作: %w", err)
	}
	if reclaimed > 0 {
		d.Logger.Info().Int("count", reclaimed).Msg("已交还上一 run 留下的在途动作")
	}

	// 同理交还任务里的验证中假设（上一 run 认领 pending→verifying 后没落定的）：交还不看认领者
	// ——本 run 此刻独占任务，被硬杀的 run 留下的验证中假设不会再有人交还。运行恢复器把它们
	// 算作在途，不会重投正在验证的假设；新 run 的评估者重新抢占。
	releasedHyps, err := d.Graph.ReleaseVerifyingHypotheses(ctx, taskID)
	if err != nil {
		d.Logger.Warn().Err(err).Msg("交还验证中假设失败，不阻断新 run")
	} else if releasedHyps > 0 {
		d.Logger.Info().Int("count", releasedHyps).Msg("已交还任务里的验证中假设")
	}

	stack, err := d.assembleStack(ctx, taskID, conversationID)
	if err != nil {
		return Ruling{}, err
	}
	// 思考流随循环关闭：冲刷未发增量（终态消息由各 agent 的 Done 落）。
	defer stack.stream.Close()

	// 启动四个 Agent（异步；启停封装成 agentLifecycle，主流程收尾与任务状态监视器共用 Stop）
	lifecycle := newAgentLifecycle(ctx, d.Logger, []agentSpec{
		// 规划者不停下来等审批：一轮规划停着，整个任务就排不出新的动作；比中规则的调用不做，需要它就排成动作
		{code: constants.AgentCodePlanner, noApprovalWait: "规划", start: stack.plannerAgent.Run},
		{code: constants.AgentCodeExecutor, start: stack.executorAgent.Run},
		{code: constants.AgentCodeEvaluator, start: stack.evaluatorAgent.Run},
		{code: constants.AgentCodeMonitor, start: stack.monitorAgent.Run},
	}, func(code string, err error) {
		// agent 主动返回 = 致命失败（各 agent 的瞬时故障在内部自愈）：终结任务并上报原因。
		stack.coordinator.Fail(fmt.Errorf("%s agent: %w", code, err))
	})

	lifecycle.Start()
	defer lifecycle.Stop()

	// 任务状态监视器：终态 / 暂停 / 本 run 被回收 → 停 agents、携精确停止原因结束本 run。
	watcher := &TaskStateWatcher{
		taskID: taskID,
		runID:  d.AgentRunID,
		tasks:  d.Tasks,
		runs:   d.Runs,
		goal:   root.Goal(),
		stopRun: func(reason RulingKind) {
			// 先登记停止原因再停 agents：停 agents 要等在途工作退出，这段时间里运行协调器若先按
			// 别的结局（动作预算）裁定，暂停或停止就被报成了另一种结局。
			stack.coordinator.Abort(reason)
			lifecycle.Stop()
		},
		onGoalChanged: func() {
			stack.plannerAgent.RequestReplan("任务目标已被用户调整：按新目标重新规划（按旧目标排出、尚未开始的动作已撤回）", nil)
			stack.monitorAgent.RequestReview("任务目标已被用户调整：复核在途动作是否仍服务于新目标")
		},
		logger: d.Logger.With().Str("component", "task_state_watcher").Logger(),
	}
	stopWatch := watcher.start(ctx)
	defer stopWatch()

	// 接口层改了这个任务（指派、追加要求、审批落定、暂停……）就立刻知道：不等下一个监视周期。
	if d.Wakes != nil {
		stopWakes := d.subscribeWakes(ctx, taskID, stack, watcher)
		defer stopWakes()
	}

	d.Logger.Info().Msg("四个 Agent 已启动，等待任务完成")

	// 阻塞等待运行协调器裁定结局，随后停止所有 Agent
	result := stack.coordinator.Start(ctx)
	lifecycle.Stop()

	d.Logger.Info().
		Int64("duration_ms", result.Duration.Milliseconds()).
		Int("actions", result.Actions).
		Int("results", result.Results).
		Str("stop_reason", string(result.RulingKind)).
		Msg("认知循环完成")

	report := Ruling{
		RulingKind:      result.RulingKind,
		GoalBasis:       result.GoalBasis,
		Note:            result.Note,
		WrapUpObjection: result.WrapUpObjection,
	}
	// 致命失败上抛：调用方按出错终结任务。
	return report, result.Err
}

// agentConfigs 是四个 agent 的生效配置（出厂值叠加用户自定义）。
type agentConfigs struct {
	executor  agent.Agent
	planner   agent.Agent
	evaluator agent.Agent
	monitor   agent.Agent
}

// loadAgentConfigs 经 cfgStore 读四个 agent 的生效配置（用户层走三级缓存），工具名单收窄到
// 当前环境可用的部分。读失败这一轮不开始，带着原错误交回：此前降级成空配置接着跑，章程为空
// 的规划者按冷却撞满十次（约十一分钟）才终止、监察者每次评估都失败，任务最后以「章程为空」结束，
// 真正的原因（库读失败）只留在一条告警日志里。
func (d *Deps) loadAgentConfigs(ctx context.Context) (agentConfigs, error) {
	var firstErr error
	getCfg := func(code string) agent.Agent {
		cfg, err := d.CfgStore.Agent(ctx, code)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("读取 %s 的配置: %w", code, err)
			}
			return agent.Agent{Code: code}
		}
		return d.restrictToAvailable(cfg)
	}
	cfgs := agentConfigs{
		executor:  getCfg(constants.AgentCodeExecutor),
		planner:   getCfg(constants.AgentCodePlanner),
		evaluator: getCfg(constants.AgentCodeEvaluator),
		monitor:   getCfg(constants.AgentCodeMonitor),
	}
	return cfgs, firstErr
}

// agentStack 是一次认知循环装配的产物：四 Agent 与裁定结局的运行协调器。
type agentStack struct {
	stream         *reasoning.Stream // 会话思考流（Close 冲刷残留增量）
	coordinator    *RunCoordinator
	executorAgent  *executor.Agent
	evaluatorAgent *evaluator.Agent
	plannerAgent   *planner.Agent
	monitorAgent   *monitor.Agent
}

// assembleStack 装配四 Agent：配置 → 工具栈 → 各 Agent 构造器。
func (d *Deps) assembleStack(ctx context.Context, taskID, conversationID string) (*agentStack, error) {
	cfgs, err := d.loadAgentConfigs(ctx)
	if err != nil {
		return nil, err
	}

	// 会话思考流：四 agent 的推理增量实时进时间线（无会话时 no-op）。
	stream := reasoning.NewStream(d.EventPublisher, d.Conversations, conversationID, d.Logger)

	d.Logger.Info().
		Strs("cli_tools", cfgs.executor.CliTools).
		Int("cli_tools_count", len(cfgs.executor.CliTools)).
		Strs("skills", cfgs.executor.Skills).
		Msg("Executor Agent 配置已加载")

	// skill 渐进式加载视图：按各 agent 的 skills 声明从全集切白名单——
	// Tier 1（frontmatter 索引进 system prompt）与 Tier 2（skill_read 正文）共用同一视图。
	executorSkillView := skillView(d.Skills, cfgs.executor.Skills)
	evaluatorSkillView := skillView(d.Skills, cfgs.evaluator.Skills)

	agentRunID := d.AgentRunID
	reproReg := d.reproRegistry()

	// 工具注册表 + 拦截器链：遥测（tool_invocation 落库 + 活动打点）、时间线（工具过程事件进会话），
	// 以及审批的门（执行者、评估者与规划者的工具调用执行之前拿审批规则比对，排在最里层——遥测与
	// 时间线看到的是它的结论）。
	activity := executor.NewActivityTracker() // 动作进展：工具调用结束与推理步完成都记一次，看门狗据此判停摆
	reg := registry.New()
	// 群内工具（发言、求答）一轮运行共用一份账：一件事里说满了就不再说。
	speech := discussion.NewBudget()
	reg.AddInterceptor(d.toolRecordInterceptor(agentRunID, taskID, activity))
	reg.AddInterceptor(d.toolTimelineInterceptor(conversationID))
	gate := d.approvalGate(taskID)
	reg.AddInterceptor(newApprovalGate(gate, d.Logger).interceptor())
	// 注册表里的工具只给执行者用（其余角色各自构造、经 reg.WrapTool 入审计链），按执行者自己的名单
	// 构造：工具按读的一方能用什么定口径（invocation_read 读得到的调用记录以此为限）。
	if d.BuildTools != nil {
		for _, t := range d.BuildTools(executorSkillView, cfgs.executor.FunctionTools) {
			reg.Register(t)
		}
	}
	for _, t := range d.groupTools(cfgs, taskID, conversationID, constants.AgentCodeExecutor, cfgs.executor.FunctionTools, speech) {
		reg.Register(t)
	}

	// CLI 工具清单按白名单过滤
	filteredManifest := d.filterManifest(cfgs.executor.CliTools)

	// executor：Engine（ReAct）→ Agent
	executorAgent := d.buildExecutorAgent(ctx, taskID, agentRunID, cfgs.executor,
		filteredManifest, executorSkillView, executor.NewRegistry(reg), reproReg, stream.TapFor(constants.AgentCodeExecutor), activity,
		d.approvalCard(conversationID))

	// evaluator：评估者（ReAct judge）→ 复现晋升门 → Agent
	evaluatorAgent := d.buildEvaluatorAgent(ctx, taskID, conversationID, agentRunID, cfgs,
		evaluatorSkillView, reg, reproReg, speech, stream.TapFor(constants.AgentCodeEvaluator), d.approvalCard(conversationID),
		gate)

	// planner：白名单先与规划安全工具集求交——规划者不做执行面动作，白名单误配 "*" 不得把
	// 执行工具武装给规划者，角色边界由代码守护。工具按读的一方的口径构造（BuildTools 的第一个参数是
	// 这一方的技能视图）：规划者传它自己的，不借执行者的。
	var plannerTools []registry.Tool
	if d.BuildTools != nil {
		plannerTools = d.BuildTools(skillView(d.Skills, cfgs.planner.Skills), intersectPlannerSafeTools(cfgs.planner.FunctionTools))
		for i := range plannerTools {
			plannerTools[i] = reg.WrapTool(plannerTools[i]) // function 工具入共享审计链（遥测/时间线）
		}
	}
	// 群内工具不在规划安全工具的求交里（它们不是外部工具），按规划者的工具名单放行，同样入审计链
	for _, t := range d.groupTools(cfgs, taskID, conversationID, constants.AgentCodePlanner, cfgs.planner.FunctionTools, speech) {
		plannerTools = append(plannerTools, reg.WrapTool(t))
	}
	engine := planner.NewEngine(d.Router, d.Logger).
		WithCharter(cfgs.planner.Charter).
		WithScenario(d.Scenario).
		WithConstraints(d.Constraints).
		WithAnnouncement(d.Announcement).
		WithMaxIterations(cfgs.planner.MaxIterations).
		WithAgentRoster([]planner.AgentBrief{
			// 团队名册：planner 规划时读取各角色调度摘要（agent.description，前端可编辑），
			// 让动作指令对准执行方职责边界。
			{Code: constants.AgentCodePlanner, Name: cfgs.planner.Name, Description: cfgs.planner.Description},
			{Code: constants.AgentCodeExecutor, Name: cfgs.executor.Name, Description: cfgs.executor.Description},
			{Code: constants.AgentCodeEvaluator, Name: cfgs.evaluator.Name, Description: cfgs.evaluator.Description},
			{Code: constants.AgentCodeMonitor, Name: cfgs.monitor.Name, Description: cfgs.monitor.Description},
		}).
		WithContextRatio(d.ContextRatios.Planner).
		WithDistiller(newCompactionDistiller(d.Router, taskID, agentRunID, d.Logger)).
		WithCompactionTimeouts(d.compactionTimeouts()).
		WithToolOutputWindowBytes(d.ToolLimits.ToolOutputWindowBytes).
		WithExtraTools(plannerTools).
		WithNarrator(stream.TapFor(constants.AgentCodePlanner)).
		WithToolWrapper(reg.WrapTool) // 引擎自有的图读工具入共享审计链（plannerTools 上面已包装）

	// 裁定先于规划者构造：规划者报告没有新动作可排时直接交给它。
	ruler := newRunCoordinator(rulingConfig{
		TaskID:        taskID,
		Graph:         d.Graph,
		Logger:        d.Logger,
		MaxActions:    d.MaxActionsPerTask, // 0 表示不限
		CheckInterval: 5 * time.Second,
	})

	// 规划者与监察者互相引用：重规划请求从监察者到规划者，关闭复核从规划者到监察者。规划者
	// 先建，复核经 monitorReviewer 在监察者建好之后接上。
	review := &monitorReviewer{}
	plannerAgent := planner.NewAgent(planner.AgentConfig{
		TaskID:         taskID,
		AgentRunID:     agentRunID,
		Graph:          d.Graph,
		Planner:        engine,
		EventBus:       d.EventBus,
		Logger:         d.Logger.With().Str("component", "planner_agent").Logger(),
		FunctionTools:  cfgs.planner.FunctionTools,
		ActionBudget:   d.MaxActionsPerTask,
		OnIdle:         ruler.Idle,
		Reviewer:       review,
		Activity:       d.RunActivity,
		RecordAdoption: d.RecordAdoption,
	})

	// monitor（模型每次评估现取：从监察者的模型池选成员，见 monitor.evaluate）
	monitorAgent := monitor.New(monitor.Config{
		ContextRatio:          d.ContextRatios.Monitor,
		Distiller:             newCompactionDistiller(d.Router, taskID, agentRunID, d.Logger),
		CompactionTimeouts:    d.compactionTimeouts(),
		ToolOutputWindowBytes: d.ToolLimits.ToolOutputWindowBytes,
		Narrator:              stream.TapFor(constants.AgentCodeMonitor),
		TaskID:                taskID,
		AgentRunID:            agentRunID,
		FunctionTools:         cfgs.monitor.FunctionTools,
		Charter:               cfgs.monitor.Charter,
		Scenario:              d.Scenario,
		Constraints:           d.Constraints,
		Announcement:          d.Announcement,
		MaxIterations:         cfgs.monitor.MaxIterations,
		Graph:                 d.Graph,
		Replanner:             plannerAgent, // 重规划请求直达规划者
		Router:                d.Router,
		Interval:              d.MonitorInterval,
		WrapTool:              reg.WrapTool, // 监察工具入共享审计链（遥测/时间线）
		Logger:                d.Logger.With().Str("component", "monitor_agent").Logger(),
		// 群内发言按监察者的工具名单放行（见 monitor.New）；监察者不处置任务的执行，不装求答
		GroupTools: d.groupTools(cfgs, taskID, conversationID, constants.AgentCodeMonitor, cfgs.monitor.FunctionTools, speech),
	})

	review.monitor = monitorAgent

	return &agentStack{
		stream:         stream,
		coordinator:    ruler,
		executorAgent:  executorAgent,
		evaluatorAgent: evaluatorAgent,
		plannerAgent:   plannerAgent,
		monitorAgent:   monitorAgent,
	}, nil
}

func (d *Deps) reproRegistry() *repro.Registry {
	if d.Repro != nil {
		return d.Repro
	}
	return repro.NewRegistry()
}

// plannerSafeTools 是规划者可持有的 function 工具上界：读图面、查知识库、检索与读取公开资料——都不
// 作用到任务目标（web_fetch 不取目标主机）。对目标发请求、跑命令、读写凭证与流量这类执行面的工具不在
// 其中：规划者决定做什么，执行者去做。读调用记录（invocation_read）也不在其中：它只读得到读的一方自己
// 也能用的工具的调用，规划者能读的只剩公开资料的取回与检索，而这些直接再查一次（web_fetch 带 query）
// 更省。上界不等于出厂装配，出厂装配哪些见规划者的配置。
// 新增规划安全工具必须在此显式登记——这是角色边界的代码化。
var plannerSafeTools = []string{"progress_evaluate", "graph_read", "corpus_search", "web_search", "web_fetch", "code_search"}

// intersectPlannerSafeTools 把声明白名单约束到规划安全工具集内（求交，判定同 allowlist.Allows）：
// 「全部」= 安全集全部，执行面工具无论怎么配都进不来。图读工具（graph_read /
// progress_evaluate）由 planner.Plan 按原白名单自注册，不在求交影响面内。
func intersectPlannerSafeTools(whitelist []string) []string {
	out := make([]string, 0, len(plannerSafeTools))
	for _, n := range plannerSafeTools {
		if allowlist.Allows(whitelist, n) {
			out = append(out, n)
		}
	}
	return out
}

// filterManifest 按 cli_tools 白名单过滤工具清单（未注入清单或名单为空 → 空集并告警）。
func (d *Deps) filterManifest(cliTools []string) *manifest.ToolManifest {
	if d.ToolsManifest == nil || len(cliTools) == 0 {
		d.Logger.Warn().Msg("未配置 cli_tools，外部工具不可用")
		return &manifest.ToolManifest{Tools: []manifest.Tool{}}
	}
	filtered := d.ToolsManifest.FilterByNames(cliTools)
	d.Logger.Info().
		Int("total_in_yaml", len(d.ToolsManifest.Tools)).
		Int("whitelisted", len(cliTools)).
		Int("filtered_result", len(filtered.Tools)).
		Strs("tool_names", filtered.Names()).
		Msg("CLI 工具已过滤（白名单机制）")
	return filtered
}

// buildExecutorAgent 组装 Engine（ReAct）→ Executor Agent。
func (d *Deps) buildExecutorAgent(
	ctx context.Context,
	taskID, agentRunID string,
	cfg agent.Agent,
	filteredManifest *manifest.ToolManifest,
	skillsView skill.Reader,
	execRegistry *executor.Registry,
	reproReg *repro.Registry,
	narrator reasoning.Tap,
	activity *executor.ActivityTracker,
	onApproval func(context.Context, approval.Request),
) *executor.Agent {
	engine := executor.NewEngine(executor.EngineConfig{
		Router:                d.Router,
		Graph:                 d.Graph,    // observation 落图与持有核对依赖；nil 会在产出观察时空指针崩溃
		AgentRunID:            agentRunID, // 模型调用归属本轮 run
		Registry:              execRegistry,
		FunctionTools:         cfg.FunctionTools,                                                  // function_tools 白名单（nil=拒绝，["*"]=全量）
		ToolsManifest:         filteredManifest,                                                   // CLI 工具清单（白名单过滤后）
		Skills:                skillCards(ctx, skillsView, d.Logger, constants.AgentCodeExecutor), // Tier 1 skill 索引（正文按需 skill_read）
		Charter:               cfg.Charter,                                                        // 角色章程（生效值）
		Scenario:              d.Scenario,                                                         // 任务场景块（拼在系统提示词末尾）
		MaxIterations:         cfg.MaxIterations,                                                  // ReAct 迭代上限（0=不设限）
		ContextRatio:          d.ContextRatios.Executor,                                           // 上下文历史预算占比（系统配置 compaction 组）
		Distiller:             newCompactionDistiller(d.Router, taskID, agentRunID, d.Logger),
		CompactionTimeouts:    d.compactionTimeouts(),
		ToolOutputWindowBytes: d.ToolLimits.ToolOutputWindowBytes, // 单条工具结果进上下文的窗口（运行时收口）
		Narrator:              narrator,                           // 讲述者（nil = 不讲述）
		Activity:              activity,                           // 每完成一步推理记一次进展
		Repro:                 reproReg,
		Constraints:           d.Constraints,
		Announcement:          d.Announcement,
		ApprovalRules:         d.ApprovalRules,
		OnApproval:            onApproval,
		PriorCalls:            d.priorCallCounter(), // 被打断后重做的动作：输入里写明此前留下的调用
		Logger:                d.Logger,
	})

	return executor.NewAgent(executor.AgentConfig{
		TaskID:      taskID,
		AgentRunID:  agentRunID, // 动作认领归属本 run
		Graph:       d.Graph,
		Executor:    engine,
		EventBus:    d.EventBus,
		Logger:      d.Logger.With().Str("component", "executor_agent").Logger(),
		MaxParallel: d.ActionParallelism, // open 动作并发执行
		// 动作预算在派发处封顶；运行协调器按同一预算等在途工作落定后收尾（MaxActions）
		ActionBudget: d.MaxActionsPerTask,
		Activity:     activity,
		StallTimeout: executor.StallTimeout(d.StepLLMTimeout,
			time.Duration(d.ToolLimits.StepToolTimeoutSeconds)*time.Second),
	})
}

// approvalGate 构造本任务的审批门：规则取适用于本任务的，人的决定取本任务的审批。执行者、评估者与
// 规划者的调用（工具链上）与评估者复现之前的机器预跑都经它。
func (d *Deps) approvalGate(taskID string) approval.Gate {
	gate := approval.Gate{Rules: d.ApprovalRules}
	if d.Graph != nil {
		gate.Approvals = func(ctx context.Context) ([]approval.Request, error) { return d.Graph.TaskApprovals(ctx, taskID) }
	}
	return gate
}

// buildEvaluatorAgent 组装评估者（ReAct judge）→ 复现晋升门 → Evaluator Agent。gate 在复现之前对
// 机器预跑要发的请求过审批的门；onApproval 在把假设转给人批准之后通知人；narrator 是评估者的讲述者。
func (d *Deps) buildEvaluatorAgent(
	ctx context.Context,
	taskID, conversationID, agentRunID string,
	cfgs agentConfigs,
	skillsView skill.Reader,
	reg *registry.ToolRegistry,
	reproReg *repro.Registry,
	speech *discussion.Budget,
	narrator reasoning.Tap,
	onApproval func(context.Context, approval.Request),
	gate approval.Gate,
) *evaluator.Agent {
	cfg := cfgs.evaluator
	var evaluatorCLImanifest *manifest.ToolManifest
	if d.ToolsManifest != nil && len(cfg.CliTools) > 0 {
		evaluatorCLImanifest = d.ToolsManifest.FilterByNames(cfg.CliTools)
	}
	// 判定工具走共享拦截器链（遥测/时间线）——评估者对目标的动作与 executor 同一执行面。
	var extraTools []registry.Tool
	if d.BuildTools != nil {
		extraTools = d.BuildTools(skillsView, cfg.FunctionTools)
		for i := range extraTools {
			extraTools[i] = reg.WrapTool(extraTools[i])
		}
	}
	// 群内工具由判定自己按工具名单放行、包进审计链
	extraTools = append(extraTools, d.groupTools(cfgs, taskID, conversationID, constants.AgentCodeEvaluator, cfg.FunctionTools, speech)...)
	judge := evaluator.NewRouterJudge(d.Router, d.Logger).
		WithFunctionTools(cfg.FunctionTools).
		WithCLIManifest(evaluatorCLImanifest).
		WithSkills(skillCards(ctx, skillsView, d.Logger, constants.AgentCodeEvaluator)).
		WithCharter(cfg.Charter).
		WithScenario(d.Scenario).
		WithConstraints(d.Constraints).
		WithAnnouncement(d.Announcement).
		WithApprovalRules(d.ApprovalRules).
		WithApprovals(gate.Approvals).
		WithMaxIterations(cfg.MaxIterations).
		WithContextRatio(d.ContextRatios.Evaluator).
		WithDistiller(newCompactionDistiller(d.Router, taskID, agentRunID, d.Logger)).
		WithCompactionTimeouts(d.compactionTimeouts()).
		WithToolOutputWindowBytes(d.ToolLimits.ToolOutputWindowBytes).
		WithNarrator(narrator).
		WithRepro(reproReg).
		WithToolWrapper(reg.WrapTool). // judge 自有的 repro_replay 同入审计链
		WithExtraTools(extraTools)

	promoter := evaluator.New(d.Graph, d.ClaimSink).
		WithJudge(judge).
		WithLogger(d.Logger)
	for kind, replayer := range d.Replayers {
		promoter = promoter.WithReplayer(kind, replayer)
	}

	return evaluator.NewAgent(evaluator.AgentConfig{
		TaskID:        taskID,
		AgentRunID:    agentRunID,
		Gate:          promoter,
		EventBus:      d.EventBus,
		Graph:         d.Graph,
		Logger:        d.Logger.With().Str("component", "evaluator_agent").Logger(),
		MaxConcurrent: d.VerificationParallelism,
		PollInterval:  5 * time.Second, // 每 5 秒轮询一次待验证假设
		Approvals:     gate,
		OnApproval:    onApproval,
		Narrator:      narrator,
	})
}

// skillView 按 agent.skills 声明从全集建白名单视图（渐进式加载两层共用）。
func skillView(src skill.Reader, declared []string) skill.Reader {
	if src == nil || len(declared) == 0 {
		return nil
	}
	return skill.Allow(src, declared)
}

// skillCards 取视图的 Tier 1 索引（frontmatter 列表），供 engine/judge 渲染进 system prompt。
func skillCards(ctx context.Context, r skill.Reader, logger zerolog.Logger, agentCode string) []*skill.Card {
	if r == nil {
		return nil
	}
	cards, err := r.Metas(ctx)
	if err != nil {
		logger.Warn().Err(err).Str("agent", agentCode).
			Msg("skill 索引读取失败，本任务技能目录为空（skill_read 单条读可能仍可用）")
		return nil
	}
	return cards
}

// compactionTimeouts 是各角色压缩链的时间预算，由本 run 的单步 LLM 上限推导：上限热改之后，
// 新开始的 run 按新值算。
func (d *Deps) compactionTimeouts() runtime.CompactionTimeouts {
	return runtime.CompactionTimeoutsFor(d.StepLLMTimeout)
}

// monitorReviewer 把规划者的关闭交给监察者复核（两者互相引用，见 assembleStack）。复核在规划者
// 的那一轮里同步发生，ctx 带的是规划者的身份：换成监察者的，复核里的工具调用才在审计与时间线上
// 记在监察者名下。
type monitorReviewer struct{ monitor planner.ClosingReviewer }

func (r *monitorReviewer) ReviewClosings(ctx context.Context, review planner.ClosingReview) (map[string]string, error) {
	return r.monitor.ReviewClosings(WithAgent(ctx, constants.AgentCodeMonitor), review)
}
