package planner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// planActions 规划主流程：有待执行动作则跳过 → 生成新 Action → 写图（零新增则走收敛判定）。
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
		a.reviews.observe(basis)
		// 理由进规划提示，模型据此修订策略
		outcome, err := a.planner.Plan(ctx, a.graph, a.taskID, PlanRequest{
			FunctionTools: a.functionTools, ReplanReasons: reasons, Objections: a.reviews.objections(),
			ActionBudget: a.actionBudget,
		})
		if err != nil {
			return fmt.Errorf("forced plan: %w", err)
		}
		a.logger.Info().Bool("wrap_up", outcome.WrapUp).Int("action_count", len(outcome.Actions)).Strs("reasons", reasons).Msg("强制重规划完成")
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

// planRound 是一轮常规规划：立方向、排动作、交代线索与方向（或者收尾），一次修订落图。
func (a *Agent) planRound(ctx context.Context) error {
	// 0. 动作预算已用尽时不再规划新动作：执行者已停止认领，等在途动作与待验证假设落定后由运行协调器收尾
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
	a.reviews.observe(basis)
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
//   - 收尾：见 wrapUp；
//   - 图面有了变化（立了方向、排了新动作、安排了线索的跟进，或关闭了线索与方向）：落图，
//     此前的结论随之作废，下一轮按新图面重新规划；
//   - 没有变化（「等待」）：规划期间图面任何进展（动作结束、新观察、新线索、新证伪、新结果、
//     新方向）都使本轮空决策过时，不据此判收敛，下一轮按新图面重新规划；图面未变才走收敛判定。
//
// 目标在规划期间被改写时返回 ErrGoalChanged，什么都不落。
func (a *Agent) applyOutcome(ctx context.Context, basis explorationgraph.GoalBasis, view explorationgraph.Surface, outcome PlanOutcome, trigger string) error {
	a.reviews.observe(basis) // 复核的结论按结论所依据的目标记账（规划开始时已同步过的，这里不变）
	if outcome.WrapUp {
		return a.wrapUp(ctx, basis, view, outcome, trigger)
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

// wrapUp 落定一次收尾提议：规划期间若图上长出了规划者没见过的新结果、新方向或新线索，这版收尾
// 已过时，什么都不落，下一轮按新图面重判；否则交复核方审看（见 reviewClosings）——退回则什么
// 都不落，异议标在条目上，下一轮重新规划；通过则关闭线索与方向、收回规划者排出还没做完的动作，
// 同一次修订落图（以 basis 为前置），记下结论，走收敛判定——余下的只有用户指派的动作、待验证
// 假设，落定后即收敛。
//
// 修订带「所见图面」前提：复核期间若图面已超出规划者所见的快照，整体作废，下一轮
// 按新图面重判。收尾说明随修订在同一事务写入根目标节点，续跑的 run 据此还原说明。
func (a *Agent) wrapUp(ctx context.Context, basis explorationgraph.GoalBasis, view explorationgraph.Surface, outcome PlanOutcome, trigger string) error {
	unseen, err := a.unseenProgress(ctx, view, true)
	if err != nil {
		return err
	}
	if unseen {
		a.conclusion = nil
		return nil
	}
	approved, err := a.reviewClosings(ctx, &outcome)
	if err != nil {
		return err
	}
	if !approved {
		a.conclusion = nil
		return nil
	}
	objection := a.reviews.wrapUpObjection()
	reason := strings.TrimSpace(outcome.Reasoning)
	report, err := a.graph.RevisePlan(ctx, a.taskID, explorationgraph.PlanRevision{
		Basis: basis, WrapUp: true, WrapUpReason: wrapUpReason,
		WrapUpNote:       explorationgraph.WrapUpNote(reason, objection), // 与收尾同一事务记在根目标上
		SurfaceAt:        &view,                                          // 图面前提由数据库在同一事务里核对
		ClosedDirections: outcome.ClosedDirections, ClosedLeads: outcome.ClosedLeads,
		Corrections: outcome.Corrections, // 收尾时认定的事实更正同样落图：账上的依据要是对的
	})
	a.logRejected(report)
	if err != nil {
		if errors.Is(err, explorationgraph.ErrGoalChanged) {
			// 复核期间图面有了新依据或新工作：本次收尾作废，下一轮重判
			a.conclusion = nil
			a.logger.Info().Msg("收尾修订期间图面已更新，本次收尾作废，下一轮按新图面重判")
			return nil
		}
		return fmt.Errorf("收尾: %w", err)
	}
	a.reviews.settle(report)
	a.logger.Info().Str("trigger", trigger).Strs("withdrawn", report.WithdrawnActions).
		Strs("leads_closed", report.ClosedLeads).Strs("directions_closed", report.ClosedDirections).
		Strs("facts_corrected", report.CorrectedFacts).
		Msg("规划者收尾：线索与方向已逐条关闭，未做完的规划动作已收回")
	a.conclusion = &conclusion{stop: true, view: view}
	// 收尾说明落在根目标上，落库即递增根目标版本：那是本方写入，不是外部改写。
	// 重新读一份依据再走收敛判定，别把自己的写误认成目标变化。
	fresh, gErr := a.graph.GoalBasis(ctx, a.taskID)
	if gErr != nil {
		return gErr
	}
	a.wrapUpReport = Idle{Basis: fresh, Note: reason, WrapUpObjection: objection}
	return a.handleNoActions(ctx, fresh, trigger)
}

// unseenProgress 报告规划期间图上是否长出了规划者没见过的进展。
// 使用 Surface 的三个命名谓词，与 conclusion.holds 同一口径：
//   - 前提变了（PremiseChanged）：返回 ErrGoalChanged，调用方立即按新目标重规划；
//   - 收尾（stop=true）：出现新依据（HasNewEvidence）或新工作（HasNewWork）时不落定；
//   - 等待（stop=false）：图面任何变化都让旧结论过时，须下一轮按新图面重规划。
func (a *Agent) unseenProgress(ctx context.Context, view explorationgraph.Surface, stop bool) (bool, error) {
	_, now, err := a.planningBasis(ctx)
	if err != nil {
		return false, fmt.Errorf("核对规划期间的进展: %w", err)
	}
	if now.PremiseChanged(view) {
		return false, explorationgraph.ErrGoalChanged
	}
	if stop {
		if now.HasNewEvidence(view) || now.HasNewWork(view) {
			a.logger.Info().
				Int("results", now.Results-view.Results).
				Int("objectives", now.Objectives-view.Objectives).
				Int("leads", now.Leads-view.Leads).
				Int("actions", now.Actions-view.Actions).
				Msg("规划期间图上有了新依据或新工作，收尾不据此落定，下一轮按新图面重判")
			return true, nil
		}
		return false, nil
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

// wrapUpReason 是规划者收尾时收回动作所记的原因。
const wrapUpReason = "规划者已收尾，收回未做完的规划动作"

// applyPlan 把规划结论以 basis 为前置原子落图，返回图面是否因此有了变化——立了方向、新增了
// 动作、安排了线索的跟进、关闭了线索与方向，或更正了事实。什么都没有落，与「没有提案」是
// 同一局面，由调用方走无动作处理。重复的提案在规划时已经剔除（见 Engine.admitActions）。目标在
// 规划期间被改写时返回 ErrGoalChanged，什么都不落。
//
// 规划者在这里关闭了被复核方异议过的条目，就是对异议的回应：先交复核方再看一次（不挡落图），
// 结论随关闭落图；被推进的条目，结论撤掉（见 reviewClosings）。
func (a *Agent) applyPlan(ctx context.Context, basis explorationgraph.GoalBasis, outcome PlanOutcome) (bool, error) {
	if _, err := a.reviewClosings(ctx, &outcome); err != nil {
		return false, err
	}
	rev := explorationgraph.PlanRevision{
		Basis: basis, AddedObjectives: outcome.AddedObjectives, ClosedDirections: outcome.ClosedDirections,
		AddedActions: outcome.Actions, ClosedLeads: outcome.ClosedLeads, Corrections: outcome.Corrections,
	}
	if rev.IsEmpty() {
		return false, nil
	}
	report, err := a.graph.RevisePlan(ctx, a.taskID, rev)
	a.logRejected(report)
	if err != nil {
		return false, fmt.Errorf("写入规划修订: %w", err)
	}
	a.reviews.settle(report)
	a.recordAdoptions(ctx, report.AddedActions, outcome.Adoptions)
	if len(report.AddedActions)+len(report.AddedObjectives) > 0 {
		a.wrapUpReport = Idle{}
	}
	for _, id := range report.AddedActions {
		a.eventBus.PublishActionProposed(a.taskID, id)
	}
	if len(report.AddedObjectives) > 0 {
		a.logger.Info().Strs("objective_ids", report.AddedObjectives).Msg("新方向已落图")
	}
	if len(report.ClosedDirections) > 0 {
		a.logger.Info().Strs("objective_ids", report.ClosedDirections).Msg("方向已关闭")
	}
	if len(report.WithdrawnActions) > 0 {
		a.logger.Info().Strs("action_ids", report.WithdrawnActions).Msg("所属方向已关闭，未做完的动作已收回")
	}
	if len(report.AddedActions) > 0 {
		a.logger.Info().Strs("action_ids", report.AddedActions).Msg("新 Action 已落图")
	}
	if len(report.ClosedLeads) > 0 {
		a.logger.Info().Strs("lead_ids", report.ClosedLeads).Msg("线索已关闭")
	}
	if len(report.CorrectedFacts) > 0 {
		a.logger.Info().Strs("fact_ids", report.CorrectedFacts).Msg("事实已更正，其上的线索随之关闭")
	}
	return len(report.AddedObjectives) > 0 || len(report.ClosedDirections) > 0 ||
		len(report.AddedActions) > 0 || len(report.ClosedLeads) > 0 || len(report.CorrectedFacts) > 0, nil
}

// recordAdoptions 记下落图的动作用到了哪些知识（见 RecordAdoption）：没落图的动作（被当作重复
// 拦下的）不记。记不上只记日志。
func (a *Agent) recordAdoptions(ctx context.Context, landed []string, adoptions []Adoption) {
	if a.recordAdoption == nil || len(adoptions) == 0 {
		return
	}
	onGraph := make(map[string]bool, len(landed))
	for _, id := range landed {
		onGraph[id] = true
	}
	for _, ad := range adoptions {
		if !onGraph[ad.ActionID] {
			continue
		}
		if err := a.recordAdoption(ctx, a.taskID, ad.ActionID, ad.EntryCode, ad.Snapshot); err != nil {
			a.logger.Warn().Err(err).Str("action_id", ad.ActionID).Str("entry", ad.EntryCode).Msg("采用回执没有记上")
		}
	}
}

// logRejected 记下修订剔除的无效引用。
func (a *Agent) logRejected(report explorationgraph.RevisionReport) {
	for _, r := range report.Rejected {
		a.logger.Warn().Str("field", string(r.Field)).Str("ref", r.ID).Str("reason", r.Reason).Msg("规划提案剔除无效引用")
	}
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
