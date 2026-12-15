package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/skillstore"
	"github.com/V3teran/liusha/internal/toolstore"
)

// 出厂可自定义的四类内容（智能体、场景、技能、系统设置）与工具装配的写操作审计。口径一致：
//   - 修改、恢复出厂、处置记各字段写入前后的值（changes），长文本只留预览；
//   - 生效值没变的写入不算发生过的操作，不落；
//   - 新建、删除、恢复内置记内容的身份（名称、说明与正文的预览）；
//   - 没做成的（不存在、被引用、自建的没有出厂内容、校验不过）不落。

// 修改智能体落 agent.set，恢复出厂落 agent.reset，详情都是各字段写入前后的值。
func TestAgentWrites_Audited(t *testing.T) {
	def := agent.Config{MaxIterations: 50, Skills: []string{}}
	cfg := &fakeConfig{
		agents:   []agent.Agent{{Code: "planner", Name: "规划者", Config: def}},
		defaults: map[string]agent.Config{"planner": def},
	}
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{ConfigStore: cfg}, aud)

	if code, resp := do(http.MethodPatch, "/agents/planner", map[string]any{"max_iterations": 200, "skills": map[string]any{"on": []any{"bac"}}}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionAgentSet, "agent", "planner", map[string]any{"changes": map[string]any{
		"max_iterations": change(float64(50), float64(200)),
		"skills":         change([]any{}, []any{"bac"}),
	}})

	// 改回同样的值：生效值没变
	if code, _ := do(http.MethodPatch, "/agents/planner", map[string]any{"max_iterations": 200}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "改回同样的值")

	// 章程这类长文本只留预览
	charter := strings.Repeat("章", 300)
	if code, _ := do(http.MethodPatch, "/agents/planner", map[string]any{"charter": charter}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionAgentSet, "agent", "planner", map[string]any{"changes": map[string]any{
		"charter": change("", audit.Preview(charter)),
	}})

	// 恢复一个字段
	if code, _ := do(http.MethodDelete, "/agents/planner/overrides/max_iterations", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionAgentReset, "agent", "planner", map[string]any{"changes": map[string]any{
		"max_iterations": change(float64(200), float64(50)),
	}})

	// 整个恢复出厂：剩下改过的两处回到出厂值
	if code, _ := do(http.MethodDelete, "/agents/planner/overrides", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionAgentReset, "agent", "planner", map[string]any{"changes": map[string]any{
		"charter": change(audit.Preview(charter), ""),
		"skills":  change([]any{"bac"}, []any{}),
	}})

	// 已经是出厂值：没什么可恢复的
	if code, _ := do(http.MethodDelete, "/agents/planner/overrides", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "没什么可恢复的")

	// 没做成的：智能体不存在、校验不过、空修改
	if code, _ := do(http.MethodPatch, "/agents/ghost", map[string]any{"max_iterations": 1}); code != http.StatusNotFound {
		t.Fatalf("不存在的智能体应 404，得 %d", code)
	}
	if code, _ := do(http.MethodPatch, "/agents/planner", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("空修改应 400，得 %d", code)
	}
	cfg.patchErr = override.ErrInvalid
	if code, _ := do(http.MethodPatch, "/agents/planner", map[string]any{"max_iterations": 1}); code != http.StatusBadRequest {
		t.Fatalf("校验不过应 400，得 %d", code)
	}
	assertNoAudit(t, aud, "没做成的修改")
}

