//go:build integration

package dbtest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/settingstore"
)

const migration0201 uint = 201

// migration0201Snapshot 是 0201 历史对照表生成时（提交 51785a1d）的出厂内容快照。老库的
// 「当年出厂值」必须取自它而非当前出厂内容：出厂内容随版本演进，与迁移内冻结的对照表无关。
const migration0201Snapshot = "testdata/migration0201"

// snapshotAgent / snapshotSkill 从快照取出厂内容。
func snapshotAgent(t *testing.T, code string) builtin.Agent {
	t.Helper()
	agents, err := builtin.ParseAgents(os.DirFS(migration0201Snapshot))
	if err != nil {
		t.Fatalf("解析 0201 出厂快照: %v", err)
	}
	for _, a := range agents {
		if a.Code == code {
			return a
		}
	}
	t.Fatalf("0201 出厂快照缺 agent %s", code)
	return builtin.Agent{}
}

func snapshotSkill(t *testing.T, code string) builtin.Skill {
	t.Helper()
	skills, err := builtin.ParseSkills(os.DirFS(migration0201Snapshot))
	if err != nil {
		t.Fatalf("解析 0201 出厂快照: %v", err)
	}
	for _, s := range skills {
		if s.Code == code {
			return s
		}
	}
	t.Fatalf("0201 出厂快照缺技能 %s", code)
	return builtin.Skill{}
}

// 迁移 0201：老库按旧结构（agent / skill / system_setting 存整份配置）写入「当年出厂值」与
// 「用户改过的值」的混合，迁移后只有改过的字段进入用户层，其余跟随当前出厂值。
func TestMigration0201_SeparatesUserChangesFromDefaults(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0201)

	seedLegacy0201Agents(ctx, t, pool)
	bac := seedLegacy0201Skills(ctx, t, pool)
	seedLegacy0201Settings(ctx, t, pool)

	MigrateTo(t, pool, migration0201)

	// ── 用户层只含改过的字段 ──────────────────────────────────────────
	check0201AgentOverrides(ctx, t, pool)
	check0201SkillOverrides(ctx, t, pool)
	check0201SettingOverrides(ctx, t, pool)

	// ── 经新的读写入口验证生效值：未自定义的字段跟随当前出厂值 ──────────────
	// 当前读写入口对应最新结构：先迁移到最新（技能经 0235 搬进单表）。
	MigrateUp(t, pool)
	check0201EffectiveAgentsAndSkills(ctx, t, pool, bac)
	check0201EffectiveSettings(ctx, t, pool)
}

// seedLegacy0201Agents 按旧结构写入四个 agent：planner 全为出厂值，其余三个各改了一处。
func seedLegacy0201Agents(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	planner := snapshotAgent(t, "planner")
	executor := snapshotAgent(t, "executor")
	evaluator := snapshotAgent(t, "evaluator")
	monitor := snapshotAgent(t, "monitor")
	withoutBrowser := slices.DeleteFunc(slices.Clone(executor.FunctionTools), func(s string) bool { return s == "drive_browser" })

	// planner：全部为出厂值（章程首尾多出空白也应识别为出厂值）
	insertLegacyAgent(ctx, t, pool, "planner", planner.Description, "\n"+planner.Charter+"\n\n", planner.FunctionTools, planner.CliTools, planner.Skills, planner.MaxIterations, "complex")
	// executor：改了调度摘要，取消了 drive_browser
	insertLegacyAgent(ctx, t, pool, "executor", "我的执行者", executor.Charter, withoutBrowser, executor.CliTools, executor.Skills, executor.MaxIterations, "medium")
	// evaluator：档位改为 simple
	insertLegacyAgent(ctx, t, pool, "evaluator", evaluator.Description, evaluator.Charter, evaluator.FunctionTools, evaluator.CliTools, evaluator.Skills, evaluator.MaxIterations, "simple")
	// monitor：提示词被用户改过
	insertLegacyAgent(ctx, t, pool, "monitor", monitor.Description, "我自己写的监察提示词", monitor.FunctionTools, monitor.CliTools, monitor.Skills, monitor.MaxIterations, "medium")
}

