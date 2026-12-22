// Package monitor 实现独立的监察 Agent
//
// 使用 ReActRuntime 进行 LLM 评估
package monitor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/graphtools"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/monitor/metrics"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
)

// Agent 是独立的监察 Agent。
type Agent struct {
	narrator     reasoning.Tap // 讲述者（nil = 不讲述）
	taskID       string
	agentRunID   string // 本轮认知循环的 agent_run.id（模型调用归属）
	graph        *explorationgraph.Store
	router       *llm.Router  // 每次评估现取 provider——配置/密钥变更经 30s TTL 对本任务生效
	role         llm.CallRole // 本角色的模型池键（固定为 monitor）
	reactRuntime runtime.ReActRuntime
	interval     time.Duration
	logger       zerolog.Logger

	charter     string            // 角色章程（生效值；空=ReAct.Run 报错）
	scenario    string            // 任务场景块（scenario.Render；空 = 无场景）
	constraints constraint.Source // 约束块（每次评估现取）
	// announcement 是群公告的来源（每次评估现取；nil = 没有工作群）：拼在约束块之后。
	announcement agentbase.AnnouncementSource
	maxIt        int // ReAct 迭代上限（0=不设限）
	// contextRatio 是上下文历史预算占 provider.context_window 的比例（0=压缩器内置兜底）。
	contextRatio          float64
	distiller             runtime.Distiller          // 上下文压缩纪要蒸馏器（nil=压缩降级纯截断）
	compactionTimeouts    runtime.CompactionTimeouts // 压缩链的时间预算（由单步 LLM 上限推导）
	toolOutputWindowBytes int                        // 单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）

	// 时间序列指标收集器
	metricsCollector *metrics.Collector

	// readers 是只读的看图工具（态势快照 task_survey、按需读节点 graph_read；已包进共享拦截链）：
	// 常规监察与收尾复核共用，复核另起的运行时只注册它们——复核不发监察决策。不在白名单里的不在。
	readers []registry.Tool

	// 复核请求（经 RequestReview / RequestReviewOr 发出）：reviewCh 容量 1，未消费前的多次请求合并
	// 为一次，理由逐条保留（去重），每个请求自带的退路按先后排着。
	reviewCh        chan struct{}
	reviewMu        sync.Mutex
	reviewReasons   []string
	reviewOtherwise []func()
	reviewStopped   bool // Run 已退出：之后的请求不再排队，直接走退路
}

// RequestReview 请求一次提前评估（如任务目标被调整：在途动作要按新目标复核）。不等定时
// 周期；图上没有在途动作时不评估。未消费前的多次请求合并为一次，理由逐条保留。
func (a *Agent) RequestReview(reason string) { a.requestReview(reason, nil) }

// RequestReviewOr 同 RequestReview，另给出这次请求没能复核时的退路：轮到它时图上没有在途动作，或
// 这一轮运行在它之前就结束了，就调用 otherwise。群主在群里请它复核时要有交代——落了回执就不能
// 没有下文，退路是改以回应轮答复那条消息（见 coordinator/wakes.go）。
func (a *Agent) RequestReviewOr(reason string, otherwise func()) { a.requestReview(reason, otherwise) }

func (a *Agent) requestReview(reason string, otherwise func()) {
	a.reviewMu.Lock()
	if a.reviewStopped {
		a.reviewMu.Unlock()
		callOtherwise(otherwise)
		return
	}
	if !slices.Contains(a.reviewReasons, reason) {
		a.reviewReasons = append(a.reviewReasons, reason)
	}
	if otherwise != nil {
		a.reviewOtherwise = append(a.reviewOtherwise, otherwise)
	}
	a.reviewMu.Unlock()
	select {
	case a.reviewCh <- struct{}{}:
	default:
	}
}

// reviewRequests 是取走的待处理复核请求：理由与各请求的退路。
type reviewRequests struct {
	reasons   []string
	otherwise []func()
}

// takeReviewRequests 取走全部待处理的复核请求。
func (a *Agent) takeReviewRequests() reviewRequests {
	a.reviewMu.Lock()
	defer a.reviewMu.Unlock()
	pending := reviewRequests{reasons: a.reviewReasons, otherwise: a.reviewOtherwise}
	a.reviewReasons, a.reviewOtherwise = nil, nil
	return pending
}

