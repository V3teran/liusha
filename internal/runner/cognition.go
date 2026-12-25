package runner

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/httprepro"
	"github.com/V3teran/liusha/internal/planner"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/repro"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/scenario"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/tools"
)

// runCognition 装配本次部署的领域扩展（工具集、http 复现通道、漏洞台账交付管道）并驱动领域中立
// 的认知循环。核心循环（internal/coordinator）不依赖任何渗透测试/Web 领域包，扩展统一在此注入。
func (h *Handler) runCognition(
	ctx context.Context,
	taskLogger zerolog.Logger,
	tk task.Task, agentRunID string, runSeq int64, host, conversationID string,
	sb sandbox.Client, installed sandbox.Inventory,
) (coordinator.Ruling, error) {
	limits := h.runLimits(ctx, taskLogger)
	comp, rt := limits.Compaction, limits.Runtime
	webSearch := h.searcher(ctx, taskLogger, search.TargetWeb)
	codeSearch := h.searcher(ctx, taskLogger, search.TargetCode)
	searchConnected := func(t search.Target) bool {
		if t == search.TargetCode {
			return codeSearch != nil
		}
		return webSearch != nil
	}

	// 发往目标的 HTTP 出口：连接经本任务的沙盒出去，以本 run 的名义（隧道过 run 栅栏）。连接池随
	// run 结束关闭——池里的隧道带着本 run 的身份，不留给别的 run。
	egress := sandbox.Egress(sb, sandbox.Run{AssignmentID: tk.AssignmentID, TaskID: tk.ID, AgentRunID: agentRunID, RunSeq: runSeq})
	defer egress.CloseIdleConnections()

	// 对外可达性是这台沙盒自己的属性（它报告的监听段与回连地址），注入工具契约。段报得不合法按
	// 没有对外监听处理（沙盒仍可用，只是没有外部回连）。
	portStart, portCount, err := sandbox.ParseListenerPorts(installed.Listener.Ports)
	if err != nil {
		taskLogger.Warn().Err(err).Str("listener_ports", installed.Listener.Ports).Msg("沙盒报告的监听段不合法，本轮不提供对外监听")
		portStart, portCount = 0, 0
	}

	// 工具装配的依赖分两层：与沙盒无关的（知识库、公开检索、调用记录、流量记录）在 baseToolDeps，
	// 回应轮（只读、不开沙盒）也用得着；执行面的（凭证、命令、浏览器、发请求）随这一轮的沙盒与出口而来。
	base := h.baseToolDeps(ctx, taskLogger, tk, rt)
	base.AgentRunID, base.Host, base.Creds, base.RunSeq = agentRunID, host, h.Creds, runSeq
	base.ProxyStore, base.AgentStore = h.ProxyStore, h.AgentStore
	base.Sandbox, base.Egress = sb, egress
	base.ListenerPortStart, base.ListenerPortCount, base.CallbackHost = portStart, portCount, installed.Listener.CallbackHost
	buildTools := func(skillsView skill.Reader, names []string) []registry.Tool {
		base.Skills = skillsView
		return tools.BuildTools(base, names)
	}

	claimSink := finding.NewClaimSink(h.Findings, agentRunID).
		WithTaskHostFallback(func(ctx context.Context, taskID string) (string, error) {
			t, err := h.Tasks.GetByID(ctx, taskID)
			if err != nil {
				return "", err
			}
			return t.TargetHost, nil
		})
	if conversationID != "" {
		claimSink = claimSink.WithObserver(func(octx context.Context, f finding.Finding) {
			coordinator.EmitTimelineEvent(octx, h.Conversations, h.EventPublisher, taskLogger, conversationID, map[string]any{
				"kind":       "finding",
				"agent_name": "evaluator",
				"summary":    f.Summary,
				"severity":   f.Severity,
				"host":       f.Host,
				"target":     f.Target,
			})
		})
	}

	return coordinator.Run(ctx, &coordinator.Deps{
		AgentRunID:    agentRunID,
		Scenario:      scenarioBlock(tk),
		Constraints:   h.constraintSource(tk),
		Announcement:  h.announcementSource(conversationID),
		ApprovalRules: h.approvalRuleSource(tk),
		Graph:         h.Graph,
		EventBus:      h.EventBus,
		CfgStore:      h.CfgStore,
		Router:        h.Router,
		Logger:        taskLogger,

		Skills:        h.Skills,
		ToolsManifest: h.ToolsManifest,
		BuildTools:    buildTools,
		FunctionAvailable: func(name string) bool {
			return tools.FunctionAvailability(installed, searchConnected, name) == tools.Available
		},
		CLIAvailable: func(name string) bool { return tools.CLIAvailability(installed, name) == tools.Available },

		Repro: repro.NewRegistry(httprepro.Kind{}),
		Replayers: map[string]evaluator.Replayer{
			httprepro.Name: httprepro.NewReplayer(egress).WithCredentials(h.Creds, host),
		},
		ClaimSink: claimSink,

		ToolCalls: toolCallLog(h.ToolCalls),
		Tasks:     h.Tasks,
		Runs:      h.AgentRuns,

		MaxActionsPerTask:       h.RunnerCfg.MaxActionsPerTask,
		ActionParallelism:       h.RunnerCfg.ActionParallelism,
		VerificationParallelism: h.RunnerCfg.VerificationParallelism,
		MonitorInterval:         time.Duration(h.RunnerCfg.MonitorIntervalSeconds) * time.Second,
		StepLLMTimeout:          time.Duration(rt.StepLLMTimeoutSeconds) * time.Second,

		ContextRatios: coordinator.ContextRatios{
			Planner:   comp.PlannerContextRatio,
			Executor:  comp.ExecutorContextRatio,
			Evaluator: comp.EvaluatorContextRatio,
			Monitor:   comp.MonitorContextRatio,
		},
		ToolLimits: coordinator.ToolLimits{
			StepToolTimeoutSeconds: rt.StepToolTimeoutSeconds,
			ToolOutputWindowBytes:  rt.ToolOutputWindowBytes,
		},
		RunActivity: h.Heartbeats,
		// 规划者在动作上写下用到了哪条知识：记进知识库，动作了结后落定这条知识被采用得做没做成
		RecordAdoption: adoptionRecorder(h.Corpus),

		Conversations:  h.Conversations,
		EventPublisher: h.EventPublisher,

		// 工作群：成员在群里求答时把回应排进队列、最多等多久；接口层改了任务这一轮立刻知道
		Respond: h.RespondQueue,
		AskWait: time.Duration(h.RunnerCfg.AskWaitSeconds) * time.Second,
		Wakes:   h.Wakes,
	}, tk.ID, conversationID)
}

