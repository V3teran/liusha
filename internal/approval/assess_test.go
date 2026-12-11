package approval

import (
	"context"
	"errors"
	"fmt"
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
	still := map[string][]registry.Operation{}
	for _, r := range RejectedInForce(history) {
		ids = append(ids, r.ID)
		still[r.ID] = r.Operations
	}
	assert.Equal(t, []string{"r2", "r3"}, ids)
	assert.Equal(t, []registry.Operation{reboot}, still["r2"], "只带仍被这次决定驳回的操作：rm 后来又被批准，不再列入")
	assert.Equal(t, []registry.Operation{reboot, rm}, history[2].Operations, "不改写传入的审批")
	assert.Empty(t, RejectedInForce(nil))
}

// 连动作一起否决只对驳回执行者的申请成立。
func TestDecisionValidate(t *testing.T) {
	executorReq := Request{RequestedBy: RequestedByExecutor}
	evaluatorReq := Request{RequestedBy: RequestedByEvaluator}
	assert.NoError(t, Decision{VetoAction: true}.Validate(executorReq))
	assert.NoError(t, Decision{Approve: true}.Validate(evaluatorReq), "不带它的决定用在哪种审批上都成立")
	assert.ErrorIs(t, Decision{Approve: true, VetoAction: true}.Validate(executorReq), ErrVetoNotAllowed, "批准没有连动作一起否决")
	assert.ErrorIs(t, Decision{VetoAction: true}.Validate(evaluatorReq), ErrVetoNotAllowed, "假设的申请驳回后本来就落为无定论")
}

// 人驳回的操作在执行者、评估者与规划者面前是同一种写法：说明句只陈述系统的处置，每条是被驳回的操作
// （工具与参数，与门比对的是同一个写法；参数按名排序、过长的截断）、拦下它的规则与人的理由。
func TestRejectedBlock(t *testing.T) {
	assert.Empty(t, RejectedBlock(nil))
	ops := []registry.Operation{
		{Tool: "command_run", Fields: map[string]string{"command": "rm -rf  /tmp/x\n"}},
		{Tool: "http_request", Fields: map[string]string{"url": "http://127.0.0.1/a", "method": "POST"}},
	}
	long := strings.Repeat("x", rejectedCallMaxRunes+20)
	block := RejectedBlock([]Request{
		{ID: "r1", Status: StatusRejected, RuleCode: "H1", RuleName: "删文件", Note: " 不许删。 ", Operations: ops},
		{ID: "r2", Status: StatusRejected, RuleCode: "H2", RuleName: "写操作", Operations: []registry.Operation{
			{Tool: "http_request", Fields: map[string]string{"body": long}},
		}},
	})
	want := RejectedNote + "\n" +
		"- command_run（command：rm -rf /tmp/x）；http_request（method：POST，url：http://127.0.0.1/a）（H1「删文件」），理由：不许删\n" +
		"- http_request（body：" + strings.Repeat("x", rejectedCallMaxRunes-len([]rune("http_request（body："))) + "…（截断）（H2「写操作」），理由：\n"
	assert.Equal(t, want, block)
	for _, guidance := range []string{"不要", "不得", "不许换"} {
		assert.NotContains(t, strings.ReplaceAll(block, "不许删", ""), guidance, "只陈述数据，不带指导语")
	}
}

// 超过逐条上限时只列最新的那些、更早的折叠成一行计数：清单拼在执行者的输入与评估者的系统提示里，
// 条数要有界。
func TestRejectedBlock_FoldsOlder(t *testing.T) {
	rejected := make([]Request, rejectedShown+3)
	for i := range rejected {
		rejected[i] = Request{ID: fmt.Sprintf("r%d", i), Status: StatusRejected, RuleCode: "H1", RuleName: "写操作", Operations: []registry.Operation{
			{Tool: "http_request", Fields: map[string]string{"url": fmt.Sprintf("/u%d", i)}},
		}}
	}
	block := RejectedBlock(rejected)
	if !strings.Contains(block, fmt.Sprintf("\n- （更早的 %d 条人驳回的操作已折叠）\n", 3)) {
		t.Fatalf("应折叠更早的 3 条:\n%s", block)
	}
	if strings.Contains(block, "/u0）") || !strings.Contains(block, fmt.Sprintf("/u%d）", len(rejected)-1)) {
		t.Fatalf("应只列最新的那些:\n%s", block)
	}
	if strings.Count(block, "\n- http_request") != rejectedShown {
		t.Fatalf("逐条列出的应当恰好 %d 条:\n%s", rejectedShown, block)
	}
	exact := RejectedBlock(rejected[3:])
	if strings.Contains(exact, "已折叠") {
		t.Fatalf("恰好到上限时不折叠:\n%s", exact)
	}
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