// handOff 交还没能复核的请求：逐个走它们的退路。
func (a *Agent) handOff(pending reviewRequests) {
	for _, otherwise := range pending.otherwise {
		otherwise()
	}
}

func callOtherwise(otherwise func()) {
	if otherwise != nil {
		otherwise()
	}
}

// flushReviews 在 Run 退出时交还没轮到的复核请求，并让之后再来的请求直接走退路：这个实例属于
// 已经结束的一轮运行，不会再评估。
func (a *Agent) flushReviews() {
	a.reviewMu.Lock()
	a.reviewStopped = true
	pending := reviewRequests{reasons: a.reviewReasons, otherwise: a.reviewOtherwise}
	a.reviewReasons, a.reviewOtherwise = nil, nil
	a.reviewMu.Unlock()
	a.handOff(pending)
}

// Config 是 Monitor Agent 的配置。
type Config struct {
	TaskID     string
	AgentRunID string // 本轮认知循环的 agent_run.id（模型调用归属）
	Graph      *explorationgraph.Store
	Replanner  Replanner     // 重规划请求直达规划者
	Router     *llm.Router   // provider 每次评估经 Router.For 现取（与 planner/executor/evaluator 同口径）
	Interval   time.Duration // 评估间隔（runner.monitor_interval_seconds，配置校验保证为正；出厂值只在 config.yaml）
	Logger     zerolog.Logger

	FunctionTools []string // function_tools 白名单（agent 配置；nil=拒绝，[]=空集，["*"]=全量）

	// ContextRatio 是上下文历史预算占 provider.context_window 的比例（系统配置
	// compaction 组，任务开始时快照；0=压缩器内置兜底预算）。
	ContextRatio float64

	// Distiller 是上下文压缩纪要蒸馏器（nil=压缩降级纯截断）。
	Distiller runtime.Distiller
	// CompactionTimeouts 是压缩链的时间预算（runtime.CompactionTimeoutsFor 由单步 LLM 上限推导）。
	CompactionTimeouts runtime.CompactionTimeouts

	// ToolOutputWindowBytes 是单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）。
	ToolOutputWindowBytes int

	// WrapTool 把监察工具包进共享拦截链（遥测/时间线）——系统里
	// 破坏性最大的决策（否决动作）不应是审计盲区（实测 tool_invocation 0 行）。
	// nil=不包装（独立部署/测试）。
	WrapTool func(registry.Tool) registry.Tool

	// GroupTools 是监察者的群内工具（在工作群里公开发言），认知循环按它的工具名单装配；监
	// 察者只读图面、不处置任务的执行，里面没有求答。
	GroupTools []registry.Tool

	Charter       string                       // 角色章程（出厂值叠加用户自定义后的生效值）
	Scenario      string                       // 任务场景块（scenario.Render；空 = 无场景），拼在系统提示词末尾
	Constraints   constraint.Source            // 约束块（每次评估现取，拼在场景块之后；否决违反约束的动作时据此核对引用）
	Announcement  agentbase.AnnouncementSource // 群公告（每次评估现取，拼在约束块之后；nil = 没有工作群）
	MaxIterations int                          // ReAct 迭代上限（agent.max_iterations；0=不设限）
	Narrator      reasoning.Tap                // 讲述者（认知循环注入；nil = 不讲述）
}

