package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// planActions 规划主流程：分析新 Result → 有待执行动作则跳过 → 生成新 Action →
// 写图（零新增则走收敛判定）。
func (a *Agent) planActions(ctx context.Context) error {
	return a.untilGoalStable(ctx, "常规规划", a.planRound)
}

// forcePlanActions 强制重规划：不看是否还有待执行动作、也不复用既有结论，带着理由立即
// 规划一轮；动作预算已用尽时同样跳过，避免收尾期白烧规划调用。
func (a *Agent) forcePlanActions(ctx context.Context, reasons []string) error {
	if a.actionBudgetReached(ctx) {
		return nil
	}
	return a.untilGoalStable(ctx, "强制重规划", func(ctx context.Context) error {
		basis, view, err := a.planningBasis(ctx)
		if err != nil {
			return err
		}
		// 理由进规划提示，模型据此修订策略
		outcome, err := a.planner.Plan(ctx, a.graph, a.taskID, PlanRequest{
			FunctionTools: a.functionTools, ReplanReasons: reasons,
		})
		if err != nil {
			return fmt.Errorf("forced plan: %w", err)
		}
		a.logger.Info().Bool("stop", outcome.Stop).Int("action_count", len(outcome.Actions)).Strs("reasons", reasons).Msg("强制重规划完成")
		return a.applyOutcome(ctx, basis, view, outcome, "forced replan")
	})
}

// untilGoalStable 执行一轮规划；规划期间任务目标被改写（ErrGoalChanged）时，这一轮的
// 结论按旧目标得出、已整批作废，立即按新目标重做——不等下一次唤醒。每次重做都对应
// 一次真实的目标改写，不会空转。
func (a *Agent) untilGoalStable(ctx context.Context, phase string, round func(context.Context) error) error {
	for {
		err := round(ctx)
		if !errors.Is(err, explorationgraph.ErrGoalChanged) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.logger.Info().Str("phase", phase).Msg("规划期间任务目标已变化，本轮结论作废，按新目标重新规划")
	}
}

// planRound 是一轮常规规划：立方向、排动作、交代线索与方向，一次修订落图。
func (a *Agent) planRound(ctx context.Context) error {
	// 0. 动作预算已用尽时不再规划新动作：执行者已停止认领，等在途动作与待验证假设落定后由完成检测器收尾
	if a.actionBudgetReached(ctx) {
		return nil
	}

	// 1. 还有待执行动作则本轮不规划
	hasOpen, err := a.hasOpenActions(ctx)
	if err != nil {
		return err
	}
	if hasOpen {
		return nil
	}

	// 2. 依据与图面在调用规划器之前读取——规划器看到的目标与图面不会比它们旧
	basis, view, err := a.planningBasis(ctx)
	if err != nil {
		return err
	}
	// 图面未变：上一次的结论依然成立，不再求解，只重做收敛判定（未完结工作可能已落定）
	if a.conclusion.holds(view) {
		return a.handleNoActions(ctx, basis, "planning")
	}
	outcome, err := a.generateNewActions(ctx)
	if err != nil {
		return err
	}

	// 3. 落定结论
	return a.applyOutcome(ctx, basis, view, outcome, "planning")
}

// actionBudgetReached 报告任务的动作预算是否已用尽（0 = 不限）。读失败保守返回 false。
func (a *Agent) actionBudgetReached(ctx context.Context) bool {
	if a.actionBudget <= 0 {
		return false
	}
	st, err := a.graph.Stats(ctx, a.taskID)
	if err != nil {
		if ctx.Err() == nil {
			a.logger.Warn().Err(err).Msg("统计已执行动作失败，继续常规规划")
		}
		return false
	}
	if st.ExecutedActions >= a.actionBudget {
		a.logger.Debug().Int("executed", st.ExecutedActions).Int("budget", a.actionBudget).
			Msg("动作预算已达上限，跳过新规划，等待在途工作落定")
		return true
	}
	return false
}

