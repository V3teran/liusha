package approval

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/registry"
)

// testCatalog 是测试用的工具目录：一个带固定取值参数的工具，一个只有文本参数的工具。
var testCatalog = []registry.OperationSpec{
	{Tool: "http_request", Fields: []registry.OperationField{
		{Name: "method", Values: []string{"GET", "POST", "DELETE"}},
		{Name: "url"},
		{Name: "body"},
	}},
	{Tool: "command_run", Fields: []registry.OperationField{{Name: "command"}}},
}

// 适用场景：nil = 全部任务（含无场景的）；点名了场景的只适用于这些场景的任务；停用的与被删除的
// 出厂规则不适用。
func TestRuleAppliesTo(t *testing.T) {
	pentest, ctf := "pentest", "ctf"
	all := Rule{Code: "H1", Enabled: true}
	scoped := Rule{Code: "H2", Enabled: true, Scenarios: []string{"pentest"}}
	disabled := Rule{Code: "H3", Enabled: false}
	deleted := Rule{Code: "H4", Enabled: true, Builtin: true, Deleted: true}

	assert.True(t, all.AppliesTo(nil))
	assert.True(t, all.AppliesTo(&ctf))
	assert.True(t, scoped.AppliesTo(&pentest))
	assert.False(t, scoped.AppliesTo(&ctf))
	assert.False(t, scoped.AppliesTo(nil), "无场景的任务只适用对全部任务生效的规则")
	assert.False(t, disabled.AppliesTo(&pentest))
	assert.False(t, deleted.AppliesTo(nil), "被删除的出厂规则即使启用也不生效")
	assert.Equal(t, []Rule{all, scoped}, Applicable([]Rule{all, scoped, disabled, deleted}, &pentest))
}

func TestRuleDraftNormalize(t *testing.T) {
	d, err := RuleDraft{
		Name:        " 写操作 ",
		Description: " 改动目标数据之前 ",
		Triggers: []Trigger{{Tool: " http_request ", Conditions: []Condition{
			{Field: " method ", Match: MatchIs, Values: []string{" post ", "delete", "POST", " "}},
		}}},
		Scenarios: []string{"ctf", " pentest", "ctf"},
	}.Normalize(testCatalog)
	require.NoError(t, err)
	assert.Equal(t, "写操作", d.Name)
	assert.Equal(t, "改动目标数据之前", d.Description)
	assert.Equal(t, "http_request", d.Triggers[0].Tool)
	assert.Equal(t, "method", d.Triggers[0].Conditions[0].Field)
	assert.Equal(t, []string{"POST", "DELETE"}, d.Triggers[0].Conditions[0].Values, "「是」的值归成参数的取值写法，去空、去重")
	assert.Equal(t, []string{"ctf", "pentest"}, d.Scenarios, "去重排序")

	d, err = RuleDraft{Name: "n", Description: "c", Triggers: []Trigger{{Tool: "command_run"}}}.Normalize(testCatalog)
	require.NoError(t, err)
	assert.Nil(t, d.Scenarios, "不点名场景 = 全部任务")
	assert.Empty(t, d.Triggers[0].Conditions, "没有条件 = 这个工具的每一次操作")

	d, err = RuleDraft{Name: "n", Description: "c", Triggers: []Trigger{{Conditions: []Condition{
		{Match: MatchRegex, Values: []string{" (?i)drop "}},
	}}}}.Normalize(testCatalog)
	require.NoError(t, err)
	assert.Equal(t, []string{" (?i)drop "}, d.Triggers[0].Conditions[0].Values, "正则原样保留，空白也是正则的一部分")

	ok := func(ts ...Trigger) RuleDraft { return RuleDraft{Name: "n", Description: "c", Triggers: ts} }
	cond := func(field string, m Match, vs ...string) Trigger {
		return Trigger{Tool: "http_request", Conditions: []Condition{{Field: field, Match: m, Values: vs}}}
	}
	manyTriggers := make([]Trigger, MaxTriggers+1)
	for i := range manyTriggers {
		manyTriggers[i] = Trigger{Tool: "command_run"}
	}
	manyConds := make([]Condition, MaxConditions+1)
	for i := range manyConds {
		manyConds[i] = Condition{Field: "command", Match: MatchContains, Values: []string{"x"}}
	}
	manyValues := make([]string, MaxValues+1)
	for i := range manyValues {
		manyValues[i] = strings.Repeat("v", i+1)
	}
	for name, bad := range map[string]RuleDraft{
		"名称为空":      {Description: "c", Triggers: []Trigger{{Tool: "command_run"}}},
		"说明为空":      {Name: "n", Triggers: []Trigger{{Tool: "command_run"}}},
		"名称过长":      {Name: strings.Repeat("名", MaxRuleNameRunes+1), Description: "c", Triggers: []Trigger{{Tool: "command_run"}}},
		"说明过长":      {Name: "n", Description: strings.Repeat("说", MaxRuleDescriptionRunes+1), Triggers: []Trigger{{Tool: "command_run"}}},
		"没有触发条件":    ok(),
		"触发条件过多":    ok(manyTriggers...),
		"未知工具":      ok(Trigger{Tool: "file_read"}),
		"未知参数":      ok(cond("cookie", MatchContains, "x")),
		"任意工具点名参数":  ok(Trigger{Conditions: []Condition{{Field: "url", Match: MatchContains, Values: []string{"x"}}}}),
		"匹配方式未知":    ok(cond("url", Match("prefix"), "x")),
		"正则写错":      ok(cond("url", MatchRegex, "a(")),
		"是的值不在取值里":  ok(cond("method", MatchIs, "PATCH")),
		"没有值":       ok(cond("url", MatchContains)),
		"值全是空白":     ok(cond("url", MatchContains, " ", "")),
		"值过长":       ok(cond("url", MatchContains, strings.Repeat("长", MaxValueRunes+1))),
		"值过多":       ok(cond("url", MatchContains, manyValues...)),
		"参数条件过多":    ok(Trigger{Tool: "command_run", Conditions: manyConds}),
		"点名了空的场景列表": {Name: "n", Description: "c", Triggers: []Trigger{{Tool: "command_run"}}, Scenarios: []string{" "}},
	} {
		_, err := bad.Normalize(testCatalog)
		assert.ErrorIs(t, err, ErrInvalid, name)
	}
}