// New 创建 Monitor Agent 实例。
func New(cfg Config) *Agent {
	interval := cfg.Interval

	// 创建 ReAct 运行时
	reactRuntime := runtime.NewReActRuntime()

	// 创建指标收集器
	metricsCollector := metrics.NewCollector(cfg.Graph, cfg.TaskID)

	// 注册监察工具（function_tools 白名单过滤；nil=拒绝，[]=空集，["*"]=全量）
	wrap := func(tool registry.Tool) registry.Tool {
		if cfg.WrapTool != nil {
			return cfg.WrapTool(tool)
		}
		return tool
	}
	// 态势快照只给紧凑的摘要；关闭的理由、否决的依据常引用具体的事实，要核对就按需读节点。
	var readers []registry.Tool
	if allowlist.Allows(cfg.FunctionTools, "task_survey") {
		readers = append(readers, wrap(NewTaskSurveyTool(cfg.Graph, cfg.TaskID, metricsCollector)))
	}
	if allowlist.Allows(cfg.FunctionTools, "graph_read") {
		readers = append(readers, wrap(graphtools.NewGraphReadTool(cfg.Graph)))
	}
	registryTools := slices.Clone(readers)
	if allowlist.Allows(cfg.FunctionTools, "decision_publish") {
		registryTools = append(registryTools, wrap(NewDecisionPublishTool(cfg.Graph, cfg.Replanner, cfg.TaskID, cfg.Constraints)))
	}
	for _, tool := range cfg.GroupTools {
		registryTools = append(registryTools, wrap(tool))
	}
	for _, tool := range registryTools {
		if err := reactRuntime.RegisterTool(tool); err != nil {
			cfg.Logger.Warn().Err(err).Str("tool", tool.Name()).Msg("注册工具失败")
		}
	}

	return &Agent{
		taskID:                cfg.TaskID,
		agentRunID:            cfg.AgentRunID,
		graph:                 cfg.Graph,
		router:                cfg.Router,
		role:                  llm.CallMonitor,
		reactRuntime:          reactRuntime,
		interval:              interval,
		logger:                cfg.Logger,
		charter:               cfg.Charter,
		scenario:              cfg.Scenario,
		constraints:           cfg.Constraints,
		announcement:          cfg.Announcement,
		maxIt:                 cfg.MaxIterations,
		contextRatio:          cfg.ContextRatio,
		distiller:             cfg.Distiller,
		compactionTimeouts:    cfg.CompactionTimeouts,
		toolOutputWindowBytes: cfg.ToolOutputWindowBytes,
		metricsCollector:      metricsCollector,
		readers:               readers,
		narrator:              cfg.Narrator,
		reviewCh:              make(chan struct{}, 1),
	}
}

// hasSupervisableWork 判断图上是否有可监察对象（在途动作，见 explorationgraph.ActionsInFlight）。
// 判定失败保守返回 true（宁可空评一次，不可漏评真实在途）。
func (a *Agent) hasSupervisableWork(ctx context.Context) bool {
	inFlight, err := a.graph.ActionsInFlight(ctx, a.taskID)
	if err != nil {
		a.logger.Warn().Err(err).Msg("读取动作状态失败，保守视为有在途工作")
		return true
	}
	return inFlight
}

// Run 周期评估主循环（ctx 取消即停止）。
func (a *Agent) Run(ctx context.Context) error {
	// 模型调用维度：监察调用归 task/本轮 run、角色 monitor。
	ctx = llm.WithCallMeta(ctx, llm.CallMeta{TaskID: a.taskID, AgentRunID: a.agentRunID, Role: constants.AgentCodeMonitor})
	a.reviewMu.Lock()
	a.reviewStopped = false // 同一个实例再跑一轮时，复核请求重新排队
	a.reviewMu.Unlock()

	a.logger.Info().Dur("interval", a.interval).Msg("monitor agent starting")

	ticker := time.NewTicker(a.interval)
	defer ticker.Stop()

	// 启动即评估仅在有在途工作时成立：空图上的首评只会得出「无可监察」
	// 的确定结论——烧一轮 LLM（含强制总结共 3 次调用）监察不存在的工作。
	// 图上无 open/running 动作时跳过首评，等定时器（届时若任务真实必有在途）。
	if a.hasSupervisableWork(ctx) {
		if err := a.evaluationFailure(a.evaluate(ctx, nil), "首次评估"); err != nil {
			a.flushReviews()
			return err
		}
	} else {
		a.logger.Info().Msg("启动时图上无在途动作，跳过首评（无可监察对象）")
	}

	for {
		select {
		case <-ctx.Done():
			a.flushReviews()
			a.logger.Info().Msg("monitor agent stopped")
			return ctx.Err()

		case <-ticker.C:
			// 同一守卫作用于周期评估：静止图（全终态、无在途）无监察对象，
			// 规划器自会对静态图反应——monitor 的价值在动作执行中的纠偏。
			if !a.hasSupervisableWork(ctx) {
				a.logger.Debug().Msg("周期评估跳过：图上无在途动作")
				continue
			}
			if err := a.evaluationFailure(a.evaluate(ctx, nil), "周期评估"); err != nil {
				a.flushReviews()
				return err
			}

		case <-a.reviewCh:
			pending := a.takeReviewRequests()
			switch {
			case ctx.Err() != nil:
				// 与结束信号同时就绪时选到了这一支：运行已经在收尾，复核做不了
				a.handOff(pending)
				continue
			case !a.hasSupervisableWork(ctx):
				// 请求到的时候有在途动作、轮到它时已经落定：静止的图上没有可监察的对象
				a.logger.Info().Strs("reasons", pending.reasons).Msg("复核跳过：图上无在途动作")
				a.handOff(pending)
				continue
			}
			a.logger.Info().Strs("reasons", pending.reasons).Msg("收到复核请求，提前评估")
			if err := a.evaluate(ctx, pending.reasons); err != nil {
				if fatal := a.evaluationFailure(err, "复核"); fatal != nil {
					a.flushReviews()
					return fatal
				}
				// 这一轮复核没有出结论（瞬时故障，或运行在收尾时取消了它）：请求方要有交代
				a.handOff(pending)
			}
		}
	}
}

