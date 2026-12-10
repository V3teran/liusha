package planner

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// 关闭的复核。收尾是对整个任务的结论：它收回规划者排出、还没做完的全部动作，把开着的线索与
// 方向逐条关闭，之后任务按余下的工作落定而收敛——做了就难以挽回。所以收尾在落定之前交复核方
// 审看：提出的与审看的不是同一方，自己提议、自己批准等于没有审看。审看的对象有两类：收尾本身
// （任务目标要的东西有了没有，没有的话还有没有路能换来它）与收尾里的每一条关闭。复核只判断理由
// 站不站得住，不替规划者重做规划。
//
// 每一项的审看是一次有来有回的讨论，至多两个回合：
//  1. 复核方审一次。通过即定；有异议则收尾不落，异议标在那一项上（任务目标、那条线索或方向的
//     处境里），规划者每轮都看得见。
//  2. 规划者回应：推进它（为任务排新的动作或立新的方向；认领这条线索；在这个方向下排动作）——
//     异议得到回应，撤掉，之后再提出时从头审；或者再次提出、写出它的理由——这份回应交复核方再看
//     一次：被说服即定，仍不同意则带着异议落定，交给人看。回应的审看不阻挡落图：两方就同一份
//     证据各表过两次态，再来回只是重复同样的话，分歧留在账上比让一方「说服」另一方更诚实。
//
// 所以复核一定收敛：没有新的推进，每一项至多审两次。对关闭的回应可能出现在收尾里，也可能出现在
// 常规规划里（规划者在常规规划里关闭了被异议的条目），两处同样交审；常规规划里没被异议过的关闭
// 不交审——它不结束任务，规划者随时可以由新的观察重新打开这条路。

// ClosingReviewer 审看规划者的收尾与关闭，返回它不同意的那些（节点 → 异议；收尾本身以根目标
// 的节点为键）；为空即都通过。接口在使用方定义；监察者实现它。
type ClosingReviewer interface {
	ReviewClosings(ctx context.Context, review ClosingReview) (map[string]string, error)
}

// ClosingReview 是交给复核方的一次审看。WrapUp 表示这是一次收尾（否则是常规规划里对异议的回应）；
// Task 是待审的收尾本身——节点是根目标，陈述是任务目标，理由是规划者写的收尾理由，收尾本身已审定
// 或不是收尾时为 nil。Leads 与 Directions 是待审的关闭。
type ClosingReview struct {
	WrapUp     bool
	Task       *ClosingItem
	Leads      []ClosingItem
	Directions []ClosingItem
}

// items 是审看里的全部待审项。
func (r ClosingReview) items() []ClosingItem {
	items := slices.Concat(r.Leads, r.Directions)
	if r.Task != nil {
		items = append(items, *r.Task)
	}
	return items
}

// ClosingItem 是一项待审的结论：节点、它的陈述（任务目标 / 线索的事实 / 方向的描述）、关闭类别
// （收尾本身没有）与理由。Objection 是复核方此前对它的异议——非空即这是规划者的回应。
type ClosingItem struct {
	ID        string
	Statement string
	Kind      string
	Reason    string
	Objection string
}

// Objection 是复核方对任务目标、一条开着的线索或一个方向的异议，随规划输入标在它的处境里。
// Answered 表示规划者回应过、复核方看过回应仍不同意——再提出时带着它落定，不再审。
type Objection struct {
	Reason   string
	Answered bool
}

// verdict 是复核方对一项的结论：objection 为空即同意；final 表示审看已结束（同意了，或者看过
// 回应仍不同意），再提出时不再交审。
type verdict struct {
	objection string
	final     bool
}

// reviewLedger 记着复核方对每一项的结论（节点 → 结论），直到它落图或被推进。目标被改写即清空：
// 结论针对的是旧目标下的收尾与关闭。只在 Run 的事件循环内读写；进程内状态，新 run 从零开始
// （续跑的 run 至多把审过的再审一遍）。
type reviewLedger struct {
	basis    explorationgraph.GoalBasis
	verdicts map[string]verdict
}

// observe 让账本跟上当前目标：目标改写过就清空。
func (l *reviewLedger) observe(basis explorationgraph.GoalBasis) {
	if l.verdicts == nil || l.basis.Version != basis.Version {
		*l = reviewLedger{verdicts: map[string]verdict{}}
	}
	l.basis = basis
}

// objections 返回复核方仍不同意的各项（随规划输入交给模型）。
func (l *reviewLedger) objections() map[string]Objection {
	var out map[string]Objection
	for id, v := range l.verdicts {
		if v.objection == "" {
			continue
		}
		if out == nil {
			out = map[string]Objection{}
		}
		out[id] = Objection{Reason: v.objection, Answered: v.final}
	}
	return out
}

// record 记下复核方对一项的结论。
func (l *reviewLedger) record(id string, v verdict) {
	if l.verdicts == nil {
		l.verdicts = map[string]verdict{}
	}
	l.verdicts[id] = v
}

// attach 把已定的结论记到对应的关闭上：仍不同意的，异议随关闭落图。
func (l *reviewLedger) attach(outcome *PlanOutcome) {
	for i := range outcome.ClosedLeads {
		if v := l.verdicts[outcome.ClosedLeads[i].LeadID]; v.final {
			outcome.ClosedLeads[i].Objection = v.objection
		}
	}
	for i := range outcome.ClosedDirections {
		if v := l.verdicts[outcome.ClosedDirections[i].DirectionID]; v.final {
			outcome.ClosedDirections[i].Objection = v.objection
		}
	}
}

