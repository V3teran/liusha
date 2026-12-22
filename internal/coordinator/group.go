// group.go 工作群在认知循环这一侧的装配：四个智能体的群内工具（发言、求答）与被点名的成员怎样跑
// 一轮回应（Respond）。点到谁、回应的输入怎么组织见 internal/discussion；群主的消息怎样分派在
// 接口层（internal/dispatch）。
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/discussion"
	"github.com/V3teran/liusha/internal/executor"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/graphtools"
	"github.com/V3teran/liusha/internal/monitor"
	"github.com/V3teran/liusha/internal/monitor/metrics"
	"github.com/V3teran/liusha/internal/planner"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/worker"
)

// 群内工具的名字（工具目录 registry.FunctionToolCatalog 里的登记名）。
const (
	toolGroupSay = "group_say"
	toolGroupAsk = "group_ask"
)

// discussionGroup 是这一轮运行所在的工作群。任务没有会话（纯后台扫描），或没装配会话存储与实时
// 推送时没有群，成员也就不在群里说话。会被点名唤起的工作成员是名册上的四个（agent.TeamCodes）；助手
// 不是可配置的智能体，它的代码与叫法出自 internal/assistant。
func (d *Deps) discussionGroup(cfgs agentConfigs, taskID, conversationID string) (discussion.Group, bool) {
	if conversationID == "" || d.Conversations == nil || d.EventPublisher == nil {
		return discussion.Group{}, false
	}
	return discussion.Group{
		ConversationID: conversationID,
		TaskID:         taskID,
		Working:        agent.TeamCodes(),
		Names: workgroup.Names{
			workgroup.MentionAll:         workgroup.MentionAllName,
			assistant.MemberCode:         assistant.MemberName,
			constants.AgentCodePlanner:   named(constants.AgentCodePlanner, cfgs.planner.Name),
			constants.AgentCodeExecutor:  named(constants.AgentCodeExecutor, cfgs.executor.Name),
			constants.AgentCodeEvaluator: named(constants.AgentCodeEvaluator, cfgs.evaluator.Name),
			constants.AgentCodeMonitor:   named(constants.AgentCodeMonitor, cfgs.monitor.Name),
		},
	}, true
}

// named 是成员在正文里的叫法：显示名，没有显示名时按成员代码名认（与接口层的点名同一个口径）。
func named(code, name string) string {
	if name == "" {
		return code
	}
	return name
}

// groupTools 给角色 code 装配它的群内工具，按它的工具名单放行（没有工作群时为空）。四个角色都能
// 发言；求答只有执行者有——在地面上做事、会卡在要人决定的地方的是它。求答要把回应排进队列，
// 没装配回应的投递时求答工具不装（只发言）。
func (d *Deps) groupTools(cfgs agentConfigs, taskID, conversationID, code string, allowed []string, b *discussion.Budget) []registry.Tool {
	group, ok := d.discussionGroup(cfgs, taskID, conversationID)
	if !ok {
		return nil
	}
	logger := d.Logger.With().Str("component", "discussion").Str("agent", code).Logger()
	var tools []registry.Tool
	if allowlist.Allows(allowed, toolGroupSay) {
		tools = append(tools, discussion.NewSayTool(group, code, d.Conversations, d.EventPublisher, b, logger))
	}
	if code == constants.AgentCodeExecutor && d.Respond != nil && allowlist.Allows(allowed, toolGroupAsk) {
		tools = append(tools, discussion.NewAskTool(group, code, d.Conversations, d.EventPublisher, d.Respond, d.AskWait, b, logger))
	}
	return tools
}

// respondMaxIterations 是一轮回应至多几步：读几处图面、查几条记录就够；到了上限运行时请模型收尾。
const respondMaxIterations = 8

// respondRecordEntries 是回应时带上的公开记录条数：理解指代与来龙去脉够用，再多就把这一轮变成
// 通读全群。
const respondRecordEntries = 12

