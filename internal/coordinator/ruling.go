// Package coordinator 是运行协调器：一轮认知循环的装配与驱动（loop.go）、启停生命周期（lifecycle.go）、
// 任务状态监视器（task_state_watcher.go）、工具遥测（telemetry.go），以及一轮运行的结局裁定（本文件）。
// 一轮怎么结束只在这里裁定：智能体只报告各自那一侧的事实，不下结局。
package coordinator

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/planner"
)

// RunCoordinator 裁定一轮运行何时结束、以什么结局结束。按优先级：
//  1. 外部叫停（任务被停止、暂停，本 run 被回收，共用此通道）
//  2. 规划者报告没有新动作可排（Idle）：按图上的态势裁定——只剩等人批准的事即停驻，什么都
//     不剩即收敛，还有没落定的工作就继续等（规划者在那些工作落定后会再报告）
//  3. 动作预算用尽（执行过的动作数达到上限；0 = 不限）——待批准的事不再等，随任务结束收回
//
// 另有两条旁路立即结束：agent 致命失败（Fail）与 run 被打断（ctx 取消）。动作预算
// 与结局统计都从图上计数，不依赖事件总线。
type RunCoordinator struct {
	taskID string
	graph  *explorationgraph.Store
	logger zerolog.Logger

	maxActions    int           // 动作预算（0 = 不限）
	checkInterval time.Duration // 兜底检查间隔

	startTime time.Time
	// abortReason 非 nil 即已被外部叫停，指向叫停的原因。标志与原因必须是同一个原子值：
	// 拆成「先置标志、后存原因」两步时，并发的兜底检查会落在两步之间，看到已中止却
	// 读不到原因，回落兜底值把调用方原因吞掉。
	abortReason atomic.Pointer[RulingKind]
	// idle 非 nil 即规划者报告了没有新动作可排，等裁定；裁定为「继续等」时清掉。
	idle atomic.Pointer[planner.Idle]
	// wake 让控制信号（报告、叫停）立即触发裁定，不等定时兜底检查。
	wake chan struct{}

	completionCh chan Result
}

// Result 是一次 run 的结局与图统计。
type Result struct {
	Actions    int        // 执行过的动作数
	Results    int        // 坐实的结果数
	RulingKind RulingKind // 停止原因
	Duration   time.Duration
	Err        error // 致命失败（RulingAgentFailed）的原因；其余停止为 nil
	// GoalBasis 是收敛所依据的目标，Note 是这次收敛的说明（都只在 RulingConverged 时有值）。
	GoalBasis       explorationgraph.GoalBasis
	Note            string
	WrapUpObjection *string
}

// rulingConfig 配置运行协调器的裁定。
type rulingConfig struct {
	TaskID        string
	Graph         *explorationgraph.Store
	Logger        zerolog.Logger
	MaxActions    int           // 动作预算（0 = 不限）
	CheckInterval time.Duration // 默认 5s
}

// defaultConvergenceNote 是没有经过收尾就收敛时的结束说明。
const defaultConvergenceNote = "开着的线索与方向都已交代，余下的工作已落定"

func newRunCoordinator(cfg rulingConfig) *RunCoordinator {
	if cfg.MaxActions < 0 {
		cfg.MaxActions = 0
	}
	if cfg.CheckInterval == 0 {
		cfg.CheckInterval = 5 * time.Second
	}
	return &RunCoordinator{
		taskID:        cfg.TaskID,
		graph:         cfg.Graph,
		logger:        cfg.Logger.With().Str("component", "run_coordinator").Logger(),
		maxActions:    cfg.MaxActions,
		checkInterval: cfg.CheckInterval,
		startTime:     time.Now(),
		wake:          make(chan struct{}, 1),
		completionCh:  make(chan Result, 1),
	}
}

