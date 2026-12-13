package explorationgraph

import (
	"context"
	"fmt"
	"slices"

	"github.com/V3teran/liusha/internal/framework/core"
)

// TaskStats 是任务图的计数摘要：run 结局日志的统计口径、动作预算的计数口径，也是「还剩什么」
// 的唯一判定口径（见 Outstanding、OnlyAwaitingApproval）。
type TaskStats struct {
	ExecutedActions    int // 执行过的动作（被认领过即算，不论结局）
	OpenActions        int // 待执行的动作
	RunningActions     int // 仍在执行中的动作（预算用尽时要等它们跑完，不半途腰斩）
	AwaitingActions    int // 待批准的动作（等人决定，不由任何 run 持有）
	PendingHypotheses  int // 仍在待验证的假设（预算用尽时要等它们验完，不留悬空假设）
	AwaitingHypotheses int // 待批准的假设（验证要做的一次调用被拦下、挂起等人决定，评估者不领取）
	Results            int // 坐实的结果

	// PendingLeads 是待深挖的线索（开着、没有在办的动作在跟进，口径同 Lead.Pending）；
	// IdleDirections 是闲着的方向（开着、名下没有在办的动作，口径同 Direction.InFlight）。两者都在等规划者交代——推进或
	// 关闭——没有别的角色会替它们做什么。
	PendingLeads   int
	IdleDirections int
}

// Outstanding 报告图上还剩什么没有落定（空串 = 什么都不剩，可以收敛）：
//   - 非终态动作（待执行、执行中、待批准）：在途执行会产出新观察，待批准的等人决定；
//   - 待验证与待批准的假设：带着积压收敛会留下永久悬空的假设；
//   - 待深挖的线索与闲着的方向：规划者还没有交代它们。
//
// 坐实的结果不是未落定的工作：规划者每轮都看得到全部结果，立不立新方向在那一轮决定。
func (st TaskStats) Outstanding() string {
	switch {
	case st.OpenActions+st.RunningActions+st.AwaitingActions > 0:
		return "在途、待执行或待批准的动作"
	case st.PendingHypotheses+st.AwaitingHypotheses > 0:
		return "待验证或待批准的假设"
	case st.PendingLeads > 0:
		return "待深挖的线索"
	case st.IdleDirections > 0:
		return "没有交代的方向"
	}
	return ""
}

// Advancing 报告图上有没有别的角色此刻就会推进的工作：待执行与执行中的动作（执行者）、待验证
// 的假设（评估者）。等人批准的不算——它要等人，不会自己让图面变化。
func (st TaskStats) Advancing() bool {
	return st.OpenActions+st.RunningActions+st.PendingHypotheses > 0
}

// AwaitsPlanner 报告规划者是不是此刻唯一能让任务往前走的角色：有待深挖的线索或闲着的方向，
// 而没有别的角色在推进的工作（见 Advancing）。这时图面不会自己变化，规划者必须把它们交代掉——
// 推进或关闭，或者收尾——不能留待，也不能复用「等待」或「收尾」的旧结论。
func (st TaskStats) AwaitsPlanner() bool {
	return st.PendingLeads+st.IdleDirections > 0 && !st.Advancing()
}

// OnlyAwaitingApproval 报告图上是否只剩等人批准的事：有待批准的动作或假设，此外什么都不剩——
// 没有别的角色在推进的工作，也没有等规划者交代的线索与方向。这时智能体无事可做，继续占着一轮
// 运行只是空等——指挥者据此结束本轮运行（停驻），守夜者据此不重投；人的决定再把任务唤醒。
// 两处用同一个判定。还有线索或方向没交代时不停驻：那是规划者现在就能做的事。
func (st TaskStats) OnlyAwaitingApproval() bool {
	return st.AwaitingActions+st.AwaitingHypotheses > 0 && !st.Advancing() &&
		st.PendingLeads == 0 && st.IdleDirections == 0
}

// Stats 统计任务图。从图上计数而不是累计事件：跨 run（暂停后继续、恢复重投）也
// 是同一个口径，不会因进程重启或事件丢失而失真。线索与方向的处境由图结构推导（与
// OpenLeads、OpenDirections 同一口径）。
func (s *Store) Stats(ctx context.Context, taskID string) (TaskStats, error) {
	nodes, err := s.ListNodesByTask(ctx, taskID, "")
	if err != nil {
		return TaskStats{}, fmt.Errorf("统计任务图: %w", err)
	}
	var st TaskStats
	var objectives, actions, observations []Node
	for i := range nodes {
		n := &nodes[i]
		switch {
		case n.IsAction():
			actions = append(actions, *n)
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
		case n.IsObservation():
			observations = append(observations, *n)
			switch {
			case n.HasVerificationStatus(VerificationPending),
				n.HasVerificationStatus(VerificationVerifying):
				// verifying 是评估者已领走、正在验证的假设：指挥者等它落定，
				// 不能在判定进行中按「无在途假设」提前收尾。
				st.PendingHypotheses++
			case n.HasVerificationStatus(VerificationAwaitingApproval):
				st.AwaitingHypotheses++
			}
		case n.IsResult():
			st.Results++
		case n.Kind == core.KindObjective:
			objectives = append(objectives, *n)
		}
	}
	directions := directionsOf(objectives)
	if len(directions) == 0 && !slices.ContainsFunc(observations, func(n Node) bool { return n.IsLead() }) {
		return st, nil
	}
	edges, err := s.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return TaskStats{}, fmt.Errorf("统计任务图: %w", err)
	}
	leads := deriveLeads(observations, actions, edges)
	for _, lead := range leads {
		if lead.Pending() {
			st.PendingLeads++
		}
	}
	index := newDirectionIndex(directions, actions, observations, edges)
	for i := range directions {
		directions[i].situate(i, actions, observations, leads, index)
		if directions[i].Open() && directions[i].InFlight == 0 {
			st.IdleDirections++
		}
	}
	return st, nil
}