// insertLegacyAgent 按 0201 之前的 agent 表结构写一行整份配置。
func insertLegacyAgent(ctx context.Context, t *testing.T, pool *pgxpool.Pool, code, desc, prompt string, fn, cli, skills []string, maxIt int, cx string) {
	t.Helper()
	j := func(v []string) string { b, _ := json.Marshal(v); return string(b) }
	if _, err := pool.Exec(ctx, `INSERT INTO agent (code, name, description, system_prompt, function_tools, cli_tools, skills, max_iterations, complexity)
		VALUES ($1, $1, $2, $3, $4::jsonb, $5::jsonb, $6::jsonb, $7, $8)`,
		code, desc, prompt, j(fn), j(cli), j(skills), maxIt, cx); err != nil {
		t.Fatalf("写旧 agent %s: %v", code, err)
	}
}

// seedLegacy0201Skills 按旧结构写入技能：改过的内置、未改的内置、自建、已下线但改过的内置。
// 返回快照里的 bac（生效值阶段核对它的名称跟随出厂）。
func seedLegacy0201Skills(ctx context.Context, t *testing.T, pool *pgxpool.Pool) builtin.Skill {
	t.Helper()
	bac := snapshotSkill(t, "bac")
	browser := snapshotSkill(t, "browser-use")
	insertLegacySkill(ctx, t, pool, "bac", "vuln", bac.Name, bac.Description, "我改过的 BAC 正文", true, false)
	insertLegacySkill(ctx, t, pool, "browser-use", "tool", browser.Name, browser.Description, browser.Body, true, true)
	insertLegacySkill(ctx, t, pool, "mine", "vuln", "我的技能", "d", "正文", false, true)
	insertLegacySkill(ctx, t, pool, "retired-edited", "tool", "已下线但改过", "d", "用户改过的正文", true, true)
	return bac
}

// insertLegacySkill 按 0201 之前的 skill 表结构写一行。
func insertLegacySkill(ctx context.Context, t *testing.T, pool *pgxpool.Pool, code, category, name, desc, body string, builtinRow, enabled bool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO skill (code, category, name, description, body, is_builtin, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, code, category, name, desc, body, builtinRow, enabled); err != nil {
		t.Fatalf("写旧 skill %s: %v", code, err)
	}
}

// seedLegacy0201Settings 按旧结构写入三组系统设置，各含出厂值与改过的值的混合。
func seedLegacy0201Settings(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	insertLegacySetting(ctx, t, pool, "runtime", `{"step_tool_timeout_seconds":1800,"step_llm_timeout_seconds":240,"run_tail_bytes":8192,"tool_output_tail_bytes":32768}`)
	insertLegacySetting(ctx, t, pool, "compaction", `{"planner_context_ratio":0.6,"executor_context_ratio":0.5,"evaluator_context_ratio":0.5,"monitor_context_ratio":0.5,"planner_window_messages":40}`)
	insertLegacySetting(ctx, t, pool, "proxy_filter", `{"allow_hosts":[],"exclude_methods":["OPTIONS","HEAD","CONNECT"],"exclude_hosts":["a.com"],
		"exclude_upgrade_protocols":["websocket"],"exclude_suffixes":[".css",".js",".png",".jpg",".gif",".ico",".woff",".woff2"],
		"exclude_content_types":[],"exclude_status_codes":[400,401,403,404,405,408,409,410,413,414,415,422,429,500,501,502,503,504],
		"max_request_body_size":2097152,"max_response_body_size":8388608}`)
}