// Start 开始裁定（阻塞直到本 run 结束）。
func (d *RunCoordinator) Start(ctx context.Context) Result {
	d.logger.Info().Int("max_actions", d.maxActions).Msg("运行协调器开始裁定")

	ticker := time.NewTicker(d.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// 外部叫停与 ctx 取消同时到来（任务刚被停止或暂停，run 超时或停机也到了）：叫停优先，
			// 与 rule 同一口径——报成「被打断」的话，runner 会按停机让运行恢复器续跑一个已经停止或
			// 暂停的任务
			if result, aborted := d.aborted(); aborted {
				return result
			}
			return d.makeResult(RulingCancelled)

		case result := <-d.completionCh:
			return result

		case <-d.wake:
			if result, done := d.rule(); done {
				return result
			}

		case <-ticker.C:
			if result, done := d.rule(); done {
				return result
			}
		}
	}
}

// aborted 报告本 run 是否已被外部叫停，叫停了就带着叫停的原因。原因由叫停方给（任务状态监视器的
// 停止原因常量），没有回退值：回退成一个谁都不认识的原因，runner 的收尾分流只会落进默认分支。
func (d *RunCoordinator) aborted() (Result, bool) {
	r := d.abortReason.Load()
	if r == nil {
		return Result{}, false
	}
	return d.makeResult(*r), true
}

// rule 按优先级裁定本 run 是否到了结局。
func (d *RunCoordinator) rule() (Result, bool) {
	// 1. 外部叫停（任务被停止、暂停，本 run 被回收，共用此通道，优先级最高）
	if result, aborted := d.aborted(); aborted {
		return result, true
	}

	// 2. 规划者报告没有新动作可排
	if idle := d.idle.Load(); idle != nil {
		if result, done := d.ruleIdle(idle); done {
			return result, true
		}
	}

	// 3. 动作预算：执行者在派发处封顶（不再认领新动作），这里等已认领的执行中动作与
	//    待验证假设全部落定后再按预算收尾——否则最后一批刚开跑的动作会被半途腰斩，已上报
	//    的假设也会在任务 completed 后永久悬空。
	if d.maxActions > 0 {
		st, err := d.stats()
		if err != nil {
			d.logger.Warn().Err(err).Msg("统计动作数失败，本轮不判预算")
			return Result{}, false
		}
		if st.ExecutedActions >= d.maxActions {
			if st.RunningActions > 0 || st.PendingHypotheses > 0 {
				d.logger.Debug().
					Int("actions", st.ExecutedActions).
					Int("max_actions", d.maxActions).
					Int("running", st.RunningActions).
					Int("pending_hypotheses", st.PendingHypotheses).
					Msg("动作预算已达上限，等待在途动作与待验证假设落定")
				return Result{}, false
			}
			d.logger.Info().Int("actions", st.ExecutedActions).Int("max_actions", d.maxActions).Msg("动作预算用尽且在途工作已落定")
			return d.makeResult(RulingActionBudget), true
		}
	}
	return Result{}, false
}

// ruleIdle 裁定规划者「没有新动作可排」的报告：
//   - 图上只剩等人批准的事：停驻——智能体无事可做，在运行里空等只会被运行恢复器当成停摆反复重投；
//     任务保持进行中，人的决定再唤醒它。
//   - 还有没落定的工作（在途的动作、待验证的假设……）：继续等，清掉报告——那些工作落定后图面
//     变化，规划者会重新规划、再报告。「本轮无新计划」≠「任务收敛」，据此收敛会掐断在途的执行、
//     判定与巡查。
//   - 什么都不剩：收敛，带上报告里的目标依据（任务落 completed 时以它为前置再核一次）。
//
// 读不到图面时保留报告、下次检查再裁（宁可多等一轮，不误终止任务）。
func (d *RunCoordinator) ruleIdle(idle *planner.Idle) (Result, bool) {
	st, err := d.stats()
	if err != nil {
		d.logger.Warn().Err(err).Msg("统计任务图失败，规划者的报告下次再裁")
		return Result{}, false
	}
	switch {
	case st.OnlyAwaitingApproval():
		d.logger.Info().Int("awaiting_actions", st.AwaitingActions).Int("awaiting_hypotheses", st.AwaitingHypotheses).
			Msg("没有新动作且只剩等人批准的事，本轮运行停驻")
		return d.makeResult(RulingAwaitingApproval), true
	case st.Outstanding() != "":
		d.idle.CompareAndSwap(idle, nil)
		d.logger.Info().Str("outstanding", st.Outstanding()).Msg("没有新动作，但图上还有没落定的事——等其落定，不收敛")
		return Result{}, false
	}
	note := idle.Note
	if note == "" {
		note = defaultConvergenceNote
	}
	d.logger.Info().Str("note", note).Msg("没有新动作且图上什么都不剩，任务收敛")
	res := d.makeResult(RulingConverged)
	res.GoalBasis, res.Note = idle.Basis, note
	res.WrapUpObjection = idle.WrapUpObjection
	return res, true
}