// baseToolDeps 是与沙盒无关的那部分工具装配依赖：任务、知识库、公开检索与网页取回、调用记录、
// 流量记录。命令、浏览器、发请求、读写凭证这些依赖沙盒与出口的工具，由调用方按自己那一轮的沙盒
// 补上（runCognition）；回应轮不开沙盒，只用这一部分里只读的那几个工具。
func (h *Handler) baseToolDeps(ctx context.Context, logger zerolog.Logger, tk task.Task, rt config.RuntimeConfig) tools.Deps {
	return tools.Deps{
		TaskID:                 tk.ID,
		AssignmentID:           tk.AssignmentID,
		Logger:                 logger,
		Tasks:                  h.Tasks,
		Corpus:                 h.Corpus,
		CorpusScope:            corpusScope(tk),
		WebSearch:              h.searcher(ctx, logger, search.TargetWeb),
		CodeSearch:             h.searcher(ctx, logger, search.TargetCode),
		WebFetch:               h.WebFetch,
		Invocations:            invocationReader(h.ToolCalls),
		Graph:                  graphReader(h.Graph),
		StepToolTimeoutSeconds: rt.StepToolTimeoutSeconds,
		OutputWindowBytes:      rt.ToolOutputWindowBytes,
	}
}

// searcher 按「工具」页当下的接入配置装配本轮检索 t 的检索链。没有启用的服务（或读配置失败）时
// 返回 nil：对应的工具本轮不注册，任务照常进行。
func (h *Handler) searcher(ctx context.Context, logger zerolog.Logger, t search.Target) tools.Searcher {
	if h.Search == nil {
		return nil
	}
	chain, err := h.Search.Chain(ctx, t)
	if err != nil {
		logger.Warn().Err(err).Str("target", string(t)).Msg("读取搜索服务的接入配置出错，出错的服务本轮不可用")
	}
	if chain == nil {
		return nil
	}
	return chain
}