// insertLegacySetting 按 0201 之前的 system_setting 表结构写一组设置。
func insertLegacySetting(ctx context.Context, t *testing.T, pool *pgxpool.Pool, group, value string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO system_setting (group_key, value) VALUES ($1, $2::jsonb)`, group, value); err != nil {
		t.Fatalf("写旧设置 %s: %v", group, err)
	}
}

// overrideFields 读用户层一行的字段（fields 列）；没有这一行返回 nil。
func overrideFields(ctx context.Context, t *testing.T, pool *pgxpool.Pool, table, keyCol, key string) map[string]json.RawMessage {
	t.Helper()
	var raw []byte
	err := pool.QueryRow(ctx, "SELECT fields FROM "+table+" WHERE "+keyCol+"=$1", key).Scan(&raw)
	if err != nil {
		return nil
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

// check0201AgentOverrides：agent 的用户层只含改过的字段；改过的提示词不进用户层，原文归档。
func check0201AgentOverrides(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if f := overrideFields(ctx, t, pool, "agent_override", "agent_code", "planner"); f != nil {
		t.Errorf("planner 全为出厂值，不应有自定义: %v", f)
	}
	if f := overrideFields(ctx, t, pool, "agent_override", "agent_code", "executor"); len(f) != 2 || !jsonEq(f["description"], `{"value":"我的执行者"}`) ||
		!jsonEq(f["function_tools"], `{"removed":["drive_browser"]}`) {
		t.Errorf("executor 自定义应为调度摘要与取消 drive_browser: %v", f)
	}
	if f := overrideFields(ctx, t, pool, "agent_override", "agent_code", "evaluator"); len(f) != 1 || !jsonEq(f["complexity"], `{"value":"simple"}`) {
		t.Errorf("evaluator 自定义应只有档位: %v", f)
	}
	if f := overrideFields(ctx, t, pool, "agent_override", "agent_code", "monitor"); f != nil {
		t.Errorf("提示词改动走归档而非自定义: %v", f)
	}

	var archived string
	if err := pool.QueryRow(ctx, "SELECT prompt FROM agent_prompt_archive WHERE agent_code='monitor'").Scan(&archived); err != nil || archived != "我自己写的监察提示词" {
		t.Errorf("monitor 改过的提示词应原文归档: %q %v", archived, err)
	}
	var archives int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM agent_prompt_archive").Scan(&archives)
	if archives != 1 {
		t.Errorf("只有改过提示词的 monitor 应归档，实际 %d 条", archives)
	}
}

// check0201SkillOverrides：改过的内置技能只把改过的字段放进用户层，未改的没有；自建技能与已下线
// 但改过的内置技能进 custom_skill。
func check0201SkillOverrides(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if f := overrideFields(ctx, t, pool, "skill_override", "skill_code", "bac"); len(f) != 2 || !jsonEq(f["body"], `{"value":"我改过的 BAC 正文"}`) ||
		!jsonEq(f["enabled"], `{"value":false}`) {
		t.Errorf("bac 自定义应为正文与停用: %v", f)
	}
	if f := overrideFields(ctx, t, pool, "skill_override", "skill_code", "browser-use"); f != nil {
		t.Errorf("browser-use 未改，不应有自定义: %v", f)
	}
	var customs []string
	rows, _ := pool.Query(ctx, "SELECT code FROM custom_skill ORDER BY code")
	for rows.Next() {
		var c string
		_ = rows.Scan(&c)
		customs = append(customs, c)
	}
	rows.Close()
	if !slices.Equal(customs, []string{"mine", "retired-edited"}) {
		t.Errorf("自建技能 + 已下线但改过的内置技能应进 custom_skill: %v", customs)
	}
}

// check0201SettingOverrides：系统设置的用户层只含改过的字段（旧字段丢弃）；旧的三张表都已删除。
func check0201SettingOverrides(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if f := overrideFields(ctx, t, pool, "setting_override", "group_key", "runtime"); len(f) != 1 || !jsonEq(f["step_llm_timeout_seconds"], `{"value":240}`) {
		t.Errorf("runtime 自定义应只有 LLM 超时: %v", f)
	}
	if f := overrideFields(ctx, t, pool, "setting_override", "group_key", "compaction"); f != nil {
		t.Errorf("compaction 全为出厂值（旧字段丢弃），不应有自定义: %v", f)
	}
	if f := overrideFields(ctx, t, pool, "setting_override", "group_key", "proxy_filter"); len(f) != 1 || !jsonEq(f["exclude_hosts"], `{"added":["a.com"]}`) {
		t.Errorf("proxy_filter 自定义应只有新增排除主机: %v", f)
	}

	for _, old := range []string{"agent", "skill", "system_setting"} {
		var exists bool
		_ = pool.QueryRow(ctx, "SELECT to_regclass('public.'||$1) IS NOT NULL", old).Scan(&exists)
		if exists {
			t.Errorf("旧表 %s 应已删除", old)
		}
	}
}

// check0201EffectiveAgentsAndSkills：迁移到最新后经读写入口读 agent 与技能的生效值——改过的字段
// 保留，未自定义的跟随当前出厂值。
func check0201EffectiveAgentsAndSkills(ctx context.Context, t *testing.T, pool *pgxpool.Pool, bac builtin.Skill) {
	t.Helper()
	curExecutor, _ := builtin.AgentByCode("executor")
	curMonitor, _ := builtin.AgentByCode("monitor")
	cfg := configstore.New(pool, smokeCache(t), configstore.ToolCatalogFrom(nil))
	ex, err := cfg.Agent(ctx, "executor")
	if err != nil {
		t.Fatal(err)
	}
	if ex.Description != "我的执行者" || slices.Contains(ex.FunctionTools, "drive_browser") || ex.Charter != curExecutor.Charter {
		t.Errorf("executor 生效值: desc=%q tools=%v 章程跟随出厂=%v", ex.Description, ex.FunctionTools, ex.Charter == curExecutor.Charter)
	}
	mon, _ := cfg.Agent(ctx, "monitor")
	if mon.Charter != curMonitor.Charter {
		t.Error("monitor 生效章程应为当前出厂章程（整份旧提示词拆不进章程，不保留）")
	}
	// 0201 把拆不开的旧提示词归档待用户对照；归档功能其后删除（迁移 0291），迁移到最新之后表已不在
	var archiveTable bool
	_ = pool.QueryRow(ctx, "SELECT to_regclass('public.agent_prompt_archive') IS NOT NULL").Scan(&archiveTable)
	if archiveTable {
		t.Error("提示词归档表应已删除")
	}
	sk, _ := cfg.Skill(ctx, "bac")
	if sk.Body != "我改过的 BAC 正文" || sk.Enabled || sk.Name != bac.Name {
		t.Errorf("bac 生效值: %+v", sk)
	}
}

// check0201EffectiveSettings：系统设置的生效值——出厂默认按交给用户的 config.yaml 算出，改过的
// 字段保留。
func check0201EffectiveSettings(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	// 出厂默认按交给用户的 config.yaml 算出。
	defaults, err := config.Load(filepath.Join("..", "config", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	set := settingstore.New(pool, smokeCache(t), settingstore.DefaultsFrom(defaults))
	rt, _ := set.Runtime(ctx)
	if rt.StepLLMTimeoutSeconds != 240 || rt.ToolOutputWindowBytes != 65536 {
		t.Errorf("runtime 生效值: %+v", rt)
	}
	pf, _ := set.ProxyFilter(ctx)
	if !slices.Contains(pf.ExcludeHosts, "a.com") {
		t.Errorf("proxy_filter 生效值应含新增排除主机: %+v", pf.ExcludeHosts)
	}
}

// jsonEq 按语义比较 JSON（jsonb 输出的空白、键序与源字面量不同）。
func jsonEq(raw json.RawMessage, want string) bool {
	var a, b any
	if json.Unmarshal(raw, &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}
