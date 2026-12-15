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
	// 删除返回被删的那一条：行已经不在了，审计靠它记下删的是哪一条
	deletedConstraint, err := s.DeleteStandingConstraint(ctx, c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deletedConstraint.ID != c1.ID || deletedConstraint.Code != c1.Code || deletedConstraint.Body != "不得删除目标数据" || !deletedConstraint.Enabled {
		t.Fatalf("删除应返回被删的约束: %+v", deletedConstraint)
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
	if _, err := s.DeleteStandingConstraint(ctx, c1.ID); !errors.Is(err, constraint.ErrNotFound) {
		t.Fatalf("删除不存在的约束应 ErrNotFound: %v", err)
	}
}

// 审批规则：点名的场景必须存在；被规则点名的场景不能删除（删了只点名它的规则会变成全部
// 任务适用），但可以停用。
func TestApprovalRules_ScenarioReferences(t *testing.T) {
	s, ctx := newTestStore(t)
	if _, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "n", Description: "c", Triggers: cmdTrigger, Scenarios: []string{"nope"}, Enabled: true}); !errors.Is(err, approval.ErrInvalid) {
		t.Fatalf("点名不存在的场景应按不合法拒绝: %v", err)
	}
	if _, err := s.CreateScenario(ctx, scenariostore.Scenario{Code: "audit", Name: "代码审计", Body: "要点", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	rule, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "运行脚本", Description: "运行项目自带脚本之前", Triggers: cmdTrigger, Scenarios: []string{"audit"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteScenario(ctx, "audit"); !errors.Is(err, scenariostore.ErrInUse) {
		t.Fatalf("被规则点名的场景不能删除: %v", err)
	}
	if _, err := s.PatchScenario(ctx, "audit", override.Document{"enabled": json.RawMessage("false")}); err != nil {
		t.Fatalf("被规则点名的场景可以停用: %v", err)
	}
	if _, err := s.UpdateApprovalRule(ctx, rule.ID, approval.RuleDraft{Name: "运行脚本", Description: "运行项目自带脚本之前", Triggers: cmdTrigger, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteScenario(ctx, "audit"); err != nil {
		t.Fatalf("规则不再点名后场景可以删除: %v", err)
	}
	rules, err := s.ApprovalRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].Scenarios != nil {
		t.Fatalf("改成全部任务适用后应读到最新: %+v", rules)
	}
	if _, err := s.UpdateApprovalRule(ctx, "00000000-0000-4000-8000-000000000000", approval.RuleDraft{Name: "n", Description: "c", Triggers: cmdTrigger}); !errors.Is(err, approval.ErrRuleNotFound) {
		t.Fatalf("修改不存在的规则应 ErrRuleNotFound: %v", err)
	}
}

// cmdTrigger 是 command_run 每一次操作的触发条件。
var cmdTrigger = []approval.Trigger{{Tool: "command_run"}}

// 规则内容按工具目录校验：工具与参数须在目录里，正则写得对；归一之后落库，读回的就是归一后的。
func TestApprovalRules_TriggersValidatedAgainstCatalog(t *testing.T) {
	s, ctx := newTestStore(t)
	for name, ts := range map[string][]approval.Trigger{
		"未知工具": {{Tool: "file_read"}},
		"未知参数": {{Tool: "http_request", Conditions: []approval.Condition{{Field: "cookie", Match: approval.MatchContains, Values: []string{"x"}}}}},
		"正则写错": {{Tool: "command_run", Conditions: []approval.Condition{{Field: "command", Match: approval.MatchRegex, Values: []string{"a("}}}}},
	} {
		if _, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "n", Description: "c", Triggers: ts, Enabled: true}); !errors.Is(err, approval.ErrInvalid) {
			t.Fatalf("%s 应按不合法拒绝: %v", name, err)
		}
	}
	r, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: " 删除请求 ", Description: "改数据之前", Enabled: true,
		Triggers: []approval.Trigger{{Tool: "http_request", Conditions: []approval.Condition{
			{Field: "method", Match: approval.MatchIs, Values: []string{"delete"}},
		}}}})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := s.ApprovalRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].ID != r.ID || rules[0].Name != "删除请求" || rules[0].Builtin ||
		rules[0].Triggers[0].Conditions[0].Values[0] != "DELETE" {
		t.Fatalf("读回的应是归一后的规则: %+v", rules)
	}
	if len(s.OperationCatalog()) == 0 {
		t.Fatal("规则页据工具目录让人选工具与参数")
	}
}

