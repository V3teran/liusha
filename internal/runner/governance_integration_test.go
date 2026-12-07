//go:build integration

package runner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/task"
)

// 规则适用按任务行的场景快照判定，不查活场景表：点名声明的规则只适用于场景快照对得上的任务；
// 无场景的任务只用对全部任务生效的规则；场景之后被停用，规则对已建任务照常适用（任务看的是建
// 任务时的快照）。停用的规则对谁都不适用。
func TestApprovalRuleSource_AppliesByTaskScenarioSnapshot(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	cfg := configstore.New(pool, cachestore.New(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 0), configstore.ToolCatalogFrom(nil))

	if _, err := cfg.CreateScenario(ctx, scenariostore.Scenario{Code: "audit", Name: "代码审计", Body: "要点", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// 任意工具、任意参数的触发条件不依赖工具目录
	anyField := []approval.Trigger{{Conditions: []approval.Condition{{Match: approval.MatchContains, Values: []string{"x"}}}}}
	for _, d := range []approval.RuleDraft{
		{Name: "写操作", Description: "改动目标数据之前", Triggers: anyField, Enabled: true},
		{Name: "跑脚本", Description: "运行项目自带脚本之前", Triggers: anyField, Scenarios: []string{"audit"}, Enabled: true},
		{Name: "停用的", Description: "不会生效", Triggers: anyField, Enabled: false},
	} {
		if _, err := cfg.CreateApprovalRule(ctx, d); err != nil {
			t.Fatalf("建规则 %s: %v", d.Name, err)
		}
	}
	if _, err := cfg.PatchScenario(ctx, "audit", override.Document{"enabled": json.RawMessage("false")}); err != nil {
		t.Fatalf("停用场景: %v", err)
	}

	h := &Handler{CfgStore: cfg}
	codesOf := func(tk task.Task) []string {
		rules, err := h.approvalRuleSource(tk)(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, r := range rules {
			codes = append(codes, r.Code)
		}
		return codes
	}
	audit := task.Scenario{Code: "audit"}
	pentest := task.Scenario{Code: "pentest"}

	if got := codesOf(task.Task{}); len(got) != 1 || got[0] != "H1" {
		t.Fatalf("无场景的任务只用对全部任务生效的规则，得 %v", got)
	}
	if got := codesOf(task.Task{Scenario: &audit}); len(got) != 2 || got[0] != "H1" || got[1] != "H2" {
		t.Fatalf("场景快照是 audit 的任务适用 H1 与点名的 H2（场景后来停用不影响已建任务），得 %v", got)
	}
	if got := codesOf(task.Task{Scenario: &pentest}); len(got) != 1 || got[0] != "H1" {
		t.Fatalf("别的场景的任务不适用点名 audit 的规则，得 %v", got)
	}
}