// 场景的五个写操作：修改与恢复出厂记字段前后的值，新建、删除、恢复内置记场景的身份。
func TestScenarioWrites_Audited(t *testing.T) {
	f := newFakeScenarios()
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{ScenarioStore: f}, aud)

	if code, resp := do(http.MethodPost, "/scenarios", map[string]any{"code": "ops", "name": "运维", "description": "说明", "body": "要点"}); code != http.StatusCreated {
		t.Fatalf("新建应 201，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionScenarioSet, "scenario", "ops", map[string]any{
		"name": "运维", "description": "说明", "body": "要点", "builtin": false, "enabled": true,
	})

	if code, _ := do(http.MethodPatch, "/scenarios/pentest", map[string]any{"enabled": false, "body": "改了正文"}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionScenarioSet, "scenario", "pentest", map[string]any{"changes": map[string]any{
		"enabled": change(true, false),
		"body":    change("改过的正文", "改了正文"),
	}})

	if code, _ := do(http.MethodPatch, "/scenarios/pentest", map[string]any{"enabled": false}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "改回同样的值")

	// 恢复一个字段，再整组恢复
	if code, _ := do(http.MethodDelete, "/scenarios/pentest/overrides/body", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionScenarioReset, "scenario", "pentest", map[string]any{"changes": map[string]any{
		"body": change("改了正文", "出厂正文"),
	}})
	if code, _ := do(http.MethodDelete, "/scenarios/pentest/overrides", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionScenarioReset, "scenario", "pentest", map[string]any{"changes": map[string]any{
		"enabled": change(false, true),
	}})

	if code, _ := do(http.MethodDelete, "/scenarios/pentest", nil); code != http.StatusNoContent {
		t.Fatalf("删除应 204，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionScenarioDelete, "scenario", "pentest", map[string]any{
		"name": "渗透测试", "description": "", "body": "出厂正文", "builtin": true, "enabled": true,
	})

	// 恢复内置：被删的内置场景在「已删除的内置」里
	f.trashed = []scenariostore.Scenario{{Code: "ctf", Name: "CTF", IsBuiltin: true, Enabled: true}}
	f.items = append(f.items, configstore.ScenarioDetail{Scenario: f.trashed[0], Overrides: map[string]override.State{}})
	if code, _ := do(http.MethodPost, "/scenarios/ctf/restore", nil); code != http.StatusOK {
		t.Fatalf("恢复内置应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionScenarioRestore, "scenario", "ctf", map[string]any{
		"name": "CTF", "description": "", "body": "", "builtin": true, "enabled": true,
	})

	// 没做成的：被定时模板引用、自建的没有出厂内容、不存在、空修改
	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodDelete, "/scenarios/used", nil, http.StatusConflict},
		{http.MethodDelete, "/scenarios/audit/overrides", nil, http.StatusConflict},
		{http.MethodPatch, "/scenarios/nope", map[string]any{"name": "x"}, http.StatusNotFound},
		{http.MethodPatch, "/scenarios/audit", map[string]any{}, http.StatusBadRequest},
	} {
		if code, _ := do(tc.method, tc.path, tc.body); code != tc.want {
			t.Errorf("%s %s 应 %d，得 %d", tc.method, tc.path, tc.want, code)
		}
	}
	assertNoAudit(t, aud, "没做成的")
}

