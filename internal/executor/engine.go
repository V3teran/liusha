// Package executor 提供基于 LLM 的 Action 执行引擎
package executor

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/V3teran/liusha/internal/constants"
	executorcontract "github.com/V3teran/liusha/internal/executor/contract"
	"github.com/V3teran/liusha/internal/repro"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/scenario"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// Engine 是基于 LLM + ReAct 的执行引擎
type Engine struct {
	router                *llm.Router
	graph                 *explorationgraph.Store                 // 探索图存储
	registry              *Registry                               // 使用 executor 包的 Registry
	functionTools         []string                                // function_tools 白名单（nil=拒绝，["*"]=全量）
	toolsManifest         ToolsManifest                           // 过滤后的 CLI 工具清单
	skills                []*skill.Card                           // Tier 1 skill 索引（agent.skills 声明，正文按需 skill_read)
	charter               string                                  // 角色章程（生效值：出厂叠加用户自定义）
	scenario              string                                  // 任务场景块（scenario.Render；空 = 无场景）
	complexity            llm.Complexity                          // LLM 档位（agent 生效配置的 complexity；唯一来源）
	maxIt                 int                                     // ReAct 迭代上限（agent.max_iterations；0=不设限）
	contextRatio          float64                                 // 上下文历史预算占 provider.context_window 的比例（0=压缩器内置兜底）
	distiller             runtime.Distiller                       // 上下文压缩纪要蒸馏器（nil=压缩降级纯截断）
	compactionTimeouts    runtime.CompactionTimeouts              // 压缩链的时间预算（由单步 LLM 上限推导）
	toolOutputWindowBytes int                                     // 单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）
	agentRunID            string                                  // 本轮认知循环的 agent_run.id（模型调用归属）
	narrator              reasoning.Tap                           // 讲述者（nil = 不讲述）
	activity              *ActivityTracker                        // 动作进展记录（每完成一步推理记一次，供看门狗判停摆）
	repro                 *repro.Registry                         // 复现配方形状（配方落图时按形状归一化）
	constraints           constraint.Source                       // 约束块（每次执行开始时现取；nil = 无约束）
	approvalRules         approval.RuleSource                     // 适用于本任务的审批规则（每次执行开始时现取；nil = 没有）
	onApproval            func(context.Context, approval.Request) // 审批落图后的通知（时间线；nil = 不通知）
	priorCalls            PriorCallCounter                        // 动作名下已记的工具调用（nil = 不查）
	logger                zerolog.Logger
}

// EngineConfig 配置
type EngineConfig struct {
	Router        *llm.Router
	Graph         *explorationgraph.Store
	Registry      *Registry
	FunctionTools []string      // function_tools 白名单（agent 配置；nil=拒绝，[]=空集，["*"]=全量）
	ToolsManifest ToolsManifest // 过滤后的 CLI 工具清单
	Skills        []*skill.Card // agent.skills 声明的 skill 索引（Tier 1；渐进式加载的目录层）
	Charter       string        // 角色章程（出厂值叠加用户自定义后的生效值）
	Scenario      string        // 任务场景块（scenario.Render；空 = 无场景），拼在系统提示词末尾
	Complexity    string        // LLM 档位（agent.complexity，simple|medium|complex；空回退 medium）
	MaxIterations int           // ReAct 迭代上限（agent.max_iterations；0=不设限）
	// ContextRatio 是上下文历史预算占 provider.context_window 的比例（系统配置
	// compaction 组，任务开始时快照；0=压缩器内置兜底预算）。
	ContextRatio float64
	// Distiller 是上下文压缩纪要蒸馏器（nil=压缩降级纯截断）。
	Distiller runtime.Distiller
	// CompactionTimeouts 是压缩链的时间预算（runtime.CompactionTimeoutsFor 由单步 LLM 上限推导）。
	CompactionTimeouts runtime.CompactionTimeouts
	// ToolOutputWindowBytes 是单条工具结果进上下文的窗口字节（0=不设窗口，仅测试）。
	ToolOutputWindowBytes int
	AgentRunID            string // 本轮认知循环的 agent_run.id（模型调用归属；空 = 审计行不挂 run）
	// Narrator 是讲述者（认知循环注入 reasoning.Tap；nil = 不讲述）。
	Narrator reasoning.Tap
	// Activity 是动作进展记录（与执行者 Agent 共用同一个；nil = 不记录）。
	Activity *ActivityTracker
	// Repro 是可用的复现配方形状（nil = 只有内置的 steps 形状）。
	Repro *repro.Registry
	// Constraints 是约束块的来源：每次执行开始时现取，拼在系统提示词末尾（nil = 无约束）。
	Constraints constraint.Source
	// ApprovalRules 是适用于本任务的审批规则的来源（nil = 没有审批规则，也就没有审批）。
	ApprovalRules approval.RuleSource
	// OnApproval 在须人批准的调用挂起了运行、审批落图之后调用（认知循环据此在时间线上放审批卡片）。
	OnApproval func(context.Context, approval.Request)
	// PriorCalls 数一个动作名下已记的工具调用（nil = 不查）：动作被打断后重做时，输入里写明此前
	// 留下了几次调用、记在哪个动作名下。
	PriorCalls PriorCallCounter
	Logger     zerolog.Logger
}