// constraintSource 是任务的约束块来源：通用约束（三级缓存）与任务所属批次的约束，每次推理
// 开始时现取——改了从下一次推理起生效，不必等新任务。
func (h *Handler) constraintSource(tk task.Task) constraint.Source {
	return func(ctx context.Context) (string, error) {
		standing, err := h.CfgStore.StandingConstraints(ctx)
		if err != nil {
			return "", err
		}
		var batch string
		if h.Assignments != nil {
			if batch, err = h.Assignments.Constraints(ctx, tk.AssignmentID); err != nil {
				return "", err
			}
		}
		return constraint.Render(standing, batch), nil
	}
}

// announcementSource 是任务所在工作群的公告来源，每次组装系统提示词时现取——群主在任务运行中
// 改了公告，从下一次推理起生效。任务没有工作群（纯后台扫描、会话已删除）时没有公告。
func (h *Handler) announcementSource(conversationID string) agentbase.AnnouncementSource {
	if conversationID == "" {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		content, _, err := h.Conversations.CurrentAnnouncement(ctx, conversationID)
		return content, err
	}
}

// approvalRuleSource 是适用于任务的审批规则来源：按任务的场景快照挑出适用的规则（三级缓存，
// 每次执行开始时现取）。
func (h *Handler) approvalRuleSource(tk task.Task) approval.RuleSource {
	var scenarioCode *string
	if tk.Scenario != nil {
		code := tk.Scenario.Code
		scenarioCode = &code
	}
	return func(ctx context.Context) ([]approval.Rule, error) {
		rules, err := h.CfgStore.ApprovalRules(ctx)
		if err != nil {
			return nil, err
		}
		return approval.Applicable(rules, scenarioCode), nil
	}
}

// scenarioBlock 按任务行的场景快照渲染场景块（不查场景表：场景之后被改、删都不影响已建任务，
// 注入路径也就没有「场景读不到」的失败分支）。
func scenarioBlock(tk task.Task) string {
	if tk.Scenario == nil {
		return ""
	}
	return scenario.Render(tk.Scenario.Name, tk.Scenario.Body)
}

// 下面三个把可能缺位的存储交给接口字段：缺位时交出 nil 接口。nil 指针装进接口并不是 nil，下游
// 「没装配就不用」的判断会失效，到调用时才崩。

func toolCallLog(s *toolinvocation.Store) coordinator.ToolCallLog {
	if s == nil {
		return nil
	}
	return s
}

func invocationReader(s *toolinvocation.Store) tools.InvocationReader {
	if s == nil {
		return nil
	}
	return s
}

func graphReader(g *explorationgraph.Store) tools.GraphReader {
	if g == nil {
		return nil
	}
	return g
}

// adoptionRecorder 把「动作用到了哪条知识」接到知识库；没有装配知识库时为 nil（规划者就不记）。
func adoptionRecorder(kb *corpus.Service) planner.RecordAdoption {
	if kb == nil {
		return nil
	}
	return kb.Adopt
}

// corpusScope 是任务检索知识库的可见范围：任务场景的知识与通用知识；无场景的任务只见通用知识。
func corpusScope(tk task.Task) corpus.Scope {
	if tk.Scenario == nil {
		return corpus.Scope{}
	}
	code := tk.Scenario.Code
	return corpus.Scope{Scenario: &code}
}

// RunLimits 是一轮 run 生效的系统配置：各角色会话历史预算占比，与工具 / 模型调用的运行时旋钮。
type RunLimits struct {
	Compaction config.CompactionConfig
	Runtime    config.RuntimeConfig
}

// runLimits 任务开始时现读系统配置（多级缓存命中为主），热改即对本任务生效。读不到用户层
// （库故障）时回落到出厂值——与没有任何自定义时同一个取值，而不是各使用点另写的内置默认
// （读失败时工具输出曾因此完全不做长度钳制）。
func (h *Handler) runLimits(ctx context.Context, logger zerolog.Logger) RunLimits {
	var out RunLimits
	var err error
	if out.Compaction, err = h.Settings.Compaction(ctx); err != nil {
		logger.Warn().Err(err).Msg("读 compaction 组失败，用出厂值")
		out.Compaction = h.Settings.Factory().Compaction
	}
	if out.Runtime, err = h.Settings.Runtime(ctx); err != nil {
		logger.Warn().Err(err).Msg("读 runtime 组失败，用出厂值")
		out.Runtime = h.Settings.Factory().Runtime
	}
	return out
}