// evaluationFailure 处置一次评估失败：模型配置错误原样返回（致命，Run 退出）；
// 其余失败记录后继续——监察是辅助面，单次评估失败不应拖垮任务。
func (a *Agent) evaluationFailure(err error, phase string) error {
	if err == nil {
		return nil
	}
	if llm.IsConfigError(err) {
		a.logger.Error().Err(err).Str("phase", phase).Msg("模型配置错误，监察无法继续")
		return err
	}
	// 本轮运行收尾（收敛、停驻、停止）时在途的评估被取消，不是失败
	logx.ErrorUnlessCanceled(a.logger, err).Err(err).Str("phase", phase).Msg("评估失败（继续运行）")
	return nil
}

// evaluate 执行一次全局评估（使用 ReActRuntime）。reviewReasons 非空时本轮是复核请求
// 触发的提前评估，理由进评估目标。
func (a *Agent) evaluate(ctx context.Context, reviewReasons []string) error {
	a.logger.Info().Msg("starting global evaluation with ReActRuntime")

	// 构建评估目标
	objective := a.buildEvaluationObjective(reviewReasons)

	// 构建系统提示
	systemPrompt, err := a.buildSystemPrompt(ctx, "")
	if err != nil {
		return err
	}

	// provider 每次评估现取：从监察者的模型池选成员，配置/密钥变更经 30s TTL 对运行中任务生效
	// （与 planner/executor/evaluator 同口径）。
	provider, err := a.router.For(ctx, a.role)
	if err != nil {
		return fmt.Errorf("monitor: 获取 provider: %w", err)
	}

	// 配置 ReAct 运行：本角色的调优参数只从底座的表里取
	tuning := agentbase.TuningOf(constants.AgentCodeMonitor)
	config := &runtime.ReActConfig{
		Objective:                  objective,
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              a.maxIt, // 迭代上限 = agent.max_iterations（配置即事实；0=不设限）
		MaxConsecutiveToolFailures: tuning.MaxToolFailures,
		Temperature:                tuning.Temperature,
		MessageModifierChain:       runtime.NewCompactionChain(agentbase.ContextBudget(provider, a.contextRatio, a.logger), constants.AgentCodeMonitor, a.distiller, a.compactionTimeouts),
		ToolOutputWindowBytes:      a.toolOutputWindowBytes,
		MiddlewareChain:            tuning.LoopDetection(),

		OnIteration: func(iteration int, status runtime.IterationStatus) {
			a.logger.Info().
				Int("iteration", iteration).
				Str("status", string(status)).
				Msg("[MONITOR] ReAct 迭代")
		},
	}

	// 运行 ReAct 循环（有思考流出口时讲述过程）
	config.Narrator = a.narrator
	// 每轮评估一份所见记录：决策只能基于本轮经 task_survey 看到的态势
	// 本轮的工具过程事件与终稿带同一个轮次标识
	ctx = reasoning.BeginRound(ctx)
	result, err := a.reactRuntime.Run(withSeenSurface(graphtools.WithTaskID(ctx, a.taskID)), config)
	if err != nil {
		return fmt.Errorf("ReAct runtime execution: %w", err)
	}
	if a.narrator != nil {
		a.narrator.Done(ctx, reasoning.RoundOf(result))
	}

	a.logger.Info().
		Str("status", string(result.Status)).
		Int("iterations", result.Iterations).
		Msg("evaluation completed")

	return nil
}