// planningBasis 读取规划依据与图面。
func (a *Agent) planningBasis(ctx context.Context) (explorationgraph.GoalBasis, explorationgraph.Surface, error) {
	basis, err := a.graph.GoalBasis(ctx, a.taskID)
	if err != nil {
		return basis, explorationgraph.Surface{}, fmt.Errorf("读取规划依据: %w", err)
	}
	view, err := a.graph.Surface(ctx, a.taskID, basis)
	if err != nil {
		return basis, explorationgraph.Surface{}, err
	}
	return basis, view, nil
}

// applyOutcome 落定一次规划结论（常规规划与强制重规划共用）：
//   - 停止探索：规划期间若图上长出了规划者没见过的新结果、新方向或新线索，这版停止决定已过时，
//     不收回动作也不判收敛，下一轮按新图面重判；否则收回规划者排出、还没做完的动作（以 basis 为
//     前置），记下结论，走收敛判定——余下的只有用户指派的动作、待验证假设，落定后即收敛；
//   - 图面有了变化（立了方向、排了新动作、安排了线索的跟进，或关闭了线索与方向）：落图，
//     此前的结论随之作废，下一轮按新图面重新规划；
//   - 没有变化（「等待」）：规划期间图面任何进展（动作结束、新观察、新线索、新证伪、新结果、
//     新方向）都使本轮空决策过时，不据此判收敛，下一轮按新图面重新规划；图面未变才走收敛判定。
//
// 目标在规划期间被改写时返回 ErrGoalChanged，什么都不落。
func (a *Agent) applyOutcome(ctx context.Context, basis explorationgraph.GoalBasis, view explorationgraph.Surface, outcome PlanOutcome, trigger string) error {
	if outcome.Stop {
		unseen, err := a.unseenProgress(ctx, view, true)
		if err != nil {
			return err
		}
		if unseen {
			a.conclusion = &conclusion{stop: true, view: view}
			return nil
		}
		withdrawn, err := a.graph.StopExploration(ctx, a.taskID, basis, stopReason)
		if err != nil {
			return fmt.Errorf("停止探索: %w", err)
		}
		a.logger.Info().Str("trigger", trigger).Strs("withdrawn", withdrawn).Msg("规划者停止探索，已收回未做完的规划动作")
		a.conclusion = &conclusion{stop: true, view: view}
		return a.handleNoActions(ctx, basis, trigger)
	}
	changed, err := a.applyPlan(ctx, basis, outcome)
	if err != nil {
		return err
	}
	if changed {
		a.conclusion = nil
		return nil
	}
	a.conclusion = &conclusion{view: view}
	unseen, err := a.unseenProgress(ctx, view, false)
	if err != nil {
		return err
	}
	if unseen {
		return nil
	}
	return a.handleNoActions(ctx, basis, trigger)
}

// unseenProgress 报告规划期间图上是否长出了规划者没见过的进展：
//   - 目标已被改写（now.Goal != view.Goal）：返回 ErrGoalChanged，调用方立即按新目标重规划；
//   - 停止探索（stop=true）：出现新坐实的结果、新方向或新线索（都是规划者理应重估是否继续的新证据）；
//   - 等待（stop=false）：图面任何变化（动作结束、新观察、新证伪、新结果、新方向）都让旧图面上的
//     空决策过时，不能据此判收敛，须留给下一轮按新图面重规划。
//
// 读不到当前图面时保守视为没有（判定失败不拦收敛判定，与 pendingWork 的取向一致）。
func (a *Agent) unseenProgress(ctx context.Context, view explorationgraph.Surface, stop bool) (bool, error) {
	_, now, err := a.planningBasis(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.logger.Warn().Err(err).Msg("读取图面失败，按规划时的图面判定收敛")
		}
		return false, nil
	}
	if now.Goal != view.Goal {
		return false, explorationgraph.ErrGoalChanged
	}
	if stop {
		if view.Results == now.Results && view.Objectives == now.Objectives && view.Leads == now.Leads {
			return false, nil
		}
		a.logger.Info().
			Int("results", now.Results-view.Results).
			Int("objectives", now.Objectives-view.Objectives).
			Int("leads", now.Leads-view.Leads).
			Msg("规划期间图上有了新结果、新方向或新线索，停止探索的结论不据此落定，下一轮按新图面重判")
		return true, nil
	}
	if view == now {
		return false, nil
	}
	a.logger.Info().
		Int("observations", now.Observations-view.Observations).
		Int("settled", now.Settled-view.Settled).
		Int("results", now.Results-view.Results).
		Int("leads", now.Leads-view.Leads).
		Msg("规划期间图面已有进展，等待结论不据此判收敛，下一轮按新图面重新规划")
	return true, nil
}