// PriorCallCounter 数一个动作名下已记的工具调用（*toolinvocation.Store 满足）。
type PriorCallCounter interface {
	CountByAction(ctx context.Context, taskID, actionID string) (int, error)
}

// NewEngine 创建执行引擎
func NewEngine(cfg EngineConfig) *Engine {
	return &Engine{
		router:                cfg.Router,
		graph:                 cfg.Graph,
		registry:              cfg.Registry,
		narrator:              cfg.Narrator,
		functionTools:         cfg.FunctionTools,
		toolsManifest:         cfg.ToolsManifest,
		skills:                cfg.Skills,
		charter:               cfg.Charter,
		scenario:              cfg.Scenario,
		complexity:            llm.ParseComplexity(cfg.Complexity),
		maxIt:                 cfg.MaxIterations,
		contextRatio:          cfg.ContextRatio,
		distiller:             cfg.Distiller,
		compactionTimeouts:    cfg.CompactionTimeouts,
		toolOutputWindowBytes: cfg.ToolOutputWindowBytes,
		agentRunID:            cfg.AgentRunID,
		activity:              cfg.Activity,
		repro:                 reproOrSteps(cfg.Repro),
		constraints:           cfg.Constraints,
		approvalRules:         cfg.ApprovalRules,
		onApproval:            cfg.OnApproval,
		priorCalls:            cfg.PriorCalls,
		logger:                cfg.Logger.With().Str("component", "executor_engine").Logger(),
	}
}

func reproOrSteps(r *repro.Registry) *repro.Registry {
	if r == nil {
		return repro.NewRegistry()
	}
	return r
}

// contextBudget 解析历史 token 预算：比例 × 本角色路由 provider 的 context_window。
// 比例未配置/读取失败返回 0——压缩器内置兜底预算接管（配置问题绝不阻断执行）。
func (e *Engine) contextBudget(ctx context.Context) int {
	if e.contextRatio <= 0 {
		return 0
	}
	cw, err := e.router.ContextWindow(ctx, e.complexity)
	if err != nil {
		e.logger.Warn().Err(err).Msg("读取 context_window 失败，压缩预算用内置兜底")
		return 0
	}
	return int(float64(cw) * e.contextRatio)
}

