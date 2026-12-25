package planner

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/explorationgraph"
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
// 这里不另设整轮重试：瞬时故障由模型层（llm.Router）退避重试，持续失败由规划者的失败冷却节流。
func (a *Agent) generateNewActions(ctx context.Context) (PlanOutcome, error) {
	outcome, err := a.planner.Plan(ctx, a.graph, a.taskID, PlanRequest{
		FunctionTools: a.functionTools,
		Objections:    a.reviews.objections(),
		ActionBudget:  a.actionBudget,
	})
	if err != nil {
		return PlanOutcome{}, fmt.Errorf("plan: %w", err)
	}
	a.logger.Info().Bool("wrap_up", outcome.WrapUp).Int("action_count", len(outcome.Actions)).Msg("规划完成")
	return outcome, nil
}

// Idle 是规划者「没有新动作可排了」的报告：收敛、停驻还是继续等，由运行协调器按图上的态势裁定
// （规划者只说明自己这一侧的事实，不下结局）。
type Idle struct {
	// Basis 是「不再排动作」所针对的目标：收敛时任务落 completed 以它为前置，期间目标被改写
	// 则不结束任务（见 task.Store.Finish）。
	Basis explorationgraph.GoalBasis
	// Note 是最近一次落定的收尾的说明（空 = 没有经过收尾）：裁定为收敛时成为任务的结束说明。
	Note            string
	WrapUpObjection *string
}

// handleNoActions 处理 planner 未生成新 Action 的情况（常规规划与 monitor
// 强制重规划共用，trigger 标明来源）。
//
// 规划者这一侧只管两件事：图上还有等它交代的线索或方向（收尾收回的动作在跟进的线索会重新
// 开着），此前的结论不再成立——清掉它，下一轮立刻重新规划；目标在规划期间被改写，返回
// ErrGoalChanged 由调用方按新目标重新规划，不能据旧目标报告无事可做。其余情况报告给运行协调器
// （onIdle），由它裁定：只剩等人批准的事就停驻，还有没落定的工作就继续等，什么都不剩才收敛。
func (a *Agent) handleNoActions(ctx context.Context, basis explorationgraph.GoalBasis, trigger string) error {
	st, err := a.graph.Stats(ctx, a.taskID)
	if err != nil {
		// 读不到图面就不报告（宁可多等一轮，不让运行协调器据过时的判断裁定）
		logx.WarnUnlessCanceled(a.logger, err).Err(err).Msg("统计任务图失败，本轮不报告")
		return nil
	}
	if st.AwaitsPlanner() {
		a.logger.Info().Str("trigger", trigger).Int("pending_leads", st.PendingLeads).Int("idle_directions", st.IdleDirections).
			Msg("Planner 暂无新 Action，图上还有没交代的线索或方向——下一轮重新规划")
		a.conclusion = nil
		return nil
	}
	current, err := a.graph.GoalBasis(ctx, a.taskID)
	if err != nil {
		logx.WarnUnlessCanceled(a.logger, err).Err(err).Msg("读取目标依据失败，本轮不报告")
		return nil
	}
	if current != basis {
		return explorationgraph.ErrGoalChanged
	}
	report := a.wrapUpReport
	if report.Basis != basis {
		report = Idle{Basis: basis}
	}
	a.logger.Info().Str("trigger", trigger).Bool("wrapped_up", report.Note != "").Msg("Planner 不再排动作，报告运行协调器裁定")
	a.onIdle(report)
	return nil
}