// wrapUpObjection 是复核方看过回应仍不同意收尾的异议（没有时为空）。
func (l *reviewLedger) wrapUpObjection() string {
	if v := l.verdicts[l.basis.ObjectiveID]; v.final {
		return v.objection
	}
	return ""
}

// settle 按一次落了图的修订结清结论：关闭了的（结论已随关闭落图）、被推进了的（认领了线索、方向
// 名下排了动作；为任务排了动作或立了方向即推进了任务，收尾本身的结论也撤掉）都撤掉——之后再提出
// 时从头审。
func (l *reviewLedger) settle(report explorationgraph.RevisionReport) {
	for _, ids := range [][]string{report.ClosedLeads, report.ClosedDirections, report.ClaimedLeads, report.AdvancedDirections} {
		for _, id := range ids {
			delete(l.verdicts, id)
		}
	}
	if len(report.AddedActions)+len(report.AddedObjectives) > 0 {
		delete(l.verdicts, l.basis.ObjectiveID)
	}
}

// pending 判断一项要不要交审：没审过的只在收尾时交审；有异议、还没看过回应的，在哪里都交审；
// 审看已结束的不再交审。
func (l *reviewLedger) pending(id string, wrapUp bool) (objection string, review bool) {
	v, seen := l.verdicts[id]
	switch {
	case !seen:
		return "", wrapUp
	case v.final:
		return "", false
	default:
		return v.objection, true
	}
}

// reviewClosings 把结论里待审的各项交复核方，记下它的结论，并把已定的结论记到关闭上。返回能否
// 落图：收尾里第一次审看就被异议的一项挡住这次收尾；回应的审看不挡（见文件开头）。没有复核方、
// 或没有待审的项时直接放行。
func (a *Agent) reviewClosings(ctx context.Context, outcome *PlanOutcome) (bool, error) {
	if a.reviewer == nil {
		return true, nil
	}
	review, err := a.closingReview(ctx, *outcome)
	if err != nil {
		return false, err
	}
	if items := review.items(); len(items) > 0 {
		objections, err := a.reviewer.ReviewClosings(ctx, review)
		if err != nil {
			return false, fmt.Errorf("复核收尾与关闭: %w", err)
		}
		blocked := 0
		for _, item := range items {
			objection := objections[item.ID]
			firstLook := item.Objection == ""
			if firstLook && objection != "" {
				blocked++
			}
			a.reviews.record(item.ID, verdict{objection: objection, final: !firstLook || objection == ""})
		}
		a.logger.Info().Bool("wrap_up", outcome.WrapUp).Int("reviewed", len(items)).
			Int("objections", len(objections)).Int("blocking", blocked).Msg("收尾与关闭复核完成")
		if blocked > 0 {
			return false, nil
		}
	}
	a.reviews.attach(outcome)
	return true, nil
}

// closingReview 组装交给复核方的审看：收尾本身（收尾时）与结论里待审的关闭，各带陈述与复核方
// 此前的异议。
func (a *Agent) closingReview(ctx context.Context, outcome PlanOutcome) (ClosingReview, error) {
	review := ClosingReview{WrapUp: outcome.WrapUp}
	var statements map[string]string
	item := func(id, kind, reason string) (*ClosingItem, error) {
		objection, ok := a.reviews.pending(id, outcome.WrapUp)
		if !ok {
			return nil, nil
		}
		if statements == nil {
			var err error
			if statements, err = a.reviewStatements(ctx); err != nil {
				return nil, fmt.Errorf("读取待审各项的陈述: %w", err)
			}
		}
		return &ClosingItem{ID: id, Statement: statements[id], Kind: kind, Reason: reason, Objection: objection}, nil
	}
	if outcome.WrapUp {
		it, err := item(a.reviews.basis.ObjectiveID, "", outcome.Reasoning)
		if err != nil {
			return review, err
		}
		review.Task = it
	}
	for _, c := range outcome.ClosedLeads {
		it, err := item(c.LeadID, string(c.Kind), c.Reason)
		if err != nil {
			return review, err
		}
		if it != nil {
			review.Leads = append(review.Leads, *it)
		}
	}
	for _, c := range outcome.ClosedDirections {
		it, err := item(c.DirectionID, string(c.Kind), c.Reason)
		if err != nil {
			return review, err
		}
		if it != nil {
			review.Directions = append(review.Directions, *it)
		}
	}
	return review, nil
}

// reviewStatements 读出任务目标与开着的线索、方向的陈述（节点 → 陈述）：复核方据它读懂审的是什么。
func (a *Agent) reviewStatements(ctx context.Context) (map[string]string, error) {
	statements := map[string]string{}
	root, ok, err := a.graph.RootObjectiveOf(ctx, a.taskID)
	if err != nil {
		return nil, err
	}
	if ok {
		statements[root.ID] = root.Goal()
	}
	leads, err := a.graph.OpenLeads(ctx, a.taskID)
	if err != nil {
		return nil, err
	}
	for _, l := range leads {
		statements[l.ID] = l.Statement()
	}
	directions, err := a.graph.OpenDirections(ctx, a.taskID)
	if err != nil {
		return nil, err
	}
	for _, d := range directions {
		statements[d.ID] = d.Goal()
	}
	return statements, nil
}

// convergenceNote 是规划者对一次收敛的说明，成为任务的结束说明：收尾的理由，复核方看过回应仍
// 不同意时连同它的异议。
func convergenceNote(reasoning, objection string) string {
	note := strings.TrimSpace(reasoning)
	if objection != "" {
		note += "（监察者不同意收尾：" + objection + "）"
	}
	return note
}
