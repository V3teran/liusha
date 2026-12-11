package approval

import (
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/registry"
)

// Outcome 是对一次调用要不要先经人批准的结论。
type Outcome uint8

const (
	// Clear：照常做——没有比中任何规则，或比中规则的操作人都批准过。
	Clear Outcome = iota
	// Ask：停下来问人——有比中规则的操作，人还没对它决定过。
	Ask
	// Denied：不做——有比中规则的操作，人最近一次对它的决定是驳回。
	Denied
)

// Assessment 是对一次调用的结论。
type Assessment struct {
	Outcome Outcome
	// Rule 是拦下它的规则（Ask、Denied 时）：第一个比中规则的操作比中的那条。
	Rule Rule
	// Operations 是比中规则的操作（Ask 时即要人决定的）。
	Operations []registry.Operation
	// Reason 写明比中了哪条规则的哪条触发条件（Ask 时）。
	Reason string
	// Decision 是驳回它的那次审批（Denied 时）。
	Decision *Request
}

// Assess 判断一次调用要不要先经人批准：调用的每个操作拿 rules 逐条比（按编号先后，比中第一条
// 为止），比中规则的操作再看人在本任务里对同一个操作最近一次的决定（history：本任务已决定的
// 审批）。任一个最近被驳回即 Denied；全都批准过即 Clear；否则 Ask——同一件事人决定过一次，
// 本任务里不再问第二遍。不调用模型，规则里没写的不拦。
func Assess(rules []Rule, history []Request, ops []registry.Operation) Assessment {
	var a Assessment
	var reasons []string
	undecided := false
	for _, op := range ops {
		rule, trigger, hit := firstMatch(rules, op)
		if !hit || containsOp(a.Operations, op) {
			continue
		}
		if len(a.Operations) == 0 {
			a.Rule = rule
		}
		a.Operations = append(a.Operations, op)
		if r := fmt.Sprintf("比中 %s「%s」：%s", rule.Code, rule.Name, trigger.Describe()); !containsText(reasons, r) {
			reasons = append(reasons, r)
		}
		last, ok := LatestDecision(history, op)
		switch {
		case !ok:
			undecided = true
		case last.Status == StatusRejected && a.Decision == nil:
			a.Decision = &last
		}
	}
	a.Reason = strings.Join(reasons, "；")
	switch {
	case len(a.Operations) == 0:
		a.Outcome = Clear
	case a.Decision != nil:
		a.Outcome = Denied
	case undecided:
		a.Outcome = Ask
	default:
		a.Outcome = Clear
	}
	return a
}

// LatestDecision 返回 history 里决定了 op 的审批中最近的一次（按决定的时刻）。
func LatestDecision(history []Request, op registry.Operation) (Request, bool) {
	var latest Request
	found := false
	for _, r := range history {
		if !r.Decided() || r.DecidedAt == nil || !r.Covers(op) {
			continue
		}
		if !found || r.DecidedAt.After(*latest.DecidedAt) {
			latest, found = r, true
		}
	}
	return latest, found
}

// RejectedInForce 从 history 里挑出仍然作数的驳回（按建立的先后）：它驳回的操作里，人最近一次的
// 决定仍是它的那些。返回的是审批的副本，Operations 只留仍被这次决定驳回的操作——同一次申请里
// 别的操作后来又被人批准的不再列入。执行者、评估者与规划者据此知道人对哪些操作说了不。
func RejectedInForce(history []Request) []Request {
	var out []Request
	for _, r := range history {
		if r.Status != StatusRejected {
			continue
		}
		var still []registry.Operation
		for _, op := range r.Operations {
			if last, ok := LatestDecision(history, op); ok && last.ID == r.ID {
				still = append(still, op)
			}
		}
		if len(still) > 0 {
			r.Operations = still
			out = append(out, r)
		}
	}
	return out
}

func firstMatch(rules []Rule, op registry.Operation) (Rule, Trigger, bool) {
	for _, r := range rules {
		if t, ok := r.Match(op); ok {
			return r, t, true
		}
	}
	return Rule{}, Trigger{}, false
}

func containsOp(ops []registry.Operation, op registry.Operation) bool {
	for _, o := range ops {
		if o.Equal(op) {
			return true
		}
	}
	return false
}

func containsText(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}
