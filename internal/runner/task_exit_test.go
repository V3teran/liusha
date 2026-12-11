package runner

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/V3teran/liusha/internal/cognition"
)

// TestClassifyRunExit 锁定 run 结束后的收尾分流。重点是进程停机：asynq 停机超时后把
// 消息推回队列并取消 handler ctx——这是中断而非终止，任务必须保持进行中由恢复监控续跑。
// 此前它与外部终止同口径落 aborted：硬杀的任务能自动续跑，优雅停机（发版的常态）反而
// 把所有运行中任务永久终结。
func TestClassifyRunExit(t *testing.T) {
	cases := []struct {
		name       string
		ctxErr     error
		err        error
		stopReason cognition.StopReason
		want       runExit
	}{
		{"自然收敛", nil, nil, cognition.StopReasonConverged, runExitCompleted},
		{"动作预算用尽", nil, nil, cognition.StopReasonActionBudget, runExitCompleted},
		// 没登记去向的停止原因按出错收尾，不悄悄当成完成
		{"未登记的停止原因", nil, nil, "objective_completed", runExitFailed},
		// 用户停止时任务行已由停止方写成终态：run 收尾不再写任务行——停止后紧接着在对话里
		// 续接，任务已被重开，旧 run 迟到的收尾不得把它再终止一次。
		{"用户停止（任务行已终态）", nil, nil, cognition.StopReasonTerminated, runExitTerminated},
		{"run 超时（deadline）", context.DeadlineExceeded, nil, cognition.StopReasonCancelled, runExitTimedOut},
		{"暂停", nil, nil, cognition.StopReasonPaused, runExitPaused},
		// run 行已被恢复监控回收（后继 run 已接手任务）：run 行与任务行都不写，恰逢停机也一样
		{"被回收", nil, nil, cognition.StopReasonReclaimed, runExitReclaimed},
		{"被回收且恰逢停机", context.Canceled, nil, cognition.StopReasonReclaimed, runExitReclaimed},
		{"执行出错", nil, errors.New("agent 故障"), "", runExitFailed},
		{"进程停机：handler ctx 取消", context.Canceled, nil, cognition.StopReasonCancelled, runExitInterrupted},
		{"进程停机且循环带出取消错误", context.Canceled, fmt.Errorf("cognition: %w", context.Canceled), "", runExitInterrupted},
		{"停机与暂停同时发生：按暂停（任务同样不动）", context.Canceled, nil, cognition.StopReasonPaused, runExitPaused},
		// run 自身的截止时间到了，循环带着截止错误返回（初始化期间到期）：仍是超时，不是执行出错
		{"run 超时且循环带出截止错误", context.DeadlineExceeded, fmt.Errorf("初始化: %w", context.DeadlineExceeded), "", runExitTimedOut},
		// 用户停止之后恰逢 run 到期：任务行已由停止方写定，仍按停止处理（不再终止一次）
		{"用户停止且恰逢 run 到期", context.DeadlineExceeded, nil, cognition.StopReasonTerminated, runExitTerminated},
		// 只剩等人批准的事：本轮运行停驻，任务保持进行中，人的决定再唤醒
		{"停驻（只剩等人批准的事）", nil, nil, cognition.StopReasonAwaitingApproval, runExitParked},
		{"停驻恰逢停机：按中断", context.Canceled, nil, cognition.StopReasonAwaitingApproval, runExitInterrupted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyRunExit(tc.ctxErr, tc.err, tc.stopReason); got != tc.want {
				t.Fatalf("classifyRunExit(%v, %v, %q) = %v, want %v", tc.ctxErr, tc.err, tc.stopReason, got, tc.want)
			}
		})
	}
}