// stopReason 是规划者停止探索时收回动作所记的原因。
const stopReason = "规划者已停止探索，收回未做完的规划动作"

// applyPlan 把规划结论以 basis 为前置原子落图，返回图面是否因此有了变化——立了方向、新增了
// 动作、安排了线索的跟进，或关闭了线索与方向。什么都没有落，与「没有提案」是同一局面，由
// 调用方走无动作处理。目标在规划期间被改写时返回 ErrGoalChanged，什么都不落。
func (a *Agent) applyPlan(ctx context.Context, basis explorationgraph.GoalBasis, outcome PlanOutcome) (bool, error) {
	// 被去重拦下的动作不存在，它对线索的认领与所属的方向随之落空：线索本轮没有人跟进，
	// 下一轮仍在；方向照常立着，下一轮照样要交代。
	drafts := a.admitActions(ctx, outcome.Actions)

	if len(drafts) == 0 && len(outcome.Closings) == 0 && len(outcome.Objectives) == 0 && len(outcome.ClosedDirections) == 0 {
		return false, nil
	}
	report, err := a.graph.RevisePlan(ctx, a.taskID, explorationgraph.PlanRevision{
		Basis: basis, AddedObjectives: outcome.Objectives, ClosedDirections: outcome.ClosedDirections,
		AddedActions: drafts, ClosedLeads: outcome.Closings,
	})
	for _, r := range report.Rejected {
		a.logger.Warn().Str("field", string(r.Field)).Str("ref", r.ID).Str("reason", r.Reason).Msg("规划提案剔除无效引用")
	}
	if err != nil {
		return false, fmt.Errorf("写入规划修订: %w", err)
	}
	for _, id := range report.AddedActions {
		a.eventBus.PublishActionProposed(a.taskID, id)
	}
	if n := len(report.AddedObjectives); n > 0 {
		a.logger.Info().Strs("objective_ids", report.AddedObjectives).Msg("新方向已落图")
	}
	if n := len(report.ClosedDirections); n > 0 {
		a.logger.Info().Strs("objective_ids", report.ClosedDirections).Msg("方向已关闭")
	}
	if n := len(report.WithdrawnActions); n > 0 {
		a.logger.Info().Strs("action_ids", report.WithdrawnActions).Msg("所属方向已关闭，未做完的动作已收回")
	}
	if len(report.AddedActions) > 0 {
		a.logger.Info().Strs("action_ids", report.AddedActions).Msg("新 Action 已落图")
	}
	if len(report.ClosedLeads) > 0 {
		a.logger.Info().Strs("lead_ids", report.ClosedLeads).Msg("线索已关闭")
	}
	return len(report.AddedObjectives) > 0 || len(report.ClosedDirections) > 0 ||
		len(report.AddedActions) > 0 || len(report.ClosedLeads) > 0, nil
}