// Execute 执行一个 Action：观察落图（假设写入即待验证），返回产出档。
func (e *Engine) Execute(ctx context.Context, action explorationgraph.Node) (Outcome, error) {
	// 1. 解析 action 内容；任务目标每次从图上读（调整目标后下一个动作即生效）
	actionContent, err := e.parseActionContent(action)
	if err != nil {
		return OutcomeDone, err
	}
	root, _, err := e.graph.RootObjectiveOf(ctx, action.TaskID)
	if err != nil {
		return OutcomeDone, fmt.Errorf("读取任务目标: %w", err)
	}

	// 2. 设置 模型调用上下文
	ctx = llm.WithCallMeta(ctx, llm.CallMeta{
		TaskID:     action.TaskID,
		AgentRunID: e.agentRunID,
		Role:       constants.AgentCodeExecutor,
	})

	// 3. 设置 action 上下文（供工具与遥测拦截器使用）。工具链上的审批门拦下比中规则的调用时
	//    挂起本次运行（见 suspend）
	ctx = registry.WithActionID(ctx, action.ID)
	// 一轮 = 一个动作：本轮的工具过程事件与终稿带同一个轮次标识（执行者并行跑多个动作）
	ctx = reasoning.BeginRound(ctx)

	e.logger.Info().
		Str("action_id", action.ID).
		Msg("开始执行 Action")

	// 4. 准备工具列表
	reactTools := e.prepareReActTools()

	// 5. 收回传导：动作被否决、收口或回收时取消 action 级 context（在途 LLM/工具即刻退出）
	ctx, own, stopOwnershipWatch := watchOwnership(ctx, e.graphReader(), action.ID, e.agentRunID, ownershipPollInterval, e.logger)
	defer stopOwnershipWatch()

	// 6. 审批：本任务适用的规则（拼进系统提示词），以及这个动作上人已决定的审批（见下面的 resume）
	ac, err := e.prepareApproval(ctx, action)
	if err != nil {
		return OutcomeDone, err
	}
	// 人连动作一起否决，而上一次的收尾一轮被打断了（决定已经续跑过）：不再跑，直接以否决结束
	if a := ac.interrupted; a != nil && a.VetoAction {
		return e.finishRejected(ctx, action, *a, nil, nil)
	}
	// 人连动作一起否决的决定：这一轮不装配工具，只为交回已经查明的事实（见 finishRejected）
	vetoed := ac.vetoed()

	// 7. 创建 ReAct Runtime、注册工具、构建配置
	reactRuntime := runtime.NewReActRuntime()
	if vetoed == nil {
		if err := e.registerReActTools(reactRuntime, reactTools, action.ID); err != nil {
			return OutcomeDone, err
		}
	} else {
		reactTools = nil
	}
	reactConfig, err := e.buildReActConfigWithMonitoring(ctx, action, actionContent, root.Goal(), reactTools, own, ac)
	if err != nil {
		return OutcomeDone, err
	}
	// 人已决定了这个动作上的审批：这次运行从断点继续。取走决定与执行被批准的调用都在一切
	// 就绪之后——约束、线索读不到时动作交还待执行，决定还挂在原处
	if ac.decision != nil {
		if err := e.resume(ctx, reactRuntime, action, reactConfig); err != nil {
			return OutcomeDone, err
		}
	}

	// 8. 执行 ReAct 循环（被收回导致的退出如实报告为收回，不报成执行错误）
	result, err := e.executeReActRuntime(ctx, reactRuntime, reactConfig, action.ID, vetoed != nil)
	if own.Lost() {
		return OutcomeDone, e.confirmHeld(context.WithoutCancel(ctx), action.ID)
	}
	// 被人否决的动作：收尾一轮无论怎么收场，都以否决结束
	if vetoed != nil {
		return e.finishRejected(ctx, action, *vetoed, result, err)
	}
	if err != nil {
		return OutcomeDone, err
	}

	// 9. 落图前再核一次持有：轮询间隔内被收回的动作不再写观察
	if err := e.confirmHeld(ctx, action.ID); err != nil {
		return OutcomeDone, err
	}

	// 10. 有调用须人批准、运行被挂起：动作转入待批准，检查点随审批存下，等人决定
	if result.Status == runtime.ReActStatusSuspended {
		if err := e.suspend(ctx, action, result); err != nil {
			return OutcomeDone, err
		}
		return OutcomeSuspended, nil
	}

	// 11. 观察落图，再按终稿定产出档（见 outcomeOf）。
	output, perr := e.processOutput(ctx, action, result)
	if perr != nil {
		return OutcomeDone, perr
	}
	return outcomeOf(result, output), nil
}

// outcomeOf 定一次执行的产出档：执行者自报失败即失败（不论是否耗尽预算）；迭代预算耗尽
// （强制总结路径仍有结构化产出）为耗尽；其余为完成。
func outcomeOf(result *runtime.ReActResult, output *Output) Outcome {
	switch {
	case strings.EqualFold(strings.TrimSpace(output.Status), "failed"):
		return OutcomeFailed
	case result.Status == runtime.ReActStatusMaxIterations:
		return OutcomeExhausted
	default:
		return OutcomeDone
	}
}

