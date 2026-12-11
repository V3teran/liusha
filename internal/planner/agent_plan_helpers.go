package planner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/logx"
)

// hasOpenActions 判断图上是否还有待执行的动作：有则本轮不规划，等执行者消化。
// 动作之间没有执行依赖，open 即可执行。
func (a *Agent) hasOpenActions(ctx context.Context) (bool, error) {
	open, err := a.graph.ListOpenActions(ctx, a.taskID)
	if err != nil {
		return false, fmt.Errorf("list open actions: %w", err)
	}
	if len(open) > 0 {
		a.logger.Debug().Int("open_count", len(open)).Msg("已有待执行动作，跳过规划")
		return true, nil
	}
	return false, nil
}

// generateNewActions 调用 Planner 生成新的 Actions；复核方还没被回应的异议随规划输入交给模型。
func (a *Agent) generateNewActions(ctx context.Context) (PlanOutcome, error) {
	const (
		maxRetries = 3
		baseDelay  = 5 * time.Second
	)

	var outcome PlanOutcome
	var lastErr error

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			delay := baseDelay * time.Duration(1<<uint(attempt-1)) // 指数退避：5s, 10s, 20s
			a.logger.Warn().
				Err(lastErr).
				Int("attempt", attempt).
				Dur("retry_delay", delay).
				Msg("Planner 调用失败，等待重试")

			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return PlanOutcome{}, ctx.Err()
			}
		}

		a.logger.Info().
			Int("attempt", attempt+1).
			Int("max_attempts", maxRetries+1).
			Msg("即将调用 a.planner.Plan()")

		outcome, lastErr = a.planner.Plan(ctx, a.graph, a.taskID, PlanRequest{FunctionTools: a.functionTools, Objections: a.reviews.objections()})

		a.logger.Info().
			Bool("has_error", lastErr != nil).
			Bool("wrap_up", outcome.WrapUp).
			Int("actions_len", len(outcome.Actions)).
			Int("attempt", attempt+1).
			Msg("a.planner.Plan() 返回")

		if lastErr == nil {
			a.logger.Info().
				Int("action_count", len(outcome.Actions)).
				Int("attempts_used", attempt+1).
				Msg("Planner.Plan 成功")
			return outcome, nil
		}

		// 判断是否应该重试。这一轮被取消（目标被调整，或规划者被停掉）不是规划的失败：
		// 错误原样交还，不记错误日志。
		if !isRetriableError(lastErr) {
			if ctx.Err() == nil {
				a.logger.Error().
					Err(lastErr).
					Msg("Plan() 调用失败（不可重试错误）")
			}
			return PlanOutcome{}, fmt.Errorf("plan: %w", lastErr)
		}

		a.logger.Warn().
			Err(lastErr).
			Int("attempt", attempt+1).
			Msg("Plan() 调用失败（可重试错误）")
	}

	a.logger.Error().
		Err(lastErr).
		Int("total_attempts", maxRetries+1).
		Msg("Plan() 调用失败（重试耗尽）")
	return PlanOutcome{}, fmt.Errorf("plan: 重试 %d 次后仍失败: %w", maxRetries+1, lastErr)
}

// isRetriableError 判断错误是否可重试：网络抖动/限流/服务端过载/超时委托给
// 框架层 llm.IsTransient（全系统瞬时错误唯一分类事实源，含 DNS 解析失败等
// dial 类瞬时错误）；输出不可解析（ErrPlanOutputParse）同样可重试——重规划
// 是一次全新 LLM 生成，产出合法 JSON 的概率与首跑相同，放弃只会白烧已花的
// 那次调用。
func isRetriableError(err error) bool {
	return llm.IsTransient(err) || errors.Is(err, ErrPlanOutputParse)
}

// handleNoActions 处理 planner 未生成新 Action 的情况（常规规划与 monitor
// 强制重规划共用，trigger 标明来源）。
//
// "本轮无新计划" ≠ "任务收敛"：图上还剩东西（见 TaskStats.Outstanding）时，planner
// 返回空只是对在途工作的等待——发布收敛会终止整个认知循环、掐断在途的执行、判定与
// 巡查。只有图上什么都不剩——没有未落定的动作与假设，开着的线索与方向也都已交代——
// 才是真正的收敛。剩下的只有等规划者交代的线索与方向时（收尾收回的动作在跟进的线索
// 会重新开着），此前的结论不再成立：清掉它，下一轮立刻重新规划。剩下的只有等人批准
// 的事时，智能体无事可做：本轮运行停驻（onParked），任务保持进行中，人的决定再唤醒
// 它——在运行里空等只会被恢复监控当成停摆反复重投。
//
// 「不再排动作」是针对 basis 那个目标得出的：目标在规划期间被改写时返回
// ErrGoalChanged，由调用方按新目标重新规划，不能据此收敛（会把新目标直接结束）。
// 收敛带上 basis，任务落 completed 时以它为前置再核一次（见 task.Store.CompleteConverged）。
func (a *Agent) handleNoActions(ctx context.Context, basis explorationgraph.GoalBasis, trigger string) error {
	st, err := a.graph.Stats(ctx, a.taskID)
	if err != nil {
		// 判定失败保守不收敛（宁可多等一轮，不误终止任务）
		logx.WarnUnlessCanceled(a.logger, err).Err(err).Msg("统计任务图失败，本轮不收敛")
		return nil
	}
	if st.AwaitsPlanner() {
		a.logger.Info().Str("trigger", trigger).Int("pending_leads", st.PendingLeads).Int("idle_directions", st.IdleDirections).
			Msg("Planner 暂无新 Action，图上还有没交代的线索或方向——下一轮重新规划")
		a.conclusion = nil
		return nil
	}
	if st.OnlyAwaitingApproval() && a.onParked != nil {
		a.logger.Info().Str("trigger", trigger).Int("awaiting_actions", st.AwaitingActions).
			Int("awaiting_hypotheses", st.AwaitingHypotheses).Msg("Planner 暂无新 Action，图上只剩等人批准的事——本轮运行停驻")
		a.onParked(fmt.Sprintf("等人批准：动作 %d 个、假设 %d 条", st.AwaitingActions, st.AwaitingHypotheses))
		return nil
	}
	if outstanding := st.Outstanding(); outstanding != "" {
		a.logger.Info().Str("trigger", trigger).Str("outstanding", outstanding).
			Msg("Planner 暂无新 Action，但图上还有没落定的事——等其落定，不收敛")
		return nil
	}
	current, err := a.graph.GoalBasis(ctx, a.taskID)
	if err != nil {
		// 判定失败保守不收敛（与上面「还有没落定的事」同一取向），下一轮再判
		logx.WarnUnlessCanceled(a.logger, err).Err(err).Msg("读取目标依据失败，本轮不收敛")
		return nil
	}
	if current != basis {
		return explorationgraph.ErrGoalChanged
	}

	note := a.wrapUpNote
	if note == "" {
		note = "开着的线索与方向都已交代，余下的工作已落定"
	}
	a.logger.Info().Str("trigger", trigger).Str("note", note).Msg("Planner 不再排动作且图上什么都不剩（任务收敛）")
	a.onConverged(note, basis)
	return nil
}
