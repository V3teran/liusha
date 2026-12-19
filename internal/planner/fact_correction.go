package planner

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 事实的更正。事实写入即成立，但「写入时成立」不等于「此后一直成立」：身份失效、入口关闭之后，
// 旧事实若仍摆在规划者眼前当真用，据它排的动作白跑。执行者发现眼前的结果与某条前提不符时，在
// 观察上写下那条前提的文字（premise_overturned，摘要里标在事实行上）；指的是哪条事实、要不要
// 更正，由规划者对照认定，在输出的 corrections 里交代。更正落图是一次批注（见 explorationgraph
// 的 fact_correction.go）：旧值不删不改，被更正的事实退出规划的基底，它上面的线索按「前提已
// 证伪」关闭。

// factCorrections 是一份规划输出里成立的事实更正：落图的草案，与每条草案将落到的事实。
type factCorrections struct {
	drafts   []explorationgraph.FactCorrectionDraft // 落图的草案：模型给的引用，解析到图上之后
	resolved []explorationgraph.ResolvedCorrection  // 按当前图面核对成立的各条，带着它们将落到的事实
}

// empty 报告这份输出里有没有成立的事实更正。
func (c factCorrections) empty() bool { return len(c.drafts) == 0 }

// closes 报告一条线索是否随这些更正关闭：线索本身就是要被更正的事实。
func (c factCorrections) closes(leadID string) bool {
	return slices.ContainsFunc(c.resolved, func(r explorationgraph.ResolvedCorrection) bool {
		return slices.ContainsFunc(r.Facts, func(fact explorationgraph.Node) bool { return fact.ID == leadID })
	})
}

// resolveCorrections 解析一份规划输出里的事实更正，并按当前图面核对（与落图同一套规则，见
// explorationgraph.ResolveCorrections）：引用解析得到、核对成立的才留下。fact 认事实短号（F…）
// 或节点编号；by 是更正者，认事实短号或节点编号（已坐实的结果按「已坐实的结果」里的编号引用）。
// 不成立的逐条记日志后剔除——更正是规划者顺手做的事，一条不成立只剔除这一条，不让其余的跟着
// 作废，也不为此追问：它本要关闭的线索没有被关闭，照常要求交代。读图失败时同样全部不成立。
func (e *Engine) resolveCorrections(ctx context.Context, graph *explorationgraph.Store, taskID string, planCtx *PlanningContext, resp *PlanningResponse) factCorrections {
	if len(resp.Corrections) == 0 {
		return factCorrections{}
	}
	// 引用先认事实短号（摘要里列出的事实），否则是节点编号（经 graph_read 读到的事实、已坐实的结果）。
	ref := func(s string) (string, bool) {
		if i, ok := ordinalIndex(factPrefix, s); ok && i < len(planCtx.Facts) {
			return planCtx.Facts[i].ID, true
		}
		node, err := graph.NodeByRef(ctx, taskID, s)
		if err != nil {
			return "", false
		}
		return node.ID, true
	}
	var drafts []explorationgraph.FactCorrectionDraft
	for _, p := range resp.Corrections {
		factID, factOK := ref(p.Fact)
		byID, byOK := ref(p.By)
		switch {
		case !factOK:
			e.logger.Warn().Str("fact", p.Fact).Msg("事实更正被剔除：被更正的不是本任务的节点")
		case !byOK:
			e.logger.Warn().Str("by", p.By).Msg("事实更正被剔除：更正者不是本任务的节点")
		default:
			drafts = append(drafts, explorationgraph.FactCorrectionDraft{FactID: factID, ByObservationID: byID, Reason: strings.TrimSpace(p.Reason)})
		}
	}
	observations, err := graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		e.logger.Warn().Err(err).Msg("读取事实快照失败，本轮的事实更正不落图")
		return factCorrections{}
	}
	facts := make([]explorationgraph.Node, 0, len(observations))
	for _, n := range observations {
		if n.IsFact() {
			facts = append(facts, n)
		}
	}
	results, err := graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		e.logger.Warn().Err(err).Msg("读取结果快照失败，本轮的事实更正不落图")
		return factCorrections{}
	}
	resolved, rejected := explorationgraph.ResolveCorrections(facts, results, drafts)
	for _, r := range rejected {
		e.logger.Warn().Str("field", string(r.Field)).Str("ref", r.ID).Str("reason", r.Reason).Msg("事实更正不成立，剔除")
	}
	// 落图仍交原始草案（不交展开后的事实）：落图时按那一刻的图面再展开一次，与这里同一套规则。
	return factCorrections{
		drafts: slices.DeleteFunc(drafts, func(d explorationgraph.FactCorrectionDraft) bool {
			return !slices.ContainsFunc(resolved, func(r explorationgraph.ResolvedCorrection) bool { return r.Draft == d })
		}),
		resolved: resolved,
	}
}

// statedOf 返回观察或结果内容里的陈述（事实的陈述、假设与结果的主张）；不是这两类节点或内容缺失
// 时为空。
func statedOf(n explorationgraph.Node) string {
	if len(n.Content) == 0 {
		return ""
	}
	var c struct {
		Statement string `json:"statement"`
	}
	if json.Unmarshal(n.Content, &c) != nil {
		return ""
	}
	return c.Statement
}
