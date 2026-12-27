package explorationgraph

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/persistence/postgres"
)

// Settlement 是任务的结算：图上每一件进过账的事各自落到了哪里，以及还有哪些没有交代。当前结算由图
// 现算；每次任务结束另存当时的遗留与异议，任务重开后不随图改变。
//
// 「停下来」与「做完了」是两件事：任务因为什么停下来记在任务行上，停下来的时候账上还剩什么由
// 结算说清。剩下的（Outstanding）就是没有交代的——没有哪个角色替它们下过结论。
type Settlement struct {
	Results int `json:"results"` // 坐实的结果

	// ClosedLeads 与 ClosedDirections 是已关闭的线索与方向按关闭类别的计数（还开着的在 Outstanding）。
	ClosedLeads      map[string]int `json:"closed_leads"`
	ClosedDirections map[string]int `json:"closed_directions"`

	// SettledHypotheses 是已出圈的假设按验证结论的计数（confirmed / refuted / inconclusive）。
	SettledHypotheses map[string]int `json:"settled_hypotheses"`

	// Disputed 是有争议的关闭：监察者看过规划者的回应仍不同意的线索与方向，带着关闭的类别、
	// 理由与异议。分歧留在账上交给人看，这里逐条列出，不必一个个节点去翻。
	Disputed []SettlementItem `json:"disputed"`

	Outstanding Outstanding `json:"outstanding"`
}

// Outstanding 是结算时还没有交代的事。
type Outstanding struct {
	Leads      []SettlementItem `json:"leads"`      // 开着的线索（含有动作还在跟进的）
	Directions []SettlementItem `json:"directions"` // 开着的方向
	Hypotheses []SettlementItem `json:"hypotheses"` // 待验证与待批准的假设
	Actions    []SettlementItem `json:"actions"`    // 待执行、执行中与待批准的动作
}

// SettlementItem 是结算里的一件事：节点与它的陈述；有争议的关闭另带关闭的类别、理由与异议。
type SettlementItem struct {
	ID        string `json:"id"`
	Statement string `json:"statement"`
	Kind      string `json:"kind,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Objection string `json:"objection,omitempty"`
}

// Count 是没有交代的事的总数。
func (o Outstanding) Count() int {
	return len(o.Leads) + len(o.Directions) + len(o.Hypotheses) + len(o.Actions)
}

// WrapUpNote 是图和任务行上的收尾说明。结束记录分别保存理由和异议，不从文案反推。
func WrapUpNote(reason string, objection *string) string {
	if objection != nil && *objection != "" {
		return reason + "（监察者不同意收尾：" + *objection + "）"
	}
	return reason
}

// SettlementTx 在调用方的事务中结算，读得到同一事务刚收口的图。
func SettlementTx(ctx context.Context, tx pgx.Tx, taskID string) (Settlement, error) {
	return newStore(postgres.NewGraphStore(tx)).Settlement(ctx, taskID)
}

// WithEmptyLists 让已知的空清单在结算响应和结束快照里都写作 []，与未采集的 null 区分。
func (st Settlement) WithEmptyLists() Settlement {
	for _, list := range []*[]SettlementItem{
		&st.Outstanding.Leads, &st.Outstanding.Directions, &st.Outstanding.Hypotheses, &st.Outstanding.Actions, &st.Disputed,
	} {
		if *list == nil {
			*list = []SettlementItem{}
		}
	}
	return st
}

// Settlement 结算任务（见 Settlement）。
func (s *Store) Settlement(ctx context.Context, taskID string) (Settlement, error) {
	nodes, err := s.ListNodesByTask(ctx, taskID, "")
	if err != nil {
		return Settlement{}, fmt.Errorf("结算任务图: %w", err)
	}
	edges, err := s.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return Settlement{}, fmt.Errorf("结算任务图: %w", err)
	}
	st := Settlement{ClosedLeads: map[string]int{}, ClosedDirections: map[string]int{}, SettledHypotheses: map[string]int{}}
	var objectives, actions, observations []Node
	for i := range nodes {
		n := nodes[i]
		switch {
		case n.IsAction():
			actions = append(actions, n)
			if n.State != nil && slices.Contains(unfinishedStates, *n.State) {
				st.Outstanding.Actions = append(st.Outstanding.Actions, SettlementItem{ID: n.ID, Statement: n.Instruction()})
			}
		case n.IsObservation():
			observations = append(observations, n)
			if !n.IsHypothesis() {
				continue
			}
			status := *n.VerificationStatus
			if !status.Settled() {
				st.Outstanding.Hypotheses = append(st.Outstanding.Hypotheses, SettlementItem{ID: n.ID, Statement: statementOf(n)})
				continue
			}
			st.SettledHypotheses[string(status)]++
		case n.IsResult():
			st.Results++
		case n.Kind == core.KindObjective:
			objectives = append(objectives, n)
		}
	}
	for _, lead := range deriveLeads(observations, actions, edges) {
		if c := lead.Closure; c != nil {
			st.ClosedLeads[string(c.Kind)]++
			if c.Objection != "" {
				st.Disputed = append(st.Disputed, SettlementItem{ID: lead.ID, Statement: lead.Statement(), Kind: string(c.Kind), Reason: c.Reason, Objection: c.Objection})
			}
			continue
		}
		st.Outstanding.Leads = append(st.Outstanding.Leads, SettlementItem{ID: lead.ID, Statement: lead.Statement()})
	}
	for _, d := range directionsOf(objectives) {
		if d.Open() {
			st.Outstanding.Directions = append(st.Outstanding.Directions, SettlementItem{ID: d.ID, Statement: d.Goal()})
			continue
		}
		c := d.Closure
		st.ClosedDirections[string(c.Kind)]++
		if c.Objection != "" {
			st.Disputed = append(st.Disputed, SettlementItem{ID: d.ID, Statement: d.Goal(), Kind: string(c.Kind), Reason: c.Reason, Objection: c.Objection})
		}
	}
	return st, nil
}

// Instruction 返回动作的指令（非动作或内容缺失时为空）。
func (n *Node) Instruction() string {
	if !n.IsAction() || len(n.Content) == 0 {
		return ""
	}
	var c struct {
		Instruction string `json:"instruction"`
	}
	if json.Unmarshal(n.Content, &c) != nil {
		return ""
	}
	return c.Instruction
}

// statementOf 取观察的陈述（事实与假设都有；内容缺失时为空）。
func statementOf(n Node) string {
	var c struct {
		Statement string `json:"statement"`
	}
	if len(n.Content) == 0 || json.Unmarshal(n.Content, &c) != nil {
		return ""
	}
	return c.Statement
}