// admitActions 过滤规划提案：指令级字面去重（见 admit）——空指令不可执行，与图上既有
// 动作（已中止的除外）或本批更早提案 instruction 字面一致的是复读，两者都跳过（语义
// 去重靠规划者看得到的已做、在途动作与待验证、已证伪的假设）。动作挂在它所属的目标下
// （声明的方向，没声明的根目标）、溯源边 result → action 随动作落图（见 RevisePlan）。
func (a *Agent) admitActions(ctx context.Context, actions []explorationgraph.ActionDraft) []explorationgraph.ActionDraft {
	if len(actions) == 0 {
		return nil
	}
	known, err := a.knownInstructions(ctx)
	if err != nil {
		a.logger.Warn().Err(err).Msg("读取既有动作指令失败（跳过去重，直接写入）")
		known = map[string]bool{}
	}

	admitted := make([]explorationgraph.ActionDraft, 0, len(actions))
	for _, draft := range actions {
		var c struct {
			Instruction string `json:"instruction"`
		}
		_ = json.Unmarshal(draft.Node.Content, &c)
		if _, ok := admit(known, c.Instruction); !ok {
			// 它认领的线索随之落空：本轮没有人跟进，下一轮仍在待深挖里——带着认领的被拦下要看得见
			event := a.logger.Info().Str("instruction", c.Instruction)
			if len(draft.Pursues) > 0 {
				event = a.logger.Warn().Str("instruction", c.Instruction).Strs("pursues", draft.Pursues)
			}
			event.Msg("提案为空或与既有动作指令重复，跳过")
			continue
		}
		admitted = append(admitted, draft)
	}
	return admitted
}

// knownInstructions 汇总图上动作的 instruction（去首尾空白后的字面去重集），已中止的除外。
func (a *Agent) knownInstructions(ctx context.Context) (map[string]bool, error) {
	all, err := a.graph.ListNodesByKind(ctx, a.taskID, core.KindAction)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(all))
	for _, action := range all {
		// 已中止的动作没做完、也不含对错判断：按当前目标重提同一指令是正当的。
		if action.State != nil && *action.State == explorationgraph.StateAborted {
			continue
		}
		var c struct {
			Instruction string `json:"instruction"`
		}
		if json.Unmarshal(action.Content, &c) == nil {
			if instruction := strings.TrimSpace(c.Instruction); instruction != "" {
				set[instruction] = true
			}
		}
	}
	return set, nil
}

// liveReplanReasons 取出仍然成立的重规划请求的理由。带着所见图面的请求，在此期间目标被
// 改写、出现了新的派生目标或新结果，判断的前提已经变了，作废并记日志——发起方周期运行，
// 问题仍在会再次提出，作废的代价至多一个周期；照旧执行则会按过时的判断推翻规划者此后
// 的结论。新增的动作不使请求作废：团队原地打转时动作照样增长，那正是请求要纠正的局面。
// 读不到当前图面时保守保留全部请求。
func (a *Agent) liveReplanReasons(ctx context.Context, requests []replanRequest) []string {
	if len(requests) == 0 {
		return nil
	}
	_, now, err := a.planningBasis(ctx)
	if err != nil && ctx.Err() == nil { // 本轮被停掉时的取消不是读图的失败
		a.logger.Warn().Err(err).Msg("读取图面失败，重规划请求全部保留")
	}
	reasons := make([]string, 0, len(requests))
	for _, r := range requests {
		if err == nil && r.seen != nil && premiseChanged(*r.seen, now) {
			a.logger.Info().Str("reason", r.reason).Msg("重规划请求作废：发起后图面已有实质进展，判断前提已变")
			continue
		}
		reasons = append(reasons, r.reason)
	}
	return reasons
}

// premiseChanged 判断两个图面之间是否有实质进展：目标改写、新的派生目标、新结果。
func premiseChanged(seen, now explorationgraph.Surface) bool {
	return seen.Goal != now.Goal || seen.Objectives != now.Objectives || seen.Results != now.Results
}
