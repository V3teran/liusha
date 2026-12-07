package approval

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/registry"
)

func cmdOp(cmd string) registry.Operation {
	return registry.Operation{Tool: "command_run", Fields: map[string]string{"command": cmd}}
}

// assessRules：H1 拦删除，H2 拦关机。
var assessRules = []Rule{
	{Code: "H1", Name: "删数据", Enabled: true, Triggers: []Trigger{{Tool: "command_run", Conditions: []Condition{
		{Field: "command", Match: MatchContains, Values: []string{"rm"}},
	}}}},
	{Code: "H2", Name: "关机", Enabled: true, Triggers: []Trigger{{Tool: "command_run", Conditions: []Condition{
		{Field: "command", Match: MatchContains, Values: []string{"reboot"}},
	}}}},
}

func TestAssess(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rm, reboot, ls := cmdOp("rm a"), cmdOp("reboot"), cmdOp("ls")

	cases := []struct {
		name    string
		history []Request
		ops     []registry.Operation
		want    Outcome
		rule    string
		ops2    []registry.Operation // 比中规则的操作
	}{
		{name: "没有比中规则", ops: []registry.Operation{ls}, want: Clear},
		{name: "没有操作", want: Clear},
		{name: "比中、人没决定过", ops: []registry.Operation{rm}, want: Ask, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "比中、人批准过同一个操作", ops: []registry.Operation{rm},
			history: []Request{decided("a1", StatusApproved, t0, rm)}, want: Clear, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "比中、人最近驳回", ops: []registry.Operation{rm},
			history: []Request{decided("a1", StatusRejected, t0, rm)}, want: Denied, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "先驳回后批准：以批准为准", ops: []registry.Operation{rm}, history: []Request{
			decided("a2", StatusApproved, t0.Add(time.Minute), rm), decided("a1", StatusRejected, t0, rm),
		}, want: Clear, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "先批准后驳回：以驳回为准", ops: []registry.Operation{rm}, history: []Request{
			decided("a1", StatusApproved, t0, rm), decided("a2", StatusRejected, t0.Add(time.Minute), rm),
		}, want: Denied, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "批准的是别的操作", ops: []registry.Operation{rm},
			history: []Request{decided("a1", StatusApproved, t0, cmdOp("rm b"))}, want: Ask, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "待批准与已收回的不算决定", ops: []registry.Operation{rm}, history: []Request{
			{ID: "p", Status: StatusPending, Operations: []registry.Operation{rm}},
			{ID: "w", Status: StatusWithdrawn, Operations: []registry.Operation{rm}},
		}, want: Ask, rule: "H1", ops2: []registry.Operation{rm}},
		{name: "几个操作：一个批准过、一个没决定 → 问人", ops: []registry.Operation{ls, rm, reboot},
			history: []Request{decided("a1", StatusApproved, t0, rm)}, want: Ask, rule: "H1", ops2: []registry.Operation{rm, reboot}},
		{name: "几个操作：都批准过 → 照常", ops: []registry.Operation{rm, reboot},
			history: []Request{decided("a1", StatusApproved, t0, rm, reboot)}, want: Clear, rule: "H1", ops2: []registry.Operation{rm, reboot}},
		{name: "几个操作：一个被驳回 → 不做", ops: []registry.Operation{rm, reboot},
			history: []Request{decided("a1", StatusRejected, t0, reboot)}, want: Denied, rule: "H1", ops2: []registry.Operation{rm, reboot}},
		{name: "重复的操作只记一次", ops: []registry.Operation{rm, rm}, want: Ask, rule: "H1", ops2: []registry.Operation{rm}},
	}
	for _, tc := range cases {
		a := Assess(assessRules, tc.history, tc.ops)
		assert.Equal(t, tc.want, a.Outcome, tc.name)
		assert.Equal(t, tc.rule, a.Rule.Code, tc.name)
		assert.Equal(t, tc.ops2, a.Operations, tc.name)
	}

	a := Assess(assessRules, nil, []registry.Operation{rm, reboot})
	assert.Equal(t, "比中 H1「删数据」：command_run 的 command 包含 rm；比中 H2「关机」：command_run 的 command 包含 reboot", a.Reason)

	d := Assess(assessRules, []Request{decided("a1", StatusRejected, t0, rm)}, []registry.Operation{rm})
	require.NotNil(t, d.Decision)
	assert.Equal(t, "a1", d.Decision.ID, "Denied 带着驳回它的那次审批")
}

func TestLatestDecision(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rm := cmdOp("rm a")
	_, ok := LatestDecision(nil, rm)
	assert.False(t, ok)
	last, ok := LatestDecision([]Request{
		decided("a1", StatusRejected, t0, rm),
		decided("a3", StatusApproved, t0.Add(2*time.Minute), cmdOp("rm b")),
		decided("a2", StatusApproved, t0.Add(time.Minute), rm),
	}, rm)
	require.True(t, ok)
	assert.Equal(t, "a2", last.ID, "按决定的时刻取最近的，与先后顺序无关")
}