// 出厂规则同步进表：全部写入、都停用（由部署方自行启用）；再同步不重复写、不改回用户的启停。改过的
// 标为改过、同步不覆盖；删除的留标记（不生效、同步不补回），可恢复成出厂内容。自建规则没有
// 标识（code 为空），同步不碰它。
func TestApprovalRules_BuiltinSyncEditDeleteRestore(t *testing.T) {
	s, ctx := newTestStore(t)
	custom, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "自建", Description: "自己写的", Triggers: cmdTrigger, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	seeds := BuiltinApprovalRules()
	resync := func() {
		t.Helper()
		if _, err := s.rules.SyncBuiltins(ctx, seeds); err != nil {
			t.Fatalf("同步出厂规则: %v", err)
		}
		if err := s.cache.Invalidate(ctx, keyApprovalRules); err != nil {
			t.Fatal(err)
		}
	}
	bySeed := func() map[string]approval.Rule {
		t.Helper()
		rules, err := s.ApprovalRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]approval.Rule{}
		for _, r := range rules {
			key := "custom"
			if r.SeedCode != nil {
				key = *r.SeedCode
			}
			out[key] = r
		}
		return out
	}

	resync()
	got := bySeed()
	if len(got) != len(seeds)+1 {
		t.Fatalf("出厂规则应全部写入（另有一条自建）: %d 条", len(got))
	}
	seedDescription := map[string]string{}
	for _, seed := range seeds {
		seedDescription[seed.Code] = seed.Description
		r, ok := got[seed.Code]
		if !ok || !r.Builtin || r.Modified || r.Deleted || r.Name != seed.Name || r.Enabled {
			t.Fatalf("出厂规则 %s 写入不符: %+v", seed.Code, r)
		}
	}
	if c := got["custom"]; c.ID != custom.ID || c.Builtin || c.Name != "自建" {
		t.Fatalf("自建规则不受同步影响: %+v", c)
	}

	// 用户启用一条出厂规则：内容没改，不算改过；再同步不改回停用、不重复写入
	pw := got["power-off"]
	if _, err := s.UpdateApprovalRule(ctx, pw.ID, approval.RuleDraft{Name: pw.Name, Description: pw.Description, Triggers: pw.Triggers, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// 改过一条出厂规则的说明：标为改过，同步不覆盖
	flood := got["flood"]
	if _, err := s.UpdateApprovalRule(ctx, flood.ID, approval.RuleDraft{Name: flood.Name, Description: "改过的说明", Triggers: flood.Triggers, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	resync()
	got = bySeed()
	if len(got) != len(seeds)+1 {
		t.Fatalf("再同步不重复写入: %d 条", len(got))
	}
	if r := got["power-off"]; !r.Enabled || r.Modified {
		t.Fatalf("用户的启停不被同步改回，只改启停不算改过: %+v", r)
	}
	if r := got["flood"]; !r.Modified || r.Description != "改过的说明" {
		t.Fatalf("改过的出厂规则标为改过、同步不覆盖: %+v", r)
	}

	// 删除出厂规则：留标记、不生效；同步不补回；恢复成出厂内容
	if _, err := s.RestoreApprovalRule(ctx, flood.ID); !errors.Is(err, approval.ErrRuleNotFound) {
		t.Fatalf("没被删除的规则不能恢复: %v", err)
	}
	// 删除返回被删的那一条（出厂规则带着刚打上的删除标记）：审计靠它记下删的是哪一条
	deletedRule, err := s.DeleteApprovalRule(ctx, flood.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deletedRule.ID != flood.ID || deletedRule.Code != flood.Code || deletedRule.Description != "改过的说明" || !deletedRule.Builtin || !deletedRule.Deleted {
		t.Fatalf("删除应返回被删的规则（用户改过的说明也在）: %+v", deletedRule)
	}
	resync()
	if r := bySeed()["flood"]; !r.Deleted || r.AppliesTo(nil) {
		t.Fatalf("删除的出厂规则留标记、不生效、同步不补回: %+v", r)
	}
	if _, err := s.DeleteApprovalRule(ctx, flood.ID); !errors.Is(err, approval.ErrRuleNotFound) {
		t.Fatalf("已删除的不能再删: %v", err)
	}
	if _, err := s.UpdateApprovalRule(ctx, flood.ID, approval.RuleDraft{Name: "n", Description: "c", Triggers: cmdTrigger}); !errors.Is(err, approval.ErrRuleNotFound) {
		t.Fatalf("已删除的不能修改: %v", err)
	}
	// 恢复返回恢复之前那一行（编号与名称）：审计靠它认出恢复的是哪一条
	restoredRule, err := s.RestoreApprovalRule(ctx, flood.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restoredRule.ID != flood.ID || restoredRule.Code != flood.Code || restoredRule.Name == "" {
		t.Fatalf("恢复应返回被恢复的规则: %+v", restoredRule)
	}
	if r := bySeed()["flood"]; r.Deleted || r.Enabled || r.Modified || r.Description != seedDescription["flood"] || r.ID != flood.ID {
		t.Fatalf("恢复成出厂内容（与出厂写入时一样停用、没改过、编号不变）: %+v", r)
	}

	// 批量：全部出厂规则一次启用（合计不超上限），再一次停用；被删除的不改
	// 规则经缓存读回时不带种子标识（SeedCode 不进 JSON），这里按 Builtin 认出厂规则、直接读列表
	rulesNow := func() []approval.Rule {
		t.Helper()
		rules, err := s.ApprovalRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}
	var builtinIDs []string
	for _, r := range rulesNow() {
		if r.Builtin && !r.Deleted {
			builtinIDs = append(builtinIDs, r.ID)
		}
	}
	changed, err := s.SetApprovalRulesEnabled(ctx, builtinIDs, true)
	if err != nil || len(changed) != len(seeds)-1 {
		t.Fatalf("批量启用（power-off 已经启用，不计）: %d %v", len(changed), err)
	}
	for _, r := range changed { // 返回的是改完之后的各行（审计据此记下改的是哪一条）
		if !r.Enabled || r.Code == "" {
			t.Fatalf("批量启用返回的规则应带着改完之后的启停与编号: %+v", r)
		}
	}
	for _, r := range rulesNow() {
		if r.Builtin && !r.Enabled {
			t.Fatalf("批量启用之后 %s 仍停用", r.Code)
		}
	}
	if changed, err = s.SetApprovalRulesEnabled(ctx, builtinIDs, false); err != nil || len(changed) != len(seeds) {
		t.Fatalf("批量停用: %d %v", len(changed), err)
	}
	for _, r := range changed {
		if r.Enabled {
			t.Fatalf("批量停用返回的规则应是停用: %+v", r)
		}
	}
	// 启用后超出合计上限：一条都不改
	long, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "长", Description: strings.Repeat("长", approval.MaxRuleDescriptionRunes), Triggers: cmdTrigger})
	if err != nil {
		t.Fatal(err)
	}
	var fillers []string
	for i := 0; i < approval.MaxRulesTotalRunes/approval.MaxRuleDescriptionRunes; i++ {
		f, err := s.CreateApprovalRule(ctx, approval.RuleDraft{Name: "填", Description: strings.Repeat("填", approval.MaxRuleDescriptionRunes), Triggers: cmdTrigger})
		if err != nil {
			t.Fatal(err)
		}
		fillers = append(fillers, f.ID)
	}
	if _, err := s.SetApprovalRulesEnabled(ctx, append(fillers, long.ID), true); !errors.Is(err, approval.ErrInvalid) {
		t.Fatalf("批量启用超出合计上限应拒绝: %v", err)
	}
	batch := map[string]bool{long.ID: true}
	for _, id := range fillers {
		batch[id] = true
	}
	for _, r := range rulesNow() {
		if batch[r.ID] && r.Enabled {
			t.Fatalf("超出上限的批量启用不改任何一条: %+v", r)
		}
	}
	// 批量删除：出厂的留标记，自建的直接删；返回被删的各条（按编号排，出厂的带着删除标记）
	gone, err := s.DeleteApprovalRules(ctx, append(fillers, long.ID, builtinIDs[0]))
	if err != nil || len(gone) != len(fillers)+2 {
		t.Fatalf("批量删除: %d %v", len(gone), err)
	}
	marked, customs := 0, 0
	for _, r := range gone {
		if r.Builtin {
			if !r.Deleted || r.ID != builtinIDs[0] {
				t.Fatalf("批量删除返回的出厂规则应带着删除标记: %+v", r)
			}
			marked++
		} else {
			customs++
		}
	}
	if marked != 1 || customs != len(fillers)+1 {
		t.Fatalf("批量删除应返回一条出厂规则与全部自建规则: 出厂 %d、自建 %d", marked, customs)
	}
	if r := rulesNow(); len(r) != len(seeds)+1 {
		t.Fatalf("批量删除后自建的没了、出厂的留标记（另有一条自建）: %d 条", len(r))
	}

	// 自建规则直接删除，返回被删的那一条
	goneCustom, err := s.DeleteApprovalRule(ctx, custom.ID)
	if err != nil {
		t.Fatal(err)
	}
	if goneCustom.ID != custom.ID || goneCustom.Builtin || goneCustom.Name == "" {
		t.Fatalf("删除应返回被删的自建规则: %+v", goneCustom)
	}
	if _, ok := bySeed()["custom"]; ok {
		t.Fatal("自建规则直接删除")
	}
	if _, err := s.RestoreApprovalRule(ctx, custom.ID); !errors.Is(err, approval.ErrRuleNotFound) {
		t.Fatalf("删掉的自建规则无从恢复: %v", err)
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

	each := approval.RuleDraft{Name: "写操作", Description: strings.Repeat("约", approval.MaxRuleDescriptionRunes), Triggers: cmdTrigger, Enabled: true}
	for i := 0; i < approval.MaxRulesTotalRunes/(utf8.RuneCountInString(each.Name)+approval.MaxRuleDescriptionRunes); i++ {
		if _, err := s.CreateApprovalRule(ctx, each); err != nil {
			t.Fatalf("第 %d 条审批规则（合计未超上限）应能写入: %v", i+1, err)
		}
	}
	if _, err := s.CreateApprovalRule(ctx, each); !errors.Is(err, approval.ErrInvalid) {
		t.Fatalf("规则合计超上限应按不合法拒绝: %v", err)
	}
}