// 匹配：「是」「包含」不分大小写，正则区分（要忽略写 (?i)）；空工具 = 任意工具，空参数 = 任意
// 参数（其中一个满足即可）；一条触发条件里的参数条件全部满足才算，几条触发条件满足其一即可。
func TestRuleMatch(t *testing.T) {
	post := registry.Operation{Tool: "http_request", Fields: map[string]string{
		"method": "POST", "url": "http://127.0.0.1/Admin/users", "body": "name=x",
	}}
	get := registry.Operation{Tool: "http_request", Fields: map[string]string{"method": "GET", "url": "http://127.0.0.1/"}}
	cmd := registry.Operation{Tool: "command_run", Fields: map[string]string{"command": "rm -rf /tmp/x"}}

	rule := func(ts ...Trigger) Rule { return Rule{Code: "H1", Triggers: ts} }
	c := func(field string, m Match, vs ...string) Condition {
		return Condition{Field: field, Match: m, Values: vs}
	}
	cases := []struct {
		name string
		rule Rule
		op   registry.Operation
		want bool
	}{
		{"是：不分大小写", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("method", MatchIs, "post")}}), post, true},
		{"是：整值相等", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("method", MatchIs, "POS")}}), post, false},
		{"包含：不分大小写", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("url", MatchContains, "/admin/")}}), post, true},
		{"包含：多个值其一", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("url", MatchContains, "/x", "users")}}), post, true},
		{"正则：区分大小写", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("url", MatchRegex, "/admin/")}}), post, false},
		{"正则：(?i) 忽略大小写", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("url", MatchRegex, `(?i)/admin/\w+`)}}), post, true},
		{"工具不同", rule(Trigger{Tool: "command_run", Conditions: []Condition{c("command", MatchContains, "post")}}), post, false},
		{"没有条件：工具的每一次操作", rule(Trigger{Tool: "command_run"}), cmd, true},
		{"任意工具：任意参数", rule(Trigger{Conditions: []Condition{c("", MatchContains, "rm -rf")}}), cmd, true},
		{"任意参数：其中一个满足即可", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("", MatchContains, "name=")}}), post, true},
		{"没有的参数按空串比", rule(Trigger{Tool: "http_request", Conditions: []Condition{c("body", MatchContains, "x")}}), get, false},
		{"同一条里全部满足", rule(Trigger{Tool: "http_request", Conditions: []Condition{
			c("method", MatchIs, "POST"), c("url", MatchContains, "admin"),
		}}), post, true},
		{"同一条里一个不满足即不算", rule(Trigger{Tool: "http_request", Conditions: []Condition{
			c("method", MatchIs, "POST"), c("url", MatchContains, "admin"),
		}}), get, false},
		{"几条触发条件满足其一", rule(
			Trigger{Tool: "http_request", Conditions: []Condition{c("method", MatchIs, "DELETE")}},
			Trigger{Tool: "command_run"},
		), cmd, true},
	}
	for _, tc := range cases {
		_, got := tc.rule.Match(tc.op)
		assert.Equal(t, tc.want, got, tc.name)
	}

	// 返回满足的那一条
	second := Trigger{Tool: "command_run"}
	tr, ok := rule(Trigger{Tool: "http_request"}, second).Match(cmd)
	require.True(t, ok)
	assert.Equal(t, second, tr)
}

