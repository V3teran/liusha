// Package executor 定义执行层的核心接口。
package executor

import (
	"context"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// ActionExecutor 执行单个 Action：观察落图，返回产出档（domain-agnostic）。
// executor.Agent 事件循环经它把图上的 open 动作交给具体引擎（ReAct Engine）执行。
// 返回的 Outcome 是执行产出档（预算内完成 / 迭代预算耗尽），终态 CAS 由此分叉。
type ActionExecutor interface {
	Execute(ctx context.Context, action explorationgraph.Node) (Outcome, error)
}

// Outcome 是一次 Action 执行的产出档（与图终态一一对应：engine 判定，agent 落图）。
type Outcome string

const (
	// OutcomeDone 预算内正常收敛（含降级提取路径——那不是预算问题）。
	OutcomeDone Outcome = "completed"
	// OutcomeExhausted 迭代预算耗尽（ReAct 终态 max_iterations）：有产出但未收敛。
	// 与 failed（错误）语义区分——处置应当增预算或拆动作，而非原样重跑。
	OutcomeExhausted Outcome = "exhausted"
	// OutcomeFailed 执行者在终稿里自报没做成（输出契约 status=failed）：观察照常落图，
	// 动作按失败结束——它与执行出错同属故障，不是「做完了却没有新东西」。
	OutcomeFailed Outcome = "failed"
	// OutcomeSuspended 执行者要执行的调用须人批准，动作已转入待批准（落图在引擎里完成）：不结束动作，
	// 等人决定。
	OutcomeSuspended Outcome = "suspended"
	// OutcomeRejected 人连动作一起否决了这个动作上被拦下的调用：这一轮只为交回已经查明的事实（不装配
	// 工具），动作已以被人否决结束（落图在引擎里完成），这里不再结束。
	OutcomeRejected Outcome = "rejected"
)