// buildEvaluationObjective 构建本轮评估的输入：只陈述这一轮为什么运行（定时周期或带理由的
// 复核）。职责、干预场景与判断标准只在章程里——这里再写一份会与自定义后的章程互相矛盾。
func (a *Agent) buildEvaluationObjective(reviewReasons []string) string {
	if len(reviewReasons) == 0 {
		return "评估任务的当前态势，需要时发布监察决策。"
	}
	var b strings.Builder
	b.WriteString("本轮是复核（不等定时周期提前评估），理由：")
	for _, r := range reviewReasons {
		b.WriteString("\n- " + r)
	}
	b.WriteString("\n\n按理由复核在途动作，需要时发布监察决策。")
	return b.String()
}

// buildSystemPrompt 组装监察者的系统提示词（统一顺序与字节预算见 agentbase.SystemPrompt）：章程 +
// 输出契约（contract 为空即没有）+ 场景 + 约束（现取）。定时巡查没有输出契约：决策经
// decision_publish 工具调用发布，形状由工具 schema 约束，最终文本不被解析；复核收尾时契约是
// monitor/contract。监察者只读图面，不发会作用到外部的调用，不拼审批规则与驳回清单。章程为空时
// 返回空串让 ReAct.Run 报错（自定义层在写入时已拒绝空章程，此处只是兜底）。
func (a *Agent) buildSystemPrompt(ctx context.Context, contract string) (string, error) {
	return agentbase.SystemPrompt{
		Charter:      a.charter,
		Contract:     contract,
		Scenario:     a.scenario,
		Constraints:  a.constraints,
		Announcement: a.announcement,
	}.Build(ctx)
}

// ============================================
// 辅助类型（保留用于工具内部）
// ============================================

// GlobalState 是任务的全局状态快照（紧凑视图：避免原始节点倾倒撑爆工具输出窗口，挤掉
// 排在后面的方向、线索与路线宽度）。
type GlobalState struct {
	Objective      ObjectiveView `json:"objective"`
	ActionsTotal   int           `json:"actions_total"`
	ActionsOmitted int           `json:"actions_omitted,omitempty"`
	Actions        []ActionView  `json:"actions"`
	// Results 是坐实结果（图上 kind=result 节点），只留判断所需的紧凑字段。
	Results []ResultView `json:"results"`

	// Hypotheses 是全部假设（按提交先后）：验证状态与反驳原因供判断方向是否已被证伪、
	// 验证是否接连落空、是否还有待验证的假设。
	Hypotheses []HypothesisView `json:"hypotheses"`

	// OpenLeads 是待深挖的线索（执行者已探通、当前没有动作在跟进），带着挂了多久、几次
	// 跟进而没做完、几次被否决：线索堆积着没人追是规划偏向广度、把到手的深度线索搁置的
	// 信号；追了总做不完则说明线索对一个动作太大。
	OpenLeads []OpenLead `json:"open_leads"`

	// Directions 是全部方向（创建先后）：进行中的带着处境，已关闭的带着类别与理由。方向是
	// 广度这一侧的账——规划者每轮逐条交代；立了方向却不在它下面排动作，是只挂名不投入。
	Directions []DirectionView `json:"directions"`

	// Breadth 是路线的宽度，由图算出：在办的动作分属几条路线、最近结束的动作分属几条路线、
	// 只有一条路线走了多久。在办与最近的动作都压在一条路线上且持续较久，是路线收窄。
	Breadth BreadthView `json:"breadth"`

	// RunningActions 是在途动作的指令，只供判断重复与偏离（卡死由执行者看门狗处理）。
	RunningActions []RunningActionView `json:"running_actions"`

	// Metrics 是时间窗口的速率快照（每小时动作数、结果数等），只作背景信号。
	Metrics metrics.Snapshot `json:"metrics"`
}

// ActionView 是动作的紧凑监察视图。
type ActionView struct {
	ID          string                      `json:"id"`
	State       explorationgraph.State      `json:"state"`
	SourceType  explorationgraph.SourceType `json:"source_type,omitempty"`
	DirectionID string                      `json:"direction_id,omitempty"`
	Urgent      bool                        `json:"urgent,omitempty"`
	Instruction string                      `json:"instruction"`
	StateReason string                      `json:"state_reason,omitempty"`
	CreatedAt   time.Time                   `json:"created_at"`
}