// buildSystemPrompt 组装 executor system prompt：
//
//	章程（可自定义）+ 输出契约（executor/contract，与 ParseOutput 同改同测，不可自定义）
//	+ 可用工具 / CLI 目录 / skill 索引（随 agent 配置装配）
//	+ 任务场景块（scenario.Render，任务建立时快照；无场景时没有）
//
// 只放随 agent 配置与任务场景变化的内容，同一任务的所有动作共用一份，利于 provider 侧的前缀
// 缓存（场景随任务变，放在最后）；每个动作的数据（指令、来源、复杂度、任务目标）在 objective
// 里（actionObjective）。
func (e *Engine) buildSystemPrompt(registered []registry.Tool) string {
	charter := strings.TrimSpace(e.charter)
	if charter == "" {
		// 自定义层在写入时已拒绝空章程，此处只是兜底：返回空串让 ReAct.Run 报错。
		e.logger.Error().Msg("executor 章程为空")
		return ""
	}

	var b strings.Builder
	b.WriteString(charter)
	b.WriteString("\n\n")
	b.WriteString(executorcontract.Render(e.repro))
	b.WriteString("\n\n**可用工具**（只能用这些，其余名字不可用）：\n")
	if len(registered) == 0 {
		b.WriteString("（无可用工具）\n")
	}
	for _, t := range registered {
		b.WriteString("- " + t.Name() + ": " + t.ShortDesc() + "\n")
	}

	// CLI 工具只能经 command_run 调用：它不在场就不列目录——人连动作一起否决的收尾一轮不装配工具，
	// 白名单没放行 command_run 的运行也调不了；列了模型只能徒劳调用
	if e.toolsManifest != nil && len(e.toolsManifest.Tools) > 0 && slices.ContainsFunc(registered, func(t registry.Tool) bool { return t.Name() == "command_run" }) {
		b.WriteString("\n")
		b.WriteString(renderCLICatalog(e.toolsManifest.ByCategory(), e.toolsManifest))
	} else {
		e.logger.Warn().Msg("没有可用的 CLI 工具（cli_tools 未配置、为空，或 command_run 不在可用工具里）")
	}

	// Tier 1 skill 索引（渐进式加载：索引常驻 prompt，正文按需 skill_read）。仅在
	// skill_read 实际注册进 ReAct（function_tools 白名单放行）且本 agent 声明了 skills 时
	// 渲染——工具不在场还宣传手册入口，LLM 会徒劳调用。
	for _, t := range registered {
		if t.Name() == "skill_read" {
			if idx := skill.RenderIndex(e.skills); idx != "" {
				b.WriteString("\n" + idx)
			}
			break
		}
	}
	return scenario.Append(b.String(), e.scenario)
}

// renderCLICatalog 把过滤后的 CLI 工具清单按类别渲染进 prompt。
// 使用 manifest.Categories 的顺序和名称，避免硬编码。
func renderCLICatalog(categoryMap map[string][]manifest.Tool, m *manifest.ToolManifest) string {
	var b strings.Builder
	b.WriteString("**沙箱预装工具清单**（通过 command_run 调用）:\n")

	catByCode := m.CategoryByCode()
	seen := make(map[string]bool, len(categoryMap))

	// 按 manifest 定义的顺序渲染
	for _, cat := range m.OrderedCategories() {
		tools, ok := categoryMap[cat.Code]
		if !ok || len(tools) == 0 {
			continue
		}
		seen[cat.Code] = true
		fmt.Fprintf(&b, "\n**%s**:\n", cat.Name)
		for _, tool := range tools {
			fmt.Fprintf(&b, "- %s: %s\n", tool.Name, tool.Description)
		}
	}

	// 兜底：渲染未在 categories 中定义的类别
	remaining := make([]string, 0, len(categoryMap))
	for cat := range categoryMap {
		if !seen[cat] {
			remaining = append(remaining, cat)
		}
	}
	sort.Strings(remaining)
	for _, cat := range remaining {
		tools := categoryMap[cat]
		if len(tools) == 0 {
			continue
		}
		name := cat
		if c, ok := catByCode[cat]; ok {
			name = c.Name
		}
		fmt.Fprintf(&b, "\n**%s**:\n", name)
		for _, tool := range tools {
			fmt.Fprintf(&b, "- %s: %s\n", tool.Name, tool.Description)
		}
	}

	return b.String()
}
