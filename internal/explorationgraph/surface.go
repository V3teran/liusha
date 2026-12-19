package explorationgraph

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/framework/core"
)

// Surface 是某一时刻所见的图面：依据的根目标版本与按类计数。节点只增不删、状态只进
// 不退，两个 Surface 相等即这段时间图面没有长出新内容。规划者据它复用「本轮不再新增
// 动作」的结论，也据它判断别处发来的重规划请求是否已经过时。
type Surface struct {
	Goal         int64 // 根目标版本：目标改写、任务状态迁移都会推进它
	Objectives   int
	Actions      int
	Settled      int // 已结束的动作
	Results      int
	Observations int
	Leads        int // 线索总数（只增不减：规划期间出现新线索时据此拦住过早停探）
	Refuted      int // 已证伪的假设
	Inconclusive int // 没被检验就出圈的假设
	Corrected    int // 被更正的事实：更正批注落图时图面对规划者而言就变了，结论缓存据此失效
}

// ── 三个命名判断：「图变了没有」的共用口径 ───────────────────────────────────
//
// 规划者在两处需要判断图面自某个基准以来是否出现了新内容：
//   - conclusion.holds：判断上一轮结论是否仍然成立；
//   - unseenProgress：判断规划期间图上是否出现了规划者没见过的进展。
//
// 两处用同一套谓词，口径一致：结论缓存与规划期间核对不再分别比不同字段。

// PremiseChanged 报告根目标版本是否改变：目标改写、状态迁移都会推进版本号，
// 以这份 Surface 所代表的快照为基准。
func (s Surface) PremiseChanged(before Surface) bool {
	return s.Goal != before.Goal
}

// HasNewWork 报告图上是否有规划者未见过的新工作：新增的动作（包括新认领的状态变化）
// 或新出现的线索——两者都是规划者应当处置的待定项目。
func (s Surface) HasNewWork(before Surface) bool {
	return s.Actions != before.Actions || s.Leads != before.Leads
}

// HasNewEvidence 报告图上是否有规划者未见过的新依据：新坐实的结果、新立的方向或新落的更正
// 批注，收尾时据此判断「是否还有新发现让收尾理由不再成立」。
func (s Surface) HasNewEvidence(before Surface) bool {
	return s.Results != before.Results || s.Objectives != before.Objectives || s.Corrected != before.Corrected
}

// Surface 读取任务图面。目标版本取自 basis 而不是另读一次：调用方据 basis 得出的结论
// 与这份图面同属一个时刻——两次读取之间目标恰好被改写时，结论不会被记到新目标名下。
func (s *Store) Surface(ctx context.Context, taskID string, basis GoalBasis) (Surface, error) {
	nodes, err := s.ListNodesByTask(ctx, taskID, "")
	if err != nil {
		return Surface{}, fmt.Errorf("读取图面: %w", err)
	}
	v := Surface{Goal: basis.Version}
	for i := range nodes {
		n := &nodes[i]
		switch {
		case n.IsAction():
			v.Actions++
			if n.State != nil && n.State.IsTerminal() {
				v.Settled++
			}
		case n.IsResult():
			v.Results++
		case n.IsObservation():
			v.Observations++
			if n.IsLead() {
				v.Leads++
			}
			if n.HasVerificationStatus(VerificationRefuted) {
				v.Refuted++
			}
			if n.HasVerificationStatus(VerificationInconclusive) {
				v.Inconclusive++
			}
			if n.IsCorrected() {
				v.Corrected++
			}
		case n.Kind == core.KindObjective:
			v.Objectives++
		}
	}
	return v, nil
}
