package runner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/tools"
	"github.com/V3teran/liusha/internal/worker"
)

// respond.go 是工作成员回应的队列入口（被群里点名之后公开回应一条消息）：这一轮用什么——任务的
// 场景、约束与公告，只读的工具——在这里装配，跑一轮在 coordinator.Respond。它跑在回应自己的队列与
// 并发上（见 internal/app/runner），不占任务运行的处理位。

// noticeTimeout 是往时间线落一条提示的时限：提示用自己的 ctx，不沿用多半已经取消的那一个。
const noticeTimeout = 5 * time.Second

// HandleRespond 处理一次回应。返回错误即由队列重试；重试无济于事的失败（成员配置读不到、模型
// 配置错误）直接放弃。放弃时往时间线落一条提示——群主点了名，等不到回应要有交代。
func (h *Handler) HandleRespond(ctx context.Context, r worker.RespondRequest) error {
	logger := h.Logger.With().Str("task_id", r.TaskID).Str("conv", r.ConversationID).
		Str("agent", r.Member).Int64("reply_to", r.ReplyTo).Logger()
	tk, err := h.Tasks.GetByID(ctx, r.TaskID)
	if errors.Is(err, pgx.ErrNoRows) {
		logger.Info().Msg("任务已不在，这条回应不再处理")
		return asynq.SkipRetry
	}
	if err != nil {
		return err
	}
	limits := h.runLimits(ctx, logger)
	err = coordinator.Respond(ctx, h.respondDeps(ctx, logger, tk, r.ConversationID, limits), r)
	if err == nil {
		return nil
	}
	fatal := errors.Is(err, coordinator.ErrRespondFatal)
	// 停机中断不是回应的失败：留在队列里，下一次启动接着回应
	if !fatal && (ctx.Err() != nil || !lastAttempt(ctx)) {
		logx.WarnUnlessCanceled(logger, err).Msg("回应失败（队列稍后重试）")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	logger.Warn().Err(err).Bool("fatal", fatal).Msg("回应放弃")
	h.respondNotice(ctx, logger, r, err)
	if fatal {
		return asynq.SkipRetry
	}
	return err
}

// lastAttempt 报告这次是不是队列给这次回应的最后一次机会：重试次数用完即最后；拿不到队列的
// 重试信息（不在队列任务里）也算最后——没有下一次了。
func lastAttempt(ctx context.Context) bool {
	max, ok := asynq.GetMaxRetry(ctx)
	if !ok {
		return true
	}
	n, _ := asynq.GetRetryCount(ctx)
	return n >= max
}

// respondNotice 在回应放弃之后往时间线落一条系统提示并广播：群主点了名，等不到回应要有交代。提示是系统
// 落下的，不挂在助手名下。
func (h *Handler) respondNotice(ctx context.Context, logger zerolog.Logger, r worker.RespondRequest, cause error) {
	if h.Conversations == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noticeTimeout)
	defer cancel()
	name := r.Member
	if h.CfgStore != nil {
		if cfg, err := h.CfgStore.Agent(ctx, r.Member); err == nil && cfg.Name != "" {
			name = cfg.Name
		}
	}
	reason := "请稍后重新点名"
	if errors.Is(cause, coordinator.ErrRespondFatal) {
		reason = "成员或模型的配置有问题，请检查后重试"
	}
	msg, err := h.Conversations.AppendNotice(ctx, r.ConversationID, fmt.Sprintf("（%s没能回应这条消息：%s）", name, reason))
	if err != nil {
		logger.Warn().Err(err).Msg("回应放弃的提示落库失败")
		return
	}
	if pub := h.eventPublisher(); pub != nil {
		if err := pub.PublishMessage(ctx, r.ConversationID, msg); err != nil {
			logger.Warn().Err(err).Msg("回应放弃的提示广播失败（已落库，刷新可见）")
		}
	}
}

// respondDeps 装配一轮回应要用的东西：任务的场景、约束与群公告，只读的工具（不开沙盒：命令、
// 浏览器、发请求、读写凭证这些执行面的工具都不在），模型路由与审计。
func (h *Handler) respondDeps(ctx context.Context, logger zerolog.Logger, tk task.Task, conversationID string, limits RunLimits) *coordinator.Deps {
	comp, rt := limits.Compaction, limits.Runtime
	base := h.baseToolDeps(ctx, logger, tk, rt)
	connected := func(t search.Target) bool {
		if t == search.TargetCode {
			return base.CodeSearch != nil
		}
		return base.WebSearch != nil
	}
	return &coordinator.Deps{
		Scenario:      scenarioBlock(tk),
		Constraints:   h.constraintSource(tk),
		Announcement:  h.announcementSource(conversationID),
		Graph:         h.Graph,
		CfgStore:      h.CfgStore,
		Router:        h.Router,
		Logger:        logger,
		Skills:        h.Skills,
		ToolsManifest: h.ToolsManifest,
		BuildTools: func(skillsView skill.Reader, names []string) []registry.Tool {
			base.Skills = skillsView
			return tools.BuildTools(base, names)
		},
		FunctionAvailable: func(name string) bool {
			return tools.FunctionAvailability(sandbox.Inventory{}, connected, name) == tools.Available
		},
		CLIAvailable: func(string) bool { return false },
		ToolCalls:    toolCallLog(h.ToolCalls),
		// 回应里会作用到外部的调用（取网页）同样过审批的门；回应不停下来等
		ApprovalRules: h.approvalRuleSource(tk),

		MaxActionsPerTask: h.RunnerCfg.MaxActionsPerTask,
		StepLLMTimeout:    time.Duration(rt.StepLLMTimeoutSeconds) * time.Second,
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

		Conversations:  h.Conversations,
		EventPublisher: h.EventPublisher,
	}
}
