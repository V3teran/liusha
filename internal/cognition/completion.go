// Package cognition 实现认知循环：四 Agent（planner/executor/evaluator/monitor）
// 的装配与驱动（loop.go）、启停生命周期（lifecycle.go）、任务行监视（task_watch.go）、
// 工具遥测（telemetry.go）与完成检测（本文件）。
package cognition

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// CompletionDetector 判定一次 run 何时结束。按优先级：
//  1. 外部叫停（任务被停止、暂停，本 run 被回收，共用此通道）
//  2. 规划者宣告收敛（Converge，直接调用）
//  3. 规划者判定只剩等人批准的事（Park，直接调用）：本轮运行停驻
//  4. 动作预算用尽（执行过的动作数达到上限；0 = 不限）——待批准的事不再等，随任务结束收回
//
// 另有两条旁路立即结束：agent 致命失败（Fail）与 run 被打断（ctx 取消）。动作预算
// 与报告统计都从图上计数，不依赖事件总线。
type CompletionDetector struct {
	taskID string
	graph  *explorationgraph.Store
	logger zerolog.Logger

	maxActions    int           // 动作预算（0 = 不限）
	checkInterval time.Duration // 兜底检查间隔

	startTime time.Time
	// abortReason 非 nil 即已被外部叫停，指向叫停的原因。标志与原因必须是同一个原子值：
	// 拆成「先置标志、后存原因」两步时，并发的兜底检查会落在两步之间，看到已中止却
	// 读不到原因，回落兜底值把调用方原因吞掉。
	abortReason atomic.Pointer[StopReason]
	// converged 非 nil 即规划者已宣告收敛（无新方向且图上无未完结工作）。
	converged atomic.Pointer[convergence]
	// parked 非 nil 即规划者判定图上只剩等人批准的事，指向原因。
	parked atomic.Pointer[string]
	// wake 让控制信号（收敛）立即触发完成判定，不等定时兜底检查。
	wake chan struct{}

	completionCh chan Result
}

// convergence 是规划者的一次收敛宣告：原因与所依据的目标。
type convergence struct {
	note  string
	basis explorationgraph.GoalBasis
}

// Result 是一次 run 的结局与图统计。
type Result struct {
	Actions    int        // 执行过的动作数
	Results    int        // 坐实的结果数
	StopReason StopReason // 停止原因
	Duration   time.Duration
	Err        error // 致命失败（StopReasonAgentFailed）的原因；其余停止为 nil
	// GoalBasis 是收敛所依据的目标，Note 是规划者对这次收敛的说明（都只在 StopReasonConverged 时有值）。
	GoalBasis explorationgraph.GoalBasis
	Note      string
}

// Config 配置 CompletionDetector
type Config struct {
	TaskID        string
	Graph         *explorationgraph.Store
	Logger        zerolog.Logger
	MaxActions    int           // 动作预算（0 = 不限）
	CheckInterval time.Duration // 默认 5s
}

// NewCompletionDetector 创建完成检测器
func NewCompletionDetector(cfg Config) *CompletionDetector {
	if cfg.MaxActions < 0 {
		cfg.MaxActions = 0
	}
	if cfg.CheckInterval == 0 {
		cfg.CheckInterval = 5 * time.Second
	}
	return &CompletionDetector{
		taskID:        cfg.TaskID,
		graph:         cfg.Graph,
		logger:        cfg.Logger.With().Str("component", "completion_detector").Logger(),
		maxActions:    cfg.MaxActions,
		checkInterval: cfg.CheckInterval,
		startTime:     time.Now(),
		wake:          make(chan struct{}, 1),
		completionCh:  make(chan Result, 1),
	}
}

// Start 启动完成检测（阻塞直到本 run 结束）
func (d *CompletionDetector) Start(ctx context.Context) Result {
	d.logger.Info().Int("max_actions", d.maxActions).Msg("完成检测器启动")

	ticker := time.NewTicker(d.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// 外部叫停与 ctx 取消同时到来（任务刚被停止或暂停，run 超时或停机也到了）：叫停优先，
			// 与 checkCompletion 同一口径——报成「被打断」的话，runner 会按停机让恢复监控续跑一个
			// 已经停止或暂停的任务
			if result, aborted := d.aborted(); aborted {
				return result
			}
			return d.makeResult(StopReasonCancelled)

		case result := <-d.completionCh:
			return result

		case <-d.wake:
			if result, done := d.checkCompletion(); done {
				return result
			}

		case <-ticker.C:
			if result, done := d.checkCompletion(); done {
				return result
			}
		}
	}
}

// aborted 报告本 run 是否已被外部叫停，叫停了就带着叫停的原因。原因由叫停方给（任务行监视的
// 停止原因常量），没有回退值：回退成一个谁都不认识的原因，runner 的收尾分流只会落进默认分支。
func (d *CompletionDetector) aborted() (Result, bool) {
	r := d.abortReason.Load()
	if r == nil {
		return Result{}, false
	}
	return d.makeResult(*r), true
}