// makeResult 构造结局：统计从图上读（run 被打断时 ctx 已取消，用独立短时 ctx）。
func (d *RunCoordinator) makeResult(stopWhy RulingKind) Result {
	res := Result{RulingKind: stopWhy, Duration: time.Since(d.startTime)}
	st, err := d.stats()
	if err != nil {
		d.logger.Warn().Err(err).Msg("统计任务图失败，结局统计为 0")
		return res
	}
	res.Actions, res.Results = st.ExecutedActions, st.Results
	return res
}

func (d *RunCoordinator) stats() (explorationgraph.TaskStats, error) {
	if d.graph == nil {
		return explorationgraph.TaskStats{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return d.graph.Stats(ctx, d.taskID)
}

// RulingKind 是一次 run 停下来的原因：取值只有本包定义的这几个，收尾按它分流（runner 的
// classifyRunExit 逐个列出，没列到的按出错收尾，新增原因时须在那里给出去向）。
type RulingKind string

// RulingCancelled 是 run 被打断（handler ctx 取消：停机、租约丢失、run 超时）的停止原因。
const RulingCancelled RulingKind = "context_cancelled"

// RulingActionBudget 是动作预算用尽的停止原因。
const RulingActionBudget RulingKind = "action_budget_reached"

// RulingConverged 是收敛（规划者不再排动作，图上什么都不剩）的停止原因。
const RulingConverged RulingKind = "task_converged"

// RulingAwaitingApproval 是本轮运行停驻的停止原因：图上只剩等人批准的事（待批准的动作或
// 假设），智能体无事可做。任务保持进行中，运行恢复器不重投，人的决定再唤醒它。
const RulingAwaitingApproval RulingKind = "awaiting_approval"

// RulingAgentFailed 是 agent 致命失败（如模型配置错误）终结任务的停止原因。
const RulingAgentFailed RulingKind = "agent_failed"

// Idle 接收规划者「没有新动作可排」的报告（planner.AgentConfig.OnIdle）并立即裁定。报告是
// 控制信号：直接调用不会丢失，事件总线满即丢弃的语义不适合它。
func (d *RunCoordinator) Idle(report planner.Idle) {
	d.idle.Store(&report)
	d.nudge()
}

// nudge 唤醒裁定循环立即裁定（已有待处理的唤醒时不重复）。
func (d *RunCoordinator) nudge() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Fail 以致命错误结束本 run（只取第一个：多个 agent 同因失败时不阻塞）。
func (d *RunCoordinator) Fail(err error) {
	res := d.makeResult(RulingAgentFailed)
	res.Err = err
	select {
	case d.completionCh <- res:
		d.logger.Error().Err(err).Msg("agent 致命失败，终止任务")
	default:
	}
}

// Abort 以给定原因中止本 run（暂停、停止、被回收），立即唤醒裁定循环：中止优先于其它结局，
// 登记之后不得再等一个检查周期，让动作预算之类的结局在这段空当里抢先落定。
func (d *RunCoordinator) Abort(reason RulingKind) {
	d.abortReason.Store(&reason)
	d.logger.Info().Str("reason", string(reason)).Msg("本 run 被叫停")
	d.nudge()
}