// 仍然作数的驳回：它驳回的操作里至少有一个，人最近一次的决定仍是它。后来被批准的驳回不再列。
func TestRejectedInForce(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rm, reboot := cmdOp("rm a"), cmdOp("reboot")
	history := []Request{
		decided("r1", StatusRejected, t0, rm),
		decided("a1", StatusApproved, t0.Add(time.Minute), rm), // r1 被后来的批准取代
		decided("r2", StatusRejected, t0.Add(2*time.Minute), reboot, rm),
		decided("a2", StatusApproved, t0.Add(3*time.Minute), rm), // r2 的 rm 被取代，reboot 仍作数
		decided("r3", StatusRejected, t0.Add(4*time.Minute), cmdOp("rm c")),
		{ID: "p", Status: StatusPending, Operations: []registry.Operation{reboot}},
	}
	var ids []string
	for _, r := range RejectedInForce(history) {
		ids = append(ids, r.ID)
	}
	assert.Equal(t, []string{"r2", "r3"}, ids)
	assert.Empty(t, RejectedInForce(nil))
}

// 门：没有比中规则时不读人的决定；比中了才读。读不到规则或决定时返回错误（不知道该不该问人，就不做）。
func TestGateAssess(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rules := func(context.Context) ([]Rule, error) { return assessRules, nil }
	reads := 0
	approvals := func(context.Context) ([]Request, error) {
		reads++
		return []Request{decided("a1", StatusApproved, t0, cmdOp("rm a"))}, nil
	}
	g := Gate{Rules: rules, Approvals: approvals}

	a, err := g.Assess(ctx, []registry.Operation{cmdOp("ls")})
	require.NoError(t, err)
	assert.Equal(t, Clear, a.Outcome)
	assert.Zero(t, reads, "没有比中规则不读人的决定")

	a, err = g.Assess(ctx, []registry.Operation{cmdOp("rm a")})
	require.NoError(t, err)
	assert.Equal(t, Clear, a.Outcome, "人批准过")
	assert.Equal(t, 1, reads)

	a, err = g.Assess(ctx, []registry.Operation{cmdOp("rm b")})
	require.NoError(t, err)
	assert.Equal(t, Ask, a.Outcome)

	a, err = Gate{}.Assess(ctx, []registry.Operation{cmdOp("rm a")})
	require.NoError(t, err)
	assert.Equal(t, Clear, a.Outcome, "没有规则来源即没有审批")

	a, err = Gate{Rules: rules}.Assess(ctx, []registry.Operation{cmdOp("rm a")})
	require.NoError(t, err)
	assert.Equal(t, Ask, a.Outcome, "没有决定来源：比中即问人")

	boom := errors.New("boom")
	_, err = Gate{Rules: func(context.Context) ([]Rule, error) { return nil, boom }}.Assess(ctx, []registry.Operation{cmdOp("ls")})
	assert.ErrorIs(t, err, boom)
	_, err = Gate{Rules: rules, Approvals: func(context.Context) ([]Request, error) { return nil, boom }}.
		Assess(ctx, []registry.Operation{cmdOp("rm a")})
	assert.ErrorIs(t, err, boom)
	_, err = Gate{Rules: rules, Approvals: func(context.Context) ([]Request, error) { return nil, boom }}.
		Assess(ctx, []registry.Operation{cmdOp("ls")})
	assert.NoError(t, err, "没有比中规则时读不到决定也无妨：根本不读")
}

// 人写的话以句号结尾时，拼进句子不出现「。。」。
func TestNotes(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rej := decided("a1", StatusRejected, t0, cmdOp("rm a"))
	for name, s := range map[string]string{
		"DeniedNote":  DeniedNote(Assessment{Outcome: Denied, Decision: &rej}),
		"驳回的决定":       DecisionResult(rej, ""),
		"批准的决定（带批注）":  DecisionResult(Request{Status: StatusApproved, RuleCode: "H1", RuleName: "删数据", Note: "可以。"}, "ok"),
		"AskNote":     AskNote(Assessment{Reason: "比中 H1「删数据」：command_run 的每一次操作"}),
		"批准的决定（没有批注）": DecisionResult(Request{Status: StatusApproved, RuleCode: "H1", RuleName: "删数据"}, "ok"),
	} {
		assert.NotContains(t, s, "。。", name)
	}
	assert.Contains(t, DeniedNote(Assessment{Decision: &rej}), "H1「删数据」")
	assert.Contains(t, DeniedNote(Assessment{Decision: &rej}), "理由：不行。")
	assert.Contains(t, DecisionResult(rej, "不该出现"), "没有执行")
	assert.NotContains(t, DecisionResult(rej, "不该出现"), "不该出现", "驳回不附执行结果")
	approved := DecisionResult(Request{Status: StatusApproved, RuleCode: "H1", RuleName: "删数据", Note: " 小心 "}, "OUT")
	assert.True(t, strings.HasPrefix(approved, "人批准了这一调用（H1「删数据」），批注：小心。"))
	assert.True(t, strings.HasSuffix(approved, "\n\nOUT"))
	assert.NotContains(t, DecisionResult(Request{Status: StatusApproved}, "x"), "批注", "没有批注不写批注")
}
