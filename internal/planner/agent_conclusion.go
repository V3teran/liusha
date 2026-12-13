package planner

import "github.com/V3teran/liusha/internal/explorationgraph"

// conclusion 是规划者对某个图面「本轮不再新增动作」的结论，在图面不变时复用，避免对
// 同一局面反复付费求解——反复求解既浪费，也会让结论在同一事实上来回翻转。
//
// 两种结论的失效口径不同：
//   - 收尾针对「任务还要不要继续」：只有任务目标被改写，或图上出现了收尾时没有的工作与
//     发现（新目标、新动作、新结果、新线索）才失效。收回的动作留下的观察与验证结论是收尾时
//     已放弃的那部分探索的余波，不重开规划；被收回的动作在跟进的线索重新开着，那是规划者
//     必须再交代的事，由收敛判定发现并清掉结论（见 handleNoActions）；
//   - 等待（继续但本轮没有新动作）针对「当前图面上还能做什么」：图面任何进展（动作
//     结束、新观察、新的验证结论、新结果）都使它失效。
type conclusion struct {
	stop bool
	view explorationgraph.Surface
}

// holds 判断结论对当前图面是否仍然成立（nil 表示没有结论）。
// 收尾结论与等待结论共用 Surface 的三个命名谓词：与 unseenProgress 同一口径。
func (c *conclusion) holds(now explorationgraph.Surface) bool {
	if c == nil {
		return false
	}
	if !c.stop {
		// 等待结论：图面任何变化都使它失效
		return c.view == now
	}
	// 收尾结论：前提变了、有新工作（新动作/新线索）或有新依据（新结果/新方向）时失效
	return !now.PremiseChanged(c.view) && !now.HasNewWork(c.view) && !now.HasNewEvidence(c.view)
}

// 收尾的结论另有一条失效的路：被收回的动作在跟进的线索重新开着，图面计数没变，但那是规划者
// 必须再交代的事——由收敛判定发现并清掉结论（见 handleNoActions 与 TaskStats.AwaitsPlanner），
// 不在这里用计数比。
