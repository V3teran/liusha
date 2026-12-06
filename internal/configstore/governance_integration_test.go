//go:build integration

package configstore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/scenariostore"
)

// 通用约束：编号建立时分配、删除后不复用；读经缓存，写后失效，读到的就是最新的。
func TestStandingConstraints_LifecycleAndStableCodes(t *testing.T) {
	s, ctx := newTestStore(t)
	if _, err := s.CreateStandingConstraint(ctx, " ", true); !errors.Is(err, constraint.ErrInvalid) {
		t.Fatalf("空约束应按不合法拒绝: %v", err)
	}
	c1, err := s.CreateStandingConstraint(ctx, "不得删除目标数据", true)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := s.CreateStandingConstraint(ctx, "只在工作时间操作", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StandingConstraints(ctx); err != nil { // 预热缓存
		t.Fatal(err)
	}
	if err := s.DeleteStandingConstraint(ctx, c1.ID); err != nil {
		t.Fatal(err)
	}
	c3, err := s.CreateStandingConstraint(ctx, "第三条", false)
	if err != nil {
		t.Fatal(err)
	}
	if c3.Code == c1.Code || c3.Code == c2.Code {
		t.Fatalf("编号不得复用: %s %s %s", c1.Code, c2.Code, c3.Code)
	}
	if _, err := s.UpdateStandingConstraint(ctx, c2.ID, "改过的", false); err != nil {
		t.Fatal(err)
	}
	list, err := s.StandingConstraints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Code != c2.Code || list[0].Body != "改过的" || list[0].Enabled {
		t.Fatalf("写后应读到最新（缓存已失效）: %+v", list)
	}
	if err := s.DeleteStandingConstraint(ctx, c1.ID); !errors.Is(err, constraint.ErrNotFound) {
		t.Fatalf("删除不存在的约束应 ErrNotFound: %v", err)
	}
}

// 审批规则：点名的场景必须存在；被规则点名的场景不能删除（删了只点名它的规则会变成全部
// 任务适用），但可以停用。
func TestApprovalRules_ScenarioReferences(t *testing.T) {
	s, ctx := newTestStore(t)
	if _, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "n", Condition: "c", Scenarios: []string{"nope"}, Enabled: true}); !errors.Is(err, approval.ErrInvalid) {
		t.Fatalf("点名不存在的场景应按不合法拒绝: %v", err)
	}
	if _, err := s.CreateScenario(ctx, scenariostore.Scenario{Code: "audit", Name: "代码审计", Body: "要点", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	rule, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "运行脚本", Condition: "运行项目自带脚本之前", Scenarios: []string{"audit"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteScenario(ctx, "audit"); !errors.Is(err, scenariostore.ErrInUse) {
		t.Fatalf("被规则点名的场景不能删除: %v", err)
	}
	if _, err := s.PatchScenario(ctx, "audit", override.Document{"enabled": json.RawMessage("false")}); err != nil {
		t.Fatalf("被规则点名的场景可以停用: %v", err)
	}
	if _, err := s.UpdateApprovalRule(ctx, rule.ID, approval.RuleDraft{Name: "运行脚本", Condition: "运行项目自带脚本之前", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteScenario(ctx, "audit"); err != nil {
		t.Fatalf("规则不再点名后场景可以删除: %v", err)
	}
	rules, err := s.ApprovalRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].Scenarios != nil {
		t.Fatalf("改成全部任务适用后应读到最新: %+v", rules)
	}
	if _, err := s.UpdateApprovalRule(ctx, "00000000-0000-4000-8000-000000000000", approval.RuleDraft{Name: "n", Condition: "c"}); !errors.Is(err, approval.ErrRuleNotFound) {
		t.Fatalf("修改不存在的规则应 ErrRuleNotFound: %v", err)
	}
}

// 启用的通用约束与审批规则合计各有上限：条数不设限、只限单条的话，堆多了约束块（规则块）就把
// 系统提示词顶过单条消息的硬上限，所有任务一起失败。正好到上限可以，超了按不合法拒绝；停用的
// 不占额度；修改不把自己重复计入。
func TestGovernance_TotalLimits(t *testing.T) {
	s, ctx := newTestStore(t)

	long := strings.Repeat("约", constraint.MaxStandingRunes)
	var last constraint.Standing
	for i := 0; i < constraint.MaxStandingTotalRunes/constraint.MaxStandingRunes; i++ {
		var err error
		if last, err = s.CreateStandingConstraint(ctx, long, true); err != nil {
			t.Fatalf("第 %d 条通用约束（合计正好到上限）应能写入: %v", i+1, err)
		}
	}
	if _, err := s.StandingConstraints(ctx); err != nil {
		t.Fatal(err) // 预热缓存：之后的核对读的是缓存里的其余条目
	}
	if _, err := s.CreateStandingConstraint(ctx, "再多一条", true); !errors.Is(err, constraint.ErrInvalid) {
		t.Fatalf("合计超上限应按不合法拒绝: %v", err)
	}
	if _, err := s.CreateStandingConstraint(ctx, long, false); err != nil {
		t.Fatalf("停用的不占额度: %v", err)
	}
	if _, err := s.UpdateStandingConstraint(ctx, last.ID, "短", true); err != nil {
		t.Fatalf("修改不把自己重复计入: %v", err)
	}

	each := approval.RuleDraft{Name: "写操作", Condition: strings.Repeat("约", approval.MaxRuleConditionRunes), Enabled: true}
	for i := 0; i < approval.MaxRulesTotalRunes/(utf8.RuneCountInString(each.Name)+approval.MaxRuleConditionRunes); i++ {
		if _, err := s.CreateApprovalRule(ctx, each); err != nil {
			t.Fatalf("第 %d 条审批规则（合计未超上限）应能写入: %v", i+1, err)
		}
	}
	if _, err := s.CreateApprovalRule(ctx, each); !errors.Is(err, approval.ErrInvalid) {
		t.Fatalf("规则合计超上限应按不合法拒绝: %v", err)
	}
}