// ResultView 是坐实结果的紧凑监察视图。
type ResultView struct {
	ID        string                    `json:"id"`
	Priority  explorationgraph.Priority `json:"priority,omitempty"`
	Statement string                    `json:"statement"`
	CreatedAt time.Time                 `json:"created_at"`
}

// ObjectiveView 是根目标（任务本身）的监察视图。
type ObjectiveView struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

// HypothesisView 是假设的监察视图。
type HypothesisView struct {
	ID                 string                              `json:"id"`
	Statement          string                              `json:"statement"`
	VerificationStatus explorationgraph.VerificationStatus `json:"verification_status"` // pending / verifying / awaiting_approval / confirmed / refuted / inconclusive
	RefuteReason       string                              `json:"refute_reason,omitempty"`
	InconclusiveReason string                              `json:"inconclusive_reason,omitempty"`
	CreatedAt          time.Time                           `json:"created_at"`
}

// OpenLead 是一条待深挖的线索的监察视图。
type OpenLead struct {
	ID        string `json:"id"`
	Statement string `json:"statement"`
	// AgeMinutes 是线索自出现以来挂了多久。
	AgeMinutes float64 `json:"age_minutes"`
	// Truncated 是跟进而没做完（迭代预算耗尽）的次数，TruncationStreak 是其中连续的次数。
	Truncated        int `json:"truncated"`
	TruncationStreak int `json:"truncation_streak"`
	// Faults 是跟进它的动作执行出错的次数（与线索的好坏无关）。
	Faults int `json:"faults"`
	// Progressed 是跟进过、推进了但没到结论的次数。
	Progressed int `json:"progressed"`
	// Vetoes 是跟进它的动作被否决（只否决这一步）的次数，LastVetoReason 是最近一次的理由。
	Vetoes         int    `json:"vetoes"`
	LastVetoReason string `json:"last_veto_reason,omitempty"`
}

// RunningActionView 是 running 动作的监察视图。
type RunningActionView struct {
	ID          string `json:"id"`
	Instruction string `json:"instruction"`
}

// DirectionView 是一个方向的监察视图。
type DirectionView struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	// Open 为假表示方向已关闭，ClosureKind / ClosureReason 是类别与理由。
	Open          bool   `json:"open"`
	ClosureKind   string `json:"closure_kind,omitempty"`
	ClosureReason string `json:"closure_reason,omitempty"`

	// 以下是进行中的方向的处境（由图推导）。
	AgeMinutes float64 `json:"age_minutes,omitempty"`
	// Actions 是名下动作数，InFlight 是其中在办的；OpenLeads 是名下待深挖的线索数，Results
	// 是名下坐实的结果数。
	Actions   int `json:"actions"`
	InFlight  int `json:"in_flight"`
	OpenLeads int `json:"open_leads"`
	Results   int `json:"results"`
	// LastProgressAgoMinutes 是名下最近一个动作结束距今多久（还没有动作结束时为零值）。
	LastProgressAgoMinutes float64 `json:"last_progress_ago_minutes,omitempty"`
}

// BreadthView 是路线的宽度（见 explorationgraph.Breadth）。
type BreadthView struct {
	Lines             int     `json:"lines"`               // 在办动作分属几条路线
	RecentLines       int     `json:"recent_lines"`        // 最近 10 个已结束的动作分属几条路线
	SingleLineMinutes float64 `json:"single_line_minutes"` // 已结束的动作都落在最新一条路线上，这样的局面持续了多久
}

// Decision 是监察决策。
type Decision struct {
	Type        string   `json:"type"`                 // DecisionRejectAction | DecisionRequestReplan
	Problem     string   `json:"problem"`              // 针对的功能障碍（Problem*）
	EvidenceIDs []string `json:"evidence_ids"`         // 支撑判断的节点
	ActionID    string   `json:"action_id,omitempty"`  // 否决时必填
	Constraint  string   `json:"constraint,omitempty"` // 违反约束时必填：被违反的约束编号（C 编号或「批次约束」）
	Reason      string   `json:"reason"`               // 决策理由
}
