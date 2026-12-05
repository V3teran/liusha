package explorationgraph

import (
	"context"
	"fmt"
)

// TaskStats 是任务图的计数摘要：run 结局日志的统计口径，也是动作预算的计数口径。
type TaskStats struct {
	ExecutedActions   int // 执行过的动作（被认领过即算，不论结局）
	OpenActions       int // 待执行的动作
	RunningActions    int // 仍在执行中的动作（预算用尽时要等它们跑完，不半途腰斩）
	AwaitingActions   int // 待批准的动作（等人决定，不由任何 run 持有）
	PendingHypotheses int // 仍在待验证的假设（预算用尽时要等它们验完，不留悬空假设）
	AwaitingClaims    int // 待批准的假设（复现配方等人批准，评估者不领取）
	Results           int // 坐实的结果
}

// OnlyAwaitingApproval 报告图上是否只剩等人批准的事：有待批准的动作或假设，且没有待执行、
// 执行中的动作，也没有待验证的假设。这时智能体无事可做，继续占着一轮运行只是空等——规划者
// 据此结束本轮运行（停驻），恢复监控据此不重投；人的决定再把任务唤醒。两处用同一个判定。
func (st TaskStats) OnlyAwaitingApproval() bool {
	return st.AwaitingActions+st.AwaitingClaims > 0 &&
		st.OpenActions == 0 && st.RunningActions == 0 && st.PendingHypotheses == 0
}

// Stats 统计任务图。从图上计数而不是累计事件：跨 run（暂停后继续、恢复重投）也
// 是同一个口径，不会因进程重启或事件丢失而失真。
func (s *Store) Stats(ctx context.Context, taskID string) (TaskStats, error) {
	nodes, err := s.ListNodesByTask(ctx, taskID, "")
	if err != nil {
		return TaskStats{}, fmt.Errorf("统计任务图: %w", err)
	}
	var st TaskStats
	for i := range nodes {
		n := &nodes[i]
		switch {
		case n.IsAction():
			if n.ClaimedBy() != "" {
				st.ExecutedActions++
			}
			if n.State == nil {
				continue
			}
			switch *n.State {
			case StateOpen:
				st.OpenActions++
			case StateRunning:
				st.RunningActions++
			case StateAwaitingApproval:
				st.AwaitingActions++
			}
		case n.HasVerificationStatus(VerificationPending):
			st.PendingHypotheses++
		case n.HasVerificationStatus(VerificationAwaitingApproval):
			st.AwaitingClaims++
		case n.IsResult():
			st.Results++
		}
	}
	return st, nil
}