// 技能的六个写操作：口径同场景；装配记装给了哪个智能体，装配态没变的不落。
func TestSkillWrites_Audited(t *testing.T) {
	f := newFakeSkills()
	f.skills[0].Defaults = &skillstore.Content{Name: "BAC", Body: "出厂正文", Enabled: true}
	f.skills[0].Skill.Body = "改过的正文"
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{SkillStore: f}, aud)

	if code, resp := do(http.MethodPost, "/skills", map[string]any{"code": "tips", "category": "tool", "name": "心得", "description": "说明", "body": "正文"}); code != http.StatusCreated {
		t.Fatalf("新建应 201，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionSkillSet, "skill", "tips", map[string]any{
		"name": "心得", "description": "说明", "body": "正文", "builtin": false, "enabled": true, "category": "tool",
	})

	if code, _ := do(http.MethodPatch, "/skills/bac", map[string]any{"name": "BAC 入门"}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSkillSet, "skill", "bac", map[string]any{"changes": map[string]any{
		"name": change("BAC", "BAC 入门"),
	}})

	if code, _ := do(http.MethodDelete, "/skills/bac/overrides", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSkillReset, "skill", "bac", map[string]any{"changes": map[string]any{
		"name": change("BAC 入门", "BAC"),
		"body": change("改过的正文", "出厂正文"),
	}})

	if code, _ := do(http.MethodDelete, "/skills/mine", nil); code != http.StatusNoContent {
		t.Fatalf("删除应 204，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSkillDelete, "skill", "mine", map[string]any{
		"name": "我的", "description": "", "body": "", "builtin": false, "enabled": true,
	})

	f.trashed = []skillstore.Skill{{Code: "bac", Name: "BAC", IsBuiltin: true, Enabled: true}}
	if code, _ := do(http.MethodPost, "/skills/bac/restore", nil); code != http.StatusOK {
		t.Fatalf("恢复内置应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSkillRestore, "skill", "bac", map[string]any{
		"name": "BAC", "description": "", "body": "", "builtin": true, "enabled": true,
	})

	// 装配：planner 本来没有这个技能；executor 是「全部」，本来就装着
	if code, _ := do(http.MethodPut, "/skills/bac/agents/planner", map[string]any{"involved": true}); code != http.StatusOK {
		t.Fatalf("装配应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSkillAssign, "skill", "bac", map[string]any{"agent": "planner", "assigned": true})
	if code, _ := do(http.MethodPut, "/skills/bac/agents/executor", map[string]any{"involved": true}); code != http.StatusOK {
		t.Fatalf("装配应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "本来就装着的")
	if code, _ := do(http.MethodPut, "/skills/bac/agents/planner", map[string]any{"involved": false}); code != http.StatusOK {
		t.Fatalf("卸载应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSkillAssign, "skill", "bac", map[string]any{"agent": "planner", "assigned": false})
	if code, _ := do(http.MethodPut, "/skills/nope/agents/planner", map[string]any{"involved": true}); code != http.StatusNotFound {
		t.Fatalf("技能不存在应 404，得 %d", code)
	}
	assertNoAudit(t, aud, "技能不存在")
}

// 工具装配落 tool.assign；装配态没变的不落。
func TestToolAssign_Audited(t *testing.T) {
	cfg := &fakeConfig{agents: twoAgents()} // executor 的命令行工具是「全部」，planner 一个都没有
	tools := fakeToolCatalog{tools: []toolstore.Definition{{Name: "sqlmap", Kind: toolstore.KindCLI}}}
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{ToolCatalog: tools, ConfigStore: cfg}, aud)

	if code, _ := do(http.MethodPut, "/tools/sqlmap/agents/planner", map[string]any{"involved": true}); code != http.StatusOK {
		t.Fatalf("装配应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionToolAssign, "tool", "sqlmap", map[string]any{"agent": "planner", "assigned": true})
	if code, _ := do(http.MethodPut, "/tools/sqlmap/agents/planner", map[string]any{"involved": true}); code != http.StatusOK {
		t.Fatalf("装配应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "本来就装着的")
	if code, _ := do(http.MethodPut, "/tools/sqlmap/agents/executor", map[string]any{"involved": true}); code != http.StatusOK {
		t.Fatalf("装配应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "名单是「全部」的")
	if code, _ := do(http.MethodPut, "/tools/sqlmap/agents/planner", map[string]any{"involved": false}); code != http.StatusOK {
		t.Fatalf("卸载应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionToolAssign, "tool", "sqlmap", map[string]any{"agent": "planner", "assigned": false})
	if code, _ := do(http.MethodPut, "/tools/nmap/agents/planner", map[string]any{"involved": true}); code != http.StatusNotFound {
		t.Fatalf("工具不存在应 404，得 %d", code)
	}
	assertNoAudit(t, aud, "工具不存在")
}

// 修改系统设置落 settings.set，恢复出厂落 settings.reset：目标是设置分组，详情是各字段前后的值。
func TestSettingsWrites_Audited(t *testing.T) {
	st := &fakeSettings{}
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{Settings: st}, aud)

	if code, resp := do(http.MethodPatch, "/settings/runtime", map[string]any{"tool_output_window_bytes": 32768}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionSettingsSet, "settings", "runtime", map[string]any{"changes": map[string]any{
		"tool_output_window_bytes": change(float64(65536), float64(32768)),
	}})
	if code, _ := do(http.MethodPatch, "/settings/runtime", map[string]any{"tool_output_window_bytes": 32768}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "改回同样的值")

	if code, _ := do(http.MethodDelete, "/settings/runtime/overrides/tool_output_window_bytes", nil); code != http.StatusOK {
		t.Fatalf("恢复出厂应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionSettingsReset, "settings", "runtime", map[string]any{"changes": map[string]any{
		"tool_output_window_bytes": change(float64(32768), float64(65536)),
	}})
	if code, _ := do(http.MethodDelete, "/settings/compaction/overrides", nil); code != http.StatusOK {
		t.Fatalf("整组恢复出厂应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "没什么可恢复的")

	st.patchErr = override.ErrInvalid
	if code, _ := do(http.MethodPatch, "/settings/runtime", map[string]any{"tool_output_window_bytes": 0}); code != http.StatusBadRequest {
		t.Fatalf("校验不过应 400，得 %d", code)
	}
	if code, _ := do(http.MethodPatch, "/settings/runtime", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("空修改应 400，得 %d", code)
	}
	assertNoAudit(t, aud, "没做成的修改")
}