// respondSafeTools 是回应轮用得到的外部工具：检索与读取公开资料、知识库、技能手册与本任务的调用
// 记录——都不作用到任务目标。发请求、跑命令、开浏览器、读写凭证这些执行面的工具不在其中：回应
// 只读，要动手的工作走正式下达。图面工具（graph_read / task_survey / progress_evaluate）对谁都开。
var respondSafeTools = []string{"corpus_search", "web_search", "code_search", "web_fetch", "invocation_read", "skill_read"}

// ErrRespondFatal 表示回应遇到了重试无济于事的失败（成员配置读不到、模型配置错误、输入超过字节
// 上限）：调用方不必再试。
var ErrRespondFatal = errors.New("回应无法重试")

// Respond 跑一轮回应：被点名的成员读那条消息与它之前的公开记录，只读地查图面与调用记录，结论作为
// 它的公开回应落回群里（挂在那条消息的话题下）。它不是一轮认知循环：不持有任务、不写图、不给
// 存活心跳续约；模型与工具调用记在任务与这个成员名下，不属于任何一轮运行。
//
// 被回应的消息已经不在（会话删除）或已被撤回时什么都不做，返回 nil。
func Respond(ctx context.Context, d *Deps, r worker.RespondRequest) error {
	if d.Conversations == nil || d.EventPublisher == nil || d.Router == nil || d.CfgStore == nil || d.Graph == nil || d.BuildTools == nil {
		return errors.New("回应需要会话存储、实时推送、模型路由、配置、探索图与工具装配")
	}
	if !slices.Contains(agent.TeamCodes(), r.Member) {
		return fmt.Errorf("回应的成员 %s 不是工作成员", r.Member)
	}
	logger := d.Logger.With().Str("component", "respond").Str("agent", r.Member).
		Str("task_id", r.TaskID).Str("conv", r.ConversationID).Int64("reply_to", r.ReplyTo).Logger()

	msg, err := d.Conversations.GetMessage(ctx, r.ConversationID, r.ReplyTo)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("读取被回应的消息: %w", err)
	}
	// 消息已经不在（会话删除）或已被撤回：没有人该回应它了
	if err != nil || discussion.IsWithdrawn(msg) {
		return nil
	}
	// 回应不属于任何一轮运行：工具调用记录不带 run，也不给存活心跳续约。
	rd := *d
	rd.AgentRunID, rd.RunActivity = "", nil
	cfgs, err := rd.loadAgentConfigs(ctx)
	if err != nil {
		return fmt.Errorf("%w：读取成员配置: %w", ErrRespondFatal, err)
	}
	cfg := cfgs.byCode(r.Member)
	group, _ := d.discussionGroup(cfgs, r.TaskID, r.ConversationID)

	record, _, err := d.Conversations.LatestPublicRecord(ctx, r.ConversationID, r.ReplyTo, respondRecordEntries)
	if err != nil {
		return fmt.Errorf("读取公开记录: %w", err)
	}
	systemPrompt, err := agentbase.SystemPrompt{
		Charter: cfg.Charter, Scenario: d.Scenario, Constraints: d.Constraints, Announcement: d.Announcement,
	}.Build(ctx)
	if err != nil {
		return fmt.Errorf("%w：组装系统提示词: %w", ErrRespondFatal, err)
	}

	// 只读的工具走同一条审计链：调用记录落库、过程事件进时间线。invocation_read 读得到的范围随
	// 这个成员的工作名单定——执行者才读得到自己做过的命令与请求的输出。
	reg := registry.New()
	reg.AddInterceptor(rd.toolRecordInterceptor("", r.TaskID, executor.NewActivityTracker()))
	reg.AddInterceptor(rd.toolTimelineInterceptor(r.ConversationID))
	// 回应与会作用到外部的调用（取网页、检索）同样过审批的门：规则写到的操作谁调都拦。回应不停
	// 下来等——比中规则的调用不做，把规则交还模型
	reg.AddInterceptor(newApprovalGate(rd.approvalGate(r.TaskID), d.Logger).interceptor())
	tools := []registry.Tool{
		graphtools.NewGraphReadTool(d.Graph),
		monitor.NewTaskSurveyTool(d.Graph, r.TaskID, metrics.NewCollector(d.Graph, r.TaskID)),
		planner.NewProgressEvaluateTool(d.Graph, rd.MaxActionsPerTask),
	}
	tools = append(tools, rd.BuildTools(skillView(d.Skills, cfg.Skills), intersect(cfg.FunctionTools, respondSafeTools))...)
	rt := runtime.NewReActRuntime()
	for _, t := range tools {
		if err := rt.RegisterTool(reg.WrapTool(t)); err != nil {
			logger.Warn().Err(err).Str("tool", t.Name()).Msg("回应工具注册失败")
		}
	}

	provider, err := d.Router.For(ctx, llm.CallRole(r.Member))
	if err != nil {
		return fmt.Errorf("获取模型: %w", err)
	}
	tuning := agentbase.TuningOf(r.Member)
	config := &runtime.ReActConfig{
		Objective:                  discussion.Objective(msg, record, group),
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              respondMaxIterations,
		MaxConsecutiveToolFailures: tuning.MaxToolFailures,
		Temperature:                tuning.Temperature,
		MessageModifierChain: runtime.NewCompactionChain(
			agentbase.ContextBudget(provider, cfgs.ratio(r.Member, d.ContextRatios), logger), r.Member,
			newCompactionDistiller(d.Router, r.TaskID, "", logger), rd.compactionTimeouts()),
		ToolOutputWindowBytes: rd.ToolLimits.ToolOutputWindowBytes,
		MiddlewareChain:       tuning.LoopDetection(),
	}

	stream := reasoning.NewStream(d.EventPublisher, d.Conversations, r.ConversationID, logger)
	defer stream.Close()
	tap := stream.TapFor(r.Member)
	config.Narrator = tap

	ctx = llm.WithCallMeta(ctx, llm.CallMeta{TaskID: r.TaskID, Role: r.Member})
	ctx = WithAgent(ctx, r.Member)
	ctx = WithApprovalNoWait(ctx, "回应")
	ctx = graphtools.WithTaskID(ctx, r.TaskID)
	ctx = reasoning.BeginRound(ctx)
	logger.Info().Msg("开始回应群里的点名")
	result, err := rt.Run(ctx, config)
	if err != nil {
		if llm.IsConfigError(err) || errors.Is(err, runtime.ErrMessageTooLong) || errors.Is(err, agentbase.ErrSystemPromptTooLong) {
			return fmt.Errorf("%w：模型调用: %w", ErrRespondFatal, err)
		}
		return fmt.Errorf("回应运行失败: %w", err)
	}
	round := reasoning.RoundOf(result)
	round.ReplyTo = r.ReplyTo
	round.Mentions = workgroup.ExtractMentions(result.FinalAnswer, group.Names)
	tap.Done(ctx, round)
	logger.Info().Str("status", string(result.Status)).Int("iterations", result.Iterations).Msg("回应已发回群里")
	return nil
}

// byCode 取四个角色里那一个的配置。
func (c agentConfigs) byCode(code string) agent.Agent {
	switch code {
	case constants.AgentCodePlanner:
		return c.planner
	case constants.AgentCodeExecutor:
		return c.executor
	case constants.AgentCodeEvaluator:
		return c.evaluator
	default:
		return c.monitor
	}
}

// ratio 是角色 code 的上下文历史预算占比。
func (c agentConfigs) ratio(code string, r ContextRatios) float64 {
	switch code {
	case constants.AgentCodePlanner:
		return r.Planner
	case constants.AgentCodeExecutor:
		return r.Executor
	case constants.AgentCodeEvaluator:
		return r.Evaluator
	default:
		return r.Monitor
	}
}

// intersect 是两个名单的交集，保持 all 的顺序。
func intersect(all, want []string) []string {
	var out []string
	for _, name := range all {
		if slices.Contains(want, name) {
			out = append(out, name)
		}
	}
	return out
}