// checkCompletion 检查是否满足完成条件
func (d *CompletionDetector) checkCompletion() (Result, bool) {
	// 1. 外部叫停（任务被停止、暂停，本 run 被回收，共用此通道，优先级最高）
	if result, aborted := d.aborted(); aborted {
		return result, true
	}

	// 2. 任务收敛（规划者宣告）
	if c := d.converged.Load(); c != nil {
		d.logger.Info().Str("note", c.note).Msg("任务收敛")
		res := d.makeResult(StopReasonConverged)
		res.GoalBasis, res.Note = c.basis, c.note
		return res, true
	}

	// 3. 停驻（规划者判定只剩等人批准的事）：本轮运行结束，任务保持进行中，人的决定再唤醒
	if p := d.parked.Load(); p != nil {
		d.logger.Info().Str("reason", *p).Msg("只剩等人批准的事，本轮运行停驻")
		return d.makeResult(StopReasonAwaitingApproval), true
	}

	// 4. 动作预算：执行者在派发处封顶（不再认领新动作），检测器等已认领的执行中动作与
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
			return d.makeResult(StopReasonActionBudget), true
		}
	}
	return Result{}, false
}

// makeResult 构造报告：统计从图上读（run 被打断时 ctx 已取消，用独立短时 ctx）。
func (d *CompletionDetector) makeResult(stopWhy StopReason) Result {
	res := Result{StopReason: stopWhy, Duration: time.Since(d.startTime)}
	st, err := d.stats()
	if err != nil {
		d.logger.Warn().Err(err).Msg("统计任务图失败，报告统计为 0")
		return res
	}
	res.Actions, res.Results = st.ExecutedActions, st.Results
	return res
}

func (d *CompletionDetector) stats() (explorationgraph.TaskStats, error) {
	if d.graph == nil {
		return explorationgraph.TaskStats{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return d.graph.Stats(ctx, d.taskID)
}

// StopReason 是一次 run 停下来的原因：取值只有本包定义的这几个，收尾按它分流（runner 的
// classifyRunExit 逐个列出，没列到的按出错收尾，新增原因时须在那里给出去向）。
type StopReason string

// StopReasonCancelled 是 run 被打断（handler ctx 取消：停机、租约丢失、run 超时）的停止原因。
const StopReasonCancelled StopReason = "context_cancelled"

// StopReasonActionBudget 是动作预算用尽的停止原因。
const StopReasonActionBudget StopReason = "action_budget_reached"

// StopReasonConverged 是规划者宣告收敛（不再排动作，图上什么都不剩）的停止原因。
const StopReasonConverged StopReason = "task_converged"

// Converge 由规划者在「不再排动作，图上什么都不剩」时直接调用，带上它对这次收敛的说明（成为
// 任务的结束说明）与收敛所依据的目标。收敛决定任务结束，是控制信号：直接调用不会丢失，事件
// 总线满即丢弃的语义不适合它。
func (d *CompletionDetector) Converge(note string, basis explorationgraph.GoalBasis) {
	d.converged.Store(&convergence{note: note, basis: basis})
	d.nudge()
}

// StopReasonAwaitingApproval 是本轮运行停驻的停止原因：图上只剩等人批准的事（待批准的动作或
// 假设），智能体无事可做。任务保持进行中，恢复监控不重投，人的决定再唤醒它。
const StopReasonAwaitingApproval StopReason = "awaiting_approval"

// Park 由规划者在「没有新动作、图上只剩等人批准的事」时直接调用：结束本轮运行。
func (d *CompletionDetector) Park(reason string) {
	d.parked.Store(&reason)
	d.nudge()
}

// nudge 唤醒检测循环立即判定（已有待处理的唤醒时不重复）。
func (d *CompletionDetector) nudge() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// StopReasonAgentFailed 是 agent 致命失败（如模型配置错误）终结任务的停止原因。
const StopReasonAgentFailed StopReason = "agent_failed"

// Fail 以致命错误终结检测循环（只取第一个：多个 agent 同因失败时不阻塞）。
func (d *CompletionDetector) Fail(err error) {
	res := d.makeResult(StopReasonAgentFailed)
	res.Err = err
	select {
	case d.completionCh <- res:
		d.logger.Error().Err(err).Msg("agent 致命失败，终止任务")
	default:
	}
}

// Abort 以给定原因中止本 run（暂停、停止、被回收），立即唤醒检测循环：中止优先于其它结局，
// 登记之后不得再等一个检查周期，让动作预算之类的结局在这段空当里抢先落定。
func (d *CompletionDetector) Abort(reason StopReason) {
	d.abortReason.Store(&reason)
	d.logger.Info().Str("reason", string(reason)).Msg("本 run 被叫停")
	d.nudge()
}