func TestTriggerDescribe(t *testing.T) {
	assert.Equal(t, "command_run 的每一次操作", Trigger{Tool: "command_run"}.Describe())
	assert.Equal(t, "任意工具 的 任意参数 匹配正则 a 或 b", Trigger{Conditions: []Condition{
		{Match: MatchRegex, Values: []string{"a", "b"}},
	}}.Describe())
	assert.Equal(t, "http_request 的 method 是 POST，且 url 包含 /admin", Trigger{Tool: "http_request", Conditions: []Condition{
		{Field: "method", Match: MatchIs, Values: []string{"POST"}},
		{Field: "url", Match: MatchContains, Values: []string{"/admin"}},
	}}.Describe())
}

func TestRenderRules(t *testing.T) {
	assert.Empty(t, RenderRules(nil))
	assert.Equal(t, "<approval_rules>\n- H1「写操作」：改动目标数据之前\n</approval_rules>",
		RenderRules([]Rule{{Code: "H1", Name: "写操作", Description: "改动目标数据之前"}}))
}

// 一条规则的长度是名称加说明；启用的合计有上限（理由同通用约束），停用的与被删除的不占额度。
func TestCheckRulesTotal(t *testing.T) {
	const each = 3 + MaxRuleDescriptionRunes // 「写操作」加一段顶格的说明
	others := make([]Rule, MaxRulesTotalRunes/each)
	for i := range others {
		others[i] = Rule{Name: "写操作", Description: strings.Repeat("约", MaxRuleDescriptionRunes), Enabled: true}
	}
	rest := MaxRulesTotalRunes - each*len(others)
	deleted := Rule{Name: "删", Description: strings.Repeat("约", MaxRuleDescriptionRunes), Enabled: true, Deleted: true}

	with := func(extra ...Rule) []Rule { return append(append([]Rule(nil), others...), extra...) }

	require.NoError(t, CheckRulesTotal(with(Rule{Name: "甲", Description: strings.Repeat("约", rest-1), Enabled: true})), "正好到上限")
	require.ErrorIs(t, CheckRulesTotal(with(Rule{Name: "甲乙", Description: strings.Repeat("约", rest-1), Enabled: true})), ErrInvalid)
	assert.NoError(t, CheckRulesTotal(with(Rule{Name: "写操作", Description: strings.Repeat("约", MaxRuleDescriptionRunes)})), "停用的不占额度")
	assert.NoError(t, CheckRulesTotal(with(deleted, Rule{Name: "甲", Description: strings.Repeat("约", rest-1), Enabled: true})),
		"被删除的出厂规则不占额度")
}

// 上限的边界语义是「恰好等于放行，超过才拒」：贴线的输入逐项锁住——校验只测超限不测
// 贴线时，边界漂移（> 漂成 >=）不会被任何用例发现。
func TestRuleDraftNormalize_LimitsAdmitExactFit(t *testing.T) {
	conds := make([]Condition, MaxConditions)
	for i := range conds {
		conds[i] = Condition{Field: "command", Match: MatchIs, Values: []string{strings.Repeat("值", MaxValueRunes)}}
	}
	vals := make([]string, MaxValues)
	for i := range vals {
		vals[i] = fmt.Sprintf("v%d", i)
	}
	_, err := RuleDraft{
		Name:        strings.Repeat("名", MaxRuleNameRunes),
		Description: strings.Repeat("述", MaxRuleDescriptionRunes),
		Triggers: []Trigger{
			{Tool: "command_run", Conditions: conds},
			{Tool: "http_request", Conditions: []Condition{{Field: "url", Match: MatchIs, Values: vals}}},
		},
	}.Normalize(testCatalog)
	require.NoError(t, err, "名称、说明、条件数、值长、值数全部恰好顶格应放行")
}

// 「是」的条件在参数缺席时不是「任意参数」：字段为 nil 走归一的另一路，不得解引用。
func TestConditionNormalize_NilFieldWithNonIsMatch(t *testing.T) {
	d, err := RuleDraft{
		Name: "n", Description: "c",
		Triggers: []Trigger{{Tool: "command_run", Conditions: []Condition{
			{Match: MatchContains, Values: []string{"rm -rf"}},
		}}},
	}.Normalize(testCatalog)
	require.NoError(t, err)
	assert.Empty(t, d.Triggers[0].Conditions[0].Field, "「包含」不限参数：字段留空（任意参数）")
}
