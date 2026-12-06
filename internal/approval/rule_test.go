package approval

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 适用场景：nil = 全部任务（含无场景的）；点名了场景的只适用于这些场景的任务；停用的不适用。
func TestRuleAppliesTo(t *testing.T) {
	pentest, ctf := "pentest", "ctf"
	all := Rule{Code: "H1", Enabled: true}
	scoped := Rule{Code: "H2", Enabled: true, Scenarios: []string{"pentest"}}
	disabled := Rule{Code: "H3", Enabled: false}

	assert.True(t, all.AppliesTo(nil))
	assert.True(t, all.AppliesTo(&ctf))
	assert.True(t, scoped.AppliesTo(&pentest))
	assert.False(t, scoped.AppliesTo(&ctf))
	assert.False(t, scoped.AppliesTo(nil), "无场景的任务只适用对全部任务生效的规则")
	assert.False(t, disabled.AppliesTo(&pentest))
	assert.Equal(t, []Rule{all, scoped}, Applicable([]Rule{all, scoped, disabled}, &pentest))
}

func TestRuleDraftNormalize(t *testing.T) {
	d, err := RuleDraft{Name: " 写操作 ", Condition: " 改动目标数据之前 ", Scenarios: []string{"ctf", " pentest", "ctf"}}.Normalize()
	require.NoError(t, err)
	assert.Equal(t, "写操作", d.Name)
	assert.Equal(t, "改动目标数据之前", d.Condition)
	assert.Equal(t, []string{"ctf", "pentest"}, d.Scenarios, "去重排序")

	d, err = RuleDraft{Name: "n", Condition: "c"}.Normalize()
	require.NoError(t, err)
	assert.Nil(t, d.Scenarios, "不点名场景 = 全部任务")

	for name, bad := range map[string]RuleDraft{
		"名称为空":      {Condition: "c"},
		"条件为空":      {Name: "n"},
		"名称过长":      {Name: strings.Repeat("名", MaxRuleNameRunes+1), Condition: "c"},
		"条件过长":      {Name: "n", Condition: strings.Repeat("条", MaxRuleConditionRunes+1)},
		"点名了空的场景列表": {Name: "n", Condition: "c", Scenarios: []string{" "}},
	} {
		_, err := bad.Normalize()
		assert.ErrorIs(t, err, ErrInvalid, name)
	}
}

// 申请必须引用一条适用的规则并写明理由；没有规则时明确告知不需要申请。
func TestCite(t *testing.T) {
	rules := []Rule{{Code: "H1", Name: "写操作", Enabled: true}}
	r, reason, err := Cite(rules, " H1 ", " 要改数据 ")
	require.NoError(t, err)
	assert.Equal(t, "H1", r.Code)
	assert.Equal(t, "要改数据", reason)

	_, _, err = Cite(rules, "H2", "r")
	require.ErrorIs(t, err, ErrRequest)
	assert.Contains(t, err.Error(), "H1", "列出能引用的规则")
	_, _, err = Cite(rules, "H1", "")
	assert.ErrorIs(t, err, ErrRequest)
	_, _, err = Cite(nil, "H1", "r")
	require.ErrorIs(t, err, ErrRequest)
	assert.Contains(t, err.Error(), "不需要申请")
}

func TestRenderRules(t *testing.T) {
	assert.Equal(t, "", RenderRules(nil))
	assert.Equal(t, "<approval_rules>\n- H1「写操作」：改动目标数据之前\n</approval_rules>",
		RenderRules([]Rule{{Code: "H1", Name: "写操作", Condition: "改动目标数据之前"}}))
}

// 一条规则的长度是名称加触发条件；启用的合计有上限（理由同通用约束），停用的不占额度。
func TestCheckRulesTotal(t *testing.T) {
	const each = 3 + MaxRuleConditionRunes // 「写操作」加一段顶格的触发条件
	others := make([]Rule, MaxRulesTotalRunes/each)
	for i := range others {
		others[i] = Rule{Name: "写操作", Condition: strings.Repeat("约", MaxRuleConditionRunes), Enabled: true}
	}
	rest := MaxRulesTotalRunes - each*len(others)

	assert.NoError(t, CheckRulesTotal(others, RuleDraft{Name: "甲", Condition: strings.Repeat("约", rest-1), Enabled: true}), "正好到上限")
	assert.ErrorIs(t, CheckRulesTotal(others, RuleDraft{Name: "甲乙", Condition: strings.Repeat("约", rest-1), Enabled: true}), ErrInvalid)
	assert.NoError(t, CheckRulesTotal(others, RuleDraft{Name: "写操作", Condition: strings.Repeat("约", MaxRuleConditionRunes)}), "停用的不占额度")
}
