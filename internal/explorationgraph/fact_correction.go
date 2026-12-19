package explorationgraph

import (
	"slices"
	"strings"

	"github.com/V3teran/liusha/internal/framework/core"
)

// 事实的更正（批注见 model.go 的 FactCorrection，草案见 plan_revision.go 的 FactCorrectionDraft）。
//
// 事实写入即成立，但「写入时成立」不等于「此后一直成立」。规划层判定一条事实不再成立时给它加
// 批注：旧值不删不改（它是写入那一刻的世界状态），批注记下它何时、被哪条观察更正。被更正的事实
// 退出规划的基底；它上面的线索按「前提已证伪」关闭（见 lead.go）。

// CorrectionNote 是一条已被更正的事实在清单里的说明：因何更正、被谁更正（更正者的节点编号，
// 可经 graph_read 读它）。没有被更正时为空串。
func (n *Node) CorrectionNote() string {
	if n.FactCorrected == nil {
		return ""
	}
	note := "已被更正：" + n.FactCorrected.Reason
	if n.FactCorrected.ByObservationID != "" {
		note += "；更正者 [" + n.FactCorrected.ByObservationID + "]"
	}
	return note
}

// OverturnedNote 是执行者在事实观察上写下的「与前提不符」在清单里的说法（见 PremiseOverturned）；
// 没有时为空串。
func (n *Node) OverturnedNote() string {
	premise := strings.TrimSpace(n.PremiseOverturned())
	if premise == "" {
		return ""
	}
	return "执行者报告：与前提「" + premise + "」不符"
}

// ResolvedCorrection 是一条通过校验的更正，连同它将落到的全部事实。
type ResolvedCorrection struct {
	Draft FactCorrectionDraft // 通过校验的草案
	By    Node                // 更正者：比被更正者更晚的事实观察或结果
	Facts []Node              // 将落批注的事实：草案指的那一条，与陈述相同、比更正者更早的其余各条
}

// ResolveCorrections 按给定图面校验并展开更正草案：每一条草案要么成立、带着它将落到的全部事实，
// 要么被剔除、带着原因。校验规则：
//   - 被更正的是图上存在、尚未被更正、有陈述的事实；
//   - 更正者是图上存在的事实观察或结果（待验证的假设不算——它还没有被检验），且本身未被更正；
//   - 更正者与被更正者陈述相同的不成立：同样的陈述不构成更正；
//   - 理由必填。
//
// 更正按陈述展开：与被更正者陈述相同、且比更正者更早的每一条事实一起更正——它们说的是同一件事。
// 展开后一条事实都没有（更正者不比它更晚）即不成立。同一条事实在一批草案里只更正一次。
//
// 这是纯函数：规划者拿它按开轮后的图面核对交代（被更正事实上的线索不必再交代），RevisePlan 拿它
// 按提交时的图面落批注——两处同一套规则，不会各判各的。
func ResolveCorrections(facts, results []Node, drafts []FactCorrectionDraft) ([]ResolvedCorrection, []RejectedReference) {
	factByID := make(map[string]Node, len(facts))
	byStatement := make(map[string][]Node)
	for _, n := range facts {
		if !n.IsFact() {
			continue
		}
		factByID[n.ID] = n
		if statement := n.Statement(); statement != "" {
			byStatement[statement] = append(byStatement[statement], n)
		}
	}
	for _, list := range byStatement {
		slices.SortStableFunc(list, func(a, b Node) int { return compareCreation(&a, &b) })
	}
	resultByID := make(map[string]Node, len(results))
	for _, n := range results {
		resultByID[n.ID] = n
	}

	var resolved []ResolvedCorrection
	var rejected []RejectedReference
	corrected := make(map[string]bool)
	for _, d := range drafts {
		fact, ok := factByID[d.FactID]
		statement := fact.Statement()
		switch {
		case !ok:
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.FactID, Reason: "不是本任务的事实"})
			continue
		case fact.IsCorrected():
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.FactID, Reason: "这条事实已被更正"})
			continue
		case statement == "":
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.FactID, Reason: "事实没有陈述，无从更正"})
			continue
		case strings.TrimSpace(d.Reason) == "":
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.FactID, Reason: "缺少更正的理由"})
			continue
		}
		by, ok := factByID[d.ByObservationID]
		if !ok {
			by, ok = resultByID[d.ByObservationID]
		}
		switch {
		case !ok:
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.ByObservationID,
				Reason: "更正者不是本任务的事实或结果（待验证的假设不能作为更正的依据）"})
			continue
		case by.IsCorrected():
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.ByObservationID, Reason: "更正者本身已被更正"})
			continue
		case statementOf(by) == statement:
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.ByObservationID,
				Reason: "更正者与被更正的事实陈述相同：同样的陈述不构成更正"})
			continue
		}
		// 已更正的不再更正（批注是一次性的，再写会让整次修订的前置不成立）；同批里已更正过的不重复。
		var landing []Node
		for _, earlier := range byStatement[statement] {
			if compareCreation(&earlier, &by) >= 0 || earlier.IsCorrected() || corrected[earlier.ID] {
				continue
			}
			corrected[earlier.ID] = true
			landing = append(landing, earlier)
		}
		if len(landing) == 0 {
			rejected = append(rejected, RejectedReference{Field: FieldCorrections, ID: d.FactID,
				Reason: "更正者不比这条事实更晚（或同陈述的事实已在本批被更正）"})
			continue
		}
		resolved = append(resolved, ResolvedCorrection{Draft: d, By: by, Facts: landing})
	}
	return resolved, rejected
}

// correctFacts 落事实的更正批注（规则见 ResolveCorrections）：每条事实只更正一次（一次性批注，
// 并发的两次修订只有一次能提交；另一方按新快照重做时这条更正按已被更正剔除）。批注记下的时刻
// 是本次修订的时刻——线索的关闭与跟进动作的结局按它比先后（见 lead.go）。
func (b *revisionBuilder) correctFacts(drafts []FactCorrectionDraft, facts []Node) {
	if len(drafts) == 0 {
		return
	}
	results := make([]Node, 0, len(b.results))
	for _, n := range b.results {
		results = append(results, n)
	}
	resolved, rejected := ResolveCorrections(facts, results, drafts)
	b.report.Rejected = append(b.report.Rejected, rejected...)
	for _, r := range resolved {
		correction := FactCorrection{ByObservationID: r.By.ID, Reason: strings.TrimSpace(r.Draft.Reason), At: b.now}
		for _, fact := range r.Facts {
			b.changes.Annotations = append(b.changes.Annotations, core.GraphNodeAnnotation{
				TaskID: b.taskID, NodeID: fact.ID, Once: true,
				Metadata: map[string]interface{}{metaFactCorrected: typedToMetadata(correction)},
			})
			b.corrected[fact.ID] = true
			b.report.CorrectedFacts = append(b.report.CorrectedFacts, fact.ID)
		}
	}
}
