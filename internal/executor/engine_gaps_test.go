package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/reasontest"
	"time"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// 引擎的低覆盖分支补测：CLI 目录渲染、零观察的总结兜底、挂起与驳回收尾的各失败路径、
// 持有核对与注册适配。图用内存实现，行为与 PostgreSQL 实现的一致性由共享用例守。

// ── renderCLICatalog：按 manifest 顺序渲染，未登记类别兜底在末尾 ──

func catalogManifest() *manifest.ToolManifest {
	return &manifest.ToolManifest{
		Tools: []manifest.Tool{{Name: "nmap", Category: "recon", Description: "扫端口"}},
		Categories: []manifest.Category{
			{Code: "recon", Name: "信息收集"},
			{Code: "vuln", Name: "漏洞利用"},
		},
	}
}

func TestRenderCLICatalog_FollowsManifestOrder(t *testing.T) {
	m := catalogManifest()
	out := renderCLICatalog(map[string][]manifest.Tool{
		"vuln": {{Name: "hydra", Category: "vuln", Description: "爆破"}},
		"recon": {
			{Name: "nmap", Category: "recon", Description: "扫端口"},
			{Name: "whatweb", Category: "recon", Description: "识别指纹"},
		},
	}, m)
	assert.Contains(t, out, "**沙箱预装工具清单**")
	// 信息收集在漏洞利用之前（manifest 的登记顺序），各工具带说明
	assert.Less(t, strings.Index(out, "信息收集"), strings.Index(out, "漏洞利用"))
	assert.Contains(t, out, "- nmap: 扫端口")
	assert.Contains(t, out, "- hydra: 爆破")
}

func TestRenderCLICatalog_SkipsEmptyCategories(t *testing.T) {
	out := renderCLICatalog(map[string][]manifest.Tool{"recon": {}}, catalogManifest())
	assert.NotContains(t, out, "信息收集")
	assert.Contains(t, out, "沙箱预装工具清单")
}

func TestRenderCLICatalog_AppendsUnregisteredCategoriesSorted(t *testing.T) {
	out := renderCLICatalog(map[string][]manifest.Tool{
		"zz-extra": {{Name: "custom", Category: "zz-extra", Description: "自装"}},
		"aa-extra": {{Name: "misc", Category: "aa-extra", Description: "杂项"}},
	}, catalogManifest())
	// 未在 categories 登记的类别按字母序排在末尾；不在 CategoryByCode 里的用 code 本身当名
	assert.Less(t, strings.Index(out, "aa-extra"), strings.Index(out, "zz-extra"))
	assert.Contains(t, out, "**aa-extra**:")
	assert.Contains(t, out, "- misc: 杂项")
}

func TestRenderCLICatalog_UsesRegisteredNameForKnownCode(t *testing.T) {
	m := catalogManifest()
	m.Categories = append(m.Categories, manifest.Category{Code: "extra", Name: "登记过的扩展"})
	out := renderCLICatalog(map[string][]manifest.Tool{
		"extra": {{Name: "toolx", Category: "extra", Description: "x"}},
	}, m)
	assert.Contains(t, out, "**登记过的扩展**:")
	assert.NotContains(t, out, "**extra**")
}

// ── ensureSummaryObservation：零观察完结的动作给图留下一条总结 ──

func engineWithAction(t *testing.T, taskID, actionID string) (*Engine, explorationgraph.Node) {
	t.Helper()
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	st := explorationgraph.StateOpen
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: actionID, TaskID: taskID, Kind: core.KindAction, State: &st,
		Content: json.RawMessage(`{"instruction":"x"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, taskID, actionID)
	node, err := graph.GetNode(t.Context(), actionID)
	require.NoError(t, err)
	return e, *node
}

func TestEnsureSummaryObservation_WritesNoteWithSummary(t *testing.T) {
	e, action := engineWithAction(t, "t-sum", "act-sum")
	require.NoError(t, e.ensureSummaryObservation(t.Context(), action, &Output{Summary: "登录口爆破成功"}))
	obs := taskObservations(t, e.graph, "t-sum")
	require.Len(t, obs, 1)
	assert.True(t, strings.HasPrefix(obs[0], "执行总结：登录口爆破成功"), "总结进观察正文, got %q", obs[0])
}

// taskObservations 列任务下的观察节点正文。
func taskObservations(t *testing.T, graph *explorationgraph.Store, taskID string) []string {
	t.Helper()
	nodes, err := graph.ListNodesByTask(t.Context(), taskID, string(core.KindObservation))
	require.NoError(t, err)
	out := make([]string, len(nodes))
	for i := range nodes {
		out[i] = nodeTitleOf(&nodes[i])
	}
	return out
}

func nodeTitleOf(n *explorationgraph.Node) string {
	var c struct {
		Statement string `json:"statement"`
	}
	_ = json.Unmarshal(n.Content, &c)
	return c.Statement
}

func TestEnsureSummaryObservation_EmptySummaryGetsFallbackText(t *testing.T) {
	e, action := engineWithAction(t, "t-sum2", "act-sum2")
	require.NoError(t, e.ensureSummaryObservation(t.Context(), action, &Output{Summary: "  "}))
	obs := taskObservations(t, e.graph, "t-sum2")
	require.Len(t, obs, 1)
	assert.Contains(t, obs[0], "执行完结（无总结产出）")
}

func TestEnsureSummaryObservation_RevokedActionFails(t *testing.T) {
	e, action := engineWithAction(t, "t-sum3", "act-sum3")
	// 交还：动作不再由本 run 持有，总结写不进去
	ok, err := e.graph.ReleaseAction(t.Context(), action.TaskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, ok)
	err = e.ensureSummaryObservation(t.Context(), action, &Output{Summary: "s"})
	require.Error(t, err)
	assert.ErrorIs(t, err, explorationgraph.ErrActionNotHeld, "收回的动作用库的未持有错误交代")
}

// ── processOutput：有观察不补总结；无观察走总结兜底 ──

func finalAnswer(t *testing.T, status, summary string, statements ...string) *runtime.ReActResult {
	t.Helper()
	obs := make([]string, len(statements))
	for i, s := range statements {
		obs[i] = `{"statement":` + quote(s) + `}`
	}
	doc := `{"status":"` + status + `","summary":"` + summary + `","observations":[` + strings.Join(obs, ",") + `]}`
	return &runtime.ReActResult{FinalAnswer: doc}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestProcessOutput_ObservationsLandNothingExtra(t *testing.T) {
	e, action := engineWithAction(t, "t-po", "act-po")
	out, err := e.processOutput(t.Context(), action, finalAnswer(t, "completed", "做完了", "发现登录页"))
	require.NoError(t, err)
	assert.Equal(t, "completed", out.Status)
	// 有观察落图：不再补执行总结
	node, err := e.graph.GetNode(t.Context(), "act-po")
	require.NoError(t, err)
	assert.NotContains(t, nodeTitleOf(node), "执行总结")
}

func TestProcessOutput_ZeroObservationsGetsSummaryNote(t *testing.T) {
	e, action := engineWithAction(t, "t-po2", "act-po2")
	_, err := e.processOutput(t.Context(), action, finalAnswer(t, "completed", "啥也没有"))
	require.NoError(t, err)
	obs := taskObservations(t, e.graph, "t-po2")
	require.Len(t, obs, 1)
	assert.Contains(t, obs[0], "执行总结：啥也没有")
}

func TestProcessOutput_SummaryWriteFailsReportsIt(t *testing.T) {
	e, action := engineWithAction(t, "t-po3", "act-po3")
	// 交还后终稿零观察：总结落图会因未持有失败，错误如实上抛（不装成完成）
	ok, err := e.graph.ReleaseAction(t.Context(), action.TaskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = e.processOutput(t.Context(), action, finalAnswer(t, "completed", "空"))
	require.Error(t, err)
	// 收回优先于「写失败」包装：外部决定已落图，不装成本地故障
	assert.ErrorIs(t, err, ErrActionRevoked, "收回的动作以收回错误交代")
}

// ── confirmHeld 与 graphReader：持有核对的各分支 ──

func TestConfirmHeld_NilGraphPasses(t *testing.T) {
	e := NewEngine(EngineConfig{AgentRunID: testRunID, Logger: zerolog.Nop()})
	require.NoError(t, e.confirmHeld(t.Context(), "act-x"))
	assert.Nil(t, e.graphReader(), "未装配图时给真 nil，持有侦测不得误以为可轮询")
}

func TestConfirmHeld_MissingNodePassesWithLog(t *testing.T) {
	e, _ := engineWithAction(t, "t-ch", "act-ch")
	// 读不到的节点（侦测尽力而为）不阻断执行
	assert.NoError(t, e.confirmHeld(t.Context(), "act-not-exist"))
}

func TestConfirmHeld_RevokedAndHeldBranches(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	st := explorationgraph.StateOpen
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: "act-h", TaskID: "t-ch2", Kind: core.KindAction, State: &st,
		Content: json.RawMessage(`{"instruction":"x"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, "t-ch2", "act-h")
	require.NoError(t, e.confirmHeld(t.Context(), "act-h"), "仍持有")

	ok, err := graph.ReleaseAction(t.Context(), "t-ch2", "act-h", testRunID)
	require.NoError(t, err)
	require.True(t, ok)
	err = e.confirmHeld(t.Context(), "act-h")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrActionRevoked, "不再持有即收回")
}

func TestGraphReader_ReturnsStore(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	assert.NotNil(t, e.graphReader())
}

// ── suspend：挂起落图的解析、收回与通知 ──

func TestSuspend_MalformedPayloadFails(t *testing.T) {
	e, action := engineWithAction(t, "t-sus", "act-sus")
	res := &runtime.ReActResult{Suspension: &runtime.Suspension{Payload: json.RawMessage("{not-json")}}
	err := e.suspend(t.Context(), action, res)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "解析挂起的内容")
}

func TestSuspend_RevokedActionReturnsRevoked(t *testing.T) {
	e, action := engineWithAction(t, "t-sus2", "act-sus2")
	ok, err := e.graph.ReleaseAction(t.Context(), action.TaskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, ok)
	res := &runtime.ReActResult{Suspension: &runtime.Suspension{Payload: json.RawMessage(`{"reason":"高危","operations":[{"tool":"command_run","fields":{"command":"x"}}]}`)}}
	err = e.suspend(t.Context(), action, res)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrActionRevoked, "收回后挂起即收回错误")
}

func TestSuspend_SuccessNotifiesAndPersistsRequest(t *testing.T) {
	var notified approval.Request
	graph := explorationgraph.NewMemoryStore()
	e2 := NewEngine(EngineConfig{
		Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval: func(_ context.Context, req approval.Request) { notified = req },
	})
	st := explorationgraph.StateOpen
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: "act-sus3", TaskID: "t-sus3", Kind: core.KindAction, State: &st,
		Content: json.RawMessage(`{"instruction":"x"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, "t-sus3", "act-sus3")
	node, err := graph.GetNode(t.Context(), "act-sus3")
	require.NoError(t, err)

	payload, err := json.Marshal(approval.Suspension{
		Reason:     "删除操作要先问人",
		Operations: []registry.Operation{{Tool: "command_run", Fields: map[string]string{"command": "rm -rf /tmp/x"}}},
	})
	require.NoError(t, err)
	res := &runtime.ReActResult{Suspension: &runtime.Suspension{
		Payload:    payload,
		Checkpoint: json.RawMessage(`{"v":1}`),
	}}
	require.NoError(t, e2.suspend(t.Context(), *node, res))
	assert.Equal(t, "act-sus3", notified.NodeID, "审批落图后经 OnApproval 通知（时间线放卡片）")
}

// ── finishRejected：连动作一起否决的收尾各分支 ──

func TestFinishRejected_HappyPathRejectsAndKeepsObservations(t *testing.T) {
	e, action := engineWithAction(t, "t-rej", "act-rej")
	decided := approval.Request{ID: "ap-1", Note: "这个动作不许做"}
	outcome, err := e.finishRejected(t.Context(), action, decided,
		finalAnswer(t, "completed", "续跑后交回", "顺带拿到一条"), nil)
	require.NoError(t, err)
	assert.Equal(t, OutcomeRejected, outcome)
	// 带着续跑结果时，交回的观察先落图（观察是独立节点，挂在动作名下）
	obs := taskObservations(t, e.graph, "t-rej")
	require.Len(t, obs, 1)
	assert.Contains(t, obs[0], "顺带拿到一条")
	// 动作以被否决结束
	after, err := e.graph.GetNode(t.Context(), "act-rej")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateRejected, *after.State)
}

func TestFinishRejected_WithoutResultStillRejects(t *testing.T) {
	e, action := engineWithAction(t, "t-rej2", "act-rej2")
	decided := approval.Request{ID: "ap-2", Note: "不许做"}
	// 上一次的收尾一轮被打断后的重新认领：不带结果、也不带执行错误，直接结束
	outcome, err := e.finishRejected(t.Context(), action, decided, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, OutcomeRejected, outcome)
}

func TestFinishRejected_RunErrorStillRejects(t *testing.T) {
	e, action := engineWithAction(t, "t-rej3", "act-rej3")
	decided := approval.Request{ID: "ap-3", Note: "不许做"}
	outcome, err := e.finishRejected(t.Context(), action, decided, nil, errors.New("续跑失败"))
	require.NoError(t, err)
	assert.Equal(t, OutcomeRejected, outcome, "人的否决不因收尾没成而作废")
}

func TestFinishRejected_NotHeldReturnsRevoked(t *testing.T) {
	e, action := engineWithAction(t, "t-rej4", "act-rej4")
	ok, relErr := e.graph.ReleaseAction(t.Context(), action.TaskID, action.ID, testRunID)
	require.NoError(t, relErr)
	require.True(t, ok)
	decided := approval.Request{ID: "ap-4", Note: "n"}
	_, err := e.finishRejected(t.Context(), action, decided, nil, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrActionRevoked, "动作已不由本 run 持有")
}

// probeTool 是注册适配测试的最小工具桩。
type probeTool struct{}

func (probeTool) Name() string            { return "probe_tool" }
func (probeTool) ShortDesc() string       { return "探测" }
func (probeTool) Desc() string            { return "测试桩工具" }
func (probeTool) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (probeTool) Timeout() time.Duration  { return 0 }

func (probeTool) Execute(context.Context, json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{}, nil
}

// ── Registry.Register：适配器把注册委托给内层 ──

func TestRegistryAdapter_Register(t *testing.T) {
	inner := registry.New()
	r := NewRegistry(inner)
	r.Register(probeTool{})
	names := map[string]bool{}
	for _, s := range inner.Schemas() {
		names[s.Name] = true
	}
	assert.True(t, names["probe_tool"], "注册进内层注册表")
}

// ── 其余构造与叙述的分支 ──

func TestParseActionContent_MalformedContentFails(t *testing.T) {
	e := NewEngine(EngineConfig{AgentRunID: testRunID, Logger: zerolog.Nop()})
	_, err := e.parseActionContent(explorationgraph.Node{Content: json.RawMessage("{bad")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "解析 Action 失败")
}

func TestParseActionContent_DefaultsOnSparseContent(t *testing.T) {
	e := NewEngine(EngineConfig{AgentRunID: testRunID, Logger: zerolog.Nop()})
	content, err := e.parseActionContent(explorationgraph.Node{Content: json.RawMessage(`{}`)})
	require.NoError(t, err)
	assert.Empty(t, content.Instruction, "缺字段的动作内容按零值解析，不报错")
}

func TestOutputNarrative_StatusesAndSummary(t *testing.T) {
	base := &Output{Status: "completed", Summary: "", Observations: []Observation{{Statement: "a"}}}
	assert.Equal(t, "执行完成 · 1 条观察", outputNarrative(base, false))
	assert.Equal(t, "执行失败 · 0 条观察", outputNarrative(&Output{Status: "failed"}, false))
	assert.Equal(t, "动作被人否决，交回已经查明的事实 · 0 条观察", outputNarrative(&Output{}, true))
	withSummary := &Output{Status: "completed", Summary: "一句话总结"}
	assert.Equal(t, "执行完成 · 0 条观察\n\n一句话总结", outputNarrative(withSummary, false))
}

func TestOutcomeOf_FailedAndExhausted(t *testing.T) {
	assert.Equal(t, OutcomeFailed, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusSuccess}, &Output{Status: "failed"}))
	assert.Equal(t, OutcomeExhausted, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusMaxIterations}, &Output{Status: "completed"}))
	assert.Equal(t, OutcomeDone, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusSuccess}, &Output{Status: "completed"}))
}

func TestExecute_MalformedActionContentEndsEarly(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	st := explorationgraph.StateOpen
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: "act-bad", TaskID: "t-bad", Kind: core.KindAction, State: &st,
		Content: json.RawMessage("{not-json"),
	})
	require.NoError(t, err)
	node, err := graph.GetNode(t.Context(), "act-bad")
	require.NoError(t, err)
	outcome, err := e.Execute(t.Context(), *node)
	require.Error(t, err)
	assert.Equal(t, OutcomeDone, outcome)
}

func TestRegisterReActTools_EmptyToolListLogsButContinues(t *testing.T) {
	e := NewEngine(EngineConfig{AgentRunID: testRunID, Logger: zerolog.Nop()})
	rt := runtime.NewReActRuntime()
	assert.NoError(t, e.registerReActTools(rt, nil, "act-x"), "空工具列表不拦执行（跑起来会失败，由循环如实报告）")
}

// ── Execute 全链路的挂起与产出 ──

// 模型调用了比中审批规则的工具：Execute 返回挂起产出，动作转入待批准（任务由此停在等人上）。
func TestExecute_SuspendsWithOutcomeSuspended(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	const taskID = "t-exec-sus"
	model := llmtest.New().ToolCalls(llm.ToolCall{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"id":7}`)})
	echo := newGatedEcho(graph, taskID)
	tap := reasontest.New()
	reg := registry.New()
	reg.Register(echo)
	e := NewEngine(EngineConfig{
		Router: model.Router(t), Narrator: tap, Graph: graph, AgentRunID: testRunID, Charter: "章程", Logger: zerolog.Nop(),
		Registry: NewRegistry(reg), FunctionTools: []string{"*"},
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil },
	})
	action := heldAction(t, graph, taskID, "改数据")
	outcome, err := e.Execute(t.Context(), *action)
	require.NoError(t, err)
	assert.Equal(t, OutcomeSuspended, outcome)

	after, err := graph.GetNode(t.Context(), action.ID)
	require.NoError(t, err)
	require.NotNil(t, after.State)
	assert.Equal(t, explorationgraph.StateAwaitingApproval, *after.State, "动作停在人这里")
}

// 上一轮的收尾没有完成、动作重新认领，但人的决定已经续跑过（连动作一起否决）：不再跑，
// 直接以否决结束。
func TestExecute_InterruptedVetoedWrapUpEndsRejectedWithoutRunning(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	const taskID = "t-exec-veto"
	action, _ := vetoedAction(t, graph, taskID, "不许做")
	// 重新认领：执行者读到「决定已续跑过」的标记，不再执行任何东西
	claimed, err := graph.ClaimAction(t.Context(), taskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, claimed)
	model := llmtest.New() // 没有任何脚本：跑模型即失败，证明这条路径不碰模型
	e := NewEngine(EngineConfig{
		Router: model.Router(t), Graph: graph, AgentRunID: testRunID, Charter: "章程", Logger: zerolog.Nop(),
		Registry: NewRegistry(registry.New()), FunctionTools: []string{"*"},
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil },
	})
	outcome, err := e.Execute(t.Context(), action)
	require.NoError(t, err)
	assert.Equal(t, OutcomeRejected, outcome)
}

// finishRejected：带着续跑结果、但动作已在途中被收回——交回的观察写不进去，以收回交代。
func TestFinishRejected_RevokedWithResultReturnsRevoked(t *testing.T) {
	e, action := engineWithAction(t, "t-rej5", "act-rej5")
	ok, err := e.graph.ReleaseAction(t.Context(), action.TaskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, ok)
	decided := approval.Request{ID: "ap-5", Note: "n"}
	outcome, err := e.finishRejected(t.Context(), action, decided,
		finalAnswer(t, "completed", "交回", "一条观察"), nil)
	require.Error(t, err)
	assert.Equal(t, OutcomeDone, outcome)
	assert.ErrorIs(t, err, ErrActionRevoked)
}

// ── resources 资源目录：有什么列什么 ──

func TestResources_ListsOnlyWhatExists(t *testing.T) {
	e := NewEngine(EngineConfig{AgentRunID: testRunID, Logger: zerolog.Nop()})
	// 空注册表：写明无可用工具，CLI 目录与技能索引都不列
	empty := e.resources(nil)
	assert.Contains(t, empty, "（无可用工具）")
	assert.NotContains(t, empty, "沙箱预装工具清单")

	// 有工具但没有 command_run / skill_read：只列工具本身，CLI 目录照常不列
	echo := newGatedEcho(explorationgraph.NewMemoryStore(), "t-res")
	reg := registry.New()
	reg.Register(echo)
	withTools := e.resources(NewRegistry(reg).List())
	assert.Contains(t, withTools, "- echo: 回显")
	assert.NotContains(t, withTools, "沙箱预装工具清单")
}

// 没有认领的线索（无 pursues 边）时按空列表执行，不报错——把读失败上抛会让动作白跑一趟。
func TestPursuedLeads_EmptyWhenNoLeads(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	const taskID = "t-lead"
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: "act-lead", TaskID: taskID, Kind: core.KindAction, Content: json.RawMessage(`{"instruction":"试弱口令"}`),
	})
	require.NoError(t, err)
	lines, err := e.pursuedLeadLines(t.Context(), explorationgraph.Node{ID: "act-lead", TaskID: taskID})
	require.NoError(t, err)
	assert.Empty(t, lines)
}

// ── createObservationNode 的类别分支 ──

func TestCreateObservationNode_HypothesisRequiresRepro(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := heldAction(t, graph, "t-obs", "验证")
	_, err := e.createObservationNode(t.Context(), "t-obs", action.ID,
		Observation{Statement: "无配方的主张", Category: explorationgraph.CategoryHypothesis})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires repro")
}

func TestCreateObservationNode_UnknownCategoryFails(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := heldAction(t, graph, "t-obs2", "验证")
	_, err := e.createObservationNode(t.Context(), "t-obs2", action.ID,
		Observation{Statement: "s", Category: "no-such-kind"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown observation category")
}

// 事实观察带三样俱全的线索说明才成线索；假设带的线索说明被忽略（它在复现门里推进）。
func TestCreateObservationNode_LeadOnlyOnFacts(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := heldAction(t, graph, "t-obs3", "探测")
	full := &explorationgraph.LeadSpec{Next: "用常见口令字典试一遍", Question: "后台是否允许爆破", Potential: "拿到后台即可提权"}
	node, err := e.createObservationNode(t.Context(), "t-obs3", action.ID,
		Observation{Statement: "后台路径存在", Category: explorationgraph.CategoryEntity, Lead: full})
	require.NoError(t, err)
	assert.NotNil(t, node.Lead, "三样俱全的事实成线索")

	// 缺一样只是事实
	node2, err := e.createObservationNode(t.Context(), "t-obs3", action.ID,
		Observation{Statement: "后台路径存在", Category: explorationgraph.CategoryEntity,
			Lead: &explorationgraph.LeadSpec{Question: full.Question, Potential: full.Potential}})
	require.NoError(t, err)
	assert.Nil(t, node2.Lead, "缺「下一步」的不成线索")
}

func TestCreateObservationNode_HypothesisIgnoredLeadAndPremise(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := heldAction(t, graph, "t-obs4", "验证")
	obs := Observation{
		Statement:         "存在注入",
		Category:          explorationgraph.CategoryHypothesis,
		Repro:             json.RawMessage(`{"kind":"steps","recipe":{"steps":"注入"},"assert":{"description":"报错"}}`),
		Lead:              &explorationgraph.LeadSpec{Next: "x", Question: "y", Potential: "z"},
		PremiseOverturned: "会话已失效",
	}
	node, err := e.createObservationNode(t.Context(), "t-obs4", action.ID, obs)
	require.NoError(t, err)
	assert.Nil(t, node.Lead, "假设不成线索")
}

// ── Agent 层的否决收尾与 CLI 目录装配 ──

// 人连动作一起否决：引擎里动作已以否决结束（收尾一轮无论怎么收场），Agent 层不再结束
// 它一次——直接返回，不改写动作状态。
func TestExecuteAction_RejectedOutcomeDoesNotEndAgain(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	newOpenAction(t, store, "a1")
	a := NewAgent(AgentConfig{
		TaskID: "t1", AgentRunID: "run-1", Graph: store,
		Executor: fixedOutcomeExecutor{outcome: OutcomeRejected},
		EventBus: bus.New(t.Context()), Logger: zerolog.Nop(),
	})
	require.NoError(t, a.executeAction(t.Context(), claimed(t, a, store, "a1")))
	n := mustNode(t, store, "a1")
	assert.NotNil(t, n.State, "否决的状态由引擎写定，Agent 层不动它")
}

// 配了 CLI 工具清单且 command_run 在场：资源目录带沙箱预装工具清单（按类别渲染）。
func TestResources_IncludesCLICatalogWhenCommandRunRegistered(t *testing.T) {
	m := catalogManifest()
	e := NewEngine(EngineConfig{AgentRunID: testRunID, Logger: zerolog.Nop(), ToolsManifest: m})
	reg := registry.New()
	reg.Register(commandRunStub{})
	out := e.resources(NewRegistry(reg).List())
	assert.Contains(t, out, "沙箱预装工具清单")
	assert.Contains(t, out, "- nmap: 扫端口")
}

// commandRunStub 是让 command_run 出现在资源目录里的最小桩。
type commandRunStub struct{}

func (commandRunStub) Name() string            { return "command_run" }
func (commandRunStub) ShortDesc() string       { return "跑命令" }
func (commandRunStub) Desc() string            { return "沙盒命令" }
func (commandRunStub) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (commandRunStub) Timeout() time.Duration  { return 0 }

func (commandRunStub) Execute(context.Context, json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{}, nil
}

// ── 批准后的断点续跑（生产高频路径）：决定被 resume 取走，批准的调用不再过门 ──

func TestExecute_ApprovedDecisionResumesFromCheckpoint(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	const taskID = "t-approve"
	// 1. 跑一次被挂起的执行（模型调 echo id=7 比中规则，运行停在调用上）
	model := llmtest.New().ToolCalls(llm.ToolCall{ID: "c1", Name: "echo", Arguments: json.RawMessage(`{"id":7}`)})
	echo := newGatedEcho(graph, taskID)
	tap := reasontest.New()
	reg := registry.New()
	reg.Register(echo)
	notified := &notifiedApprovals{}
	e := NewEngine(EngineConfig{
		Router: model.Router(t), Narrator: tap, Graph: graph, AgentRunID: testRunID, Charter: "章程", Logger: zerolog.Nop(),
		Registry: NewRegistry(reg), FunctionTools: []string{"*"}, OnApproval: notified.record,
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil },
	})
	action := heldAction(t, graph, taskID, "改数据")
	outcome, err := e.Execute(t.Context(), *action)
	require.NoError(t, err)
	require.Equal(t, OutcomeSuspended, outcome)
	require.Len(t, notified.got, 1)

	// 2. 人批准（不带否决）：动作回到待执行，执行者重新认领后续跑
	require.NoError(t, graph.DecideApprovalInMemory(t.Context(), notified.got[0].ID,
		approval.Decision{Approve: true, Note: "已确认，执行"}))
	claimed, err := graph.ClaimAction(t.Context(), taskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, claimed)
	// 动作的 metadata 在挂起时写上了审批编号：重新取节点（旧快照没有它，守卫会提前返回）
	action, err = graph.GetNode(t.Context(), action.ID)
	require.NoError(t, err)

	// 3. 重新执行：resume 从检查点继续——批准的调用由系统原样执行、不再过门，
	//    模型看到它的结果后收尾
	model2 := llmtest.New().Reply(`{"status":"completed","summary":"批准的调用已由系统执行，结果已纳入","observations":[{"statement":"echo 执行了 {\"id\":7}"}]}`)
	e2 := NewEngine(EngineConfig{
		Router: model2.Router(t), Narrator: reasontest.New(), Graph: graph, AgentRunID: testRunID, Charter: "章程", Logger: zerolog.Nop(),
		Registry: NewRegistry(reg), FunctionTools: []string{"*"},
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil },
	})
	outcome2, err := e2.Execute(t.Context(), *action)
	require.NoError(t, err)
	assert.Equal(t, OutcomeDone, outcome2)
	// 批准的调用被系统执行过（echo 的调用记录里有它），模型收尾没有再调工具
	assert.Len(t, echo.calls, 1, "批准的调用由系统原样执行一次")
}

// 动作引用的审批编号读不到（审批已随场景清理）：这一步没有开始，交还待执行。
func TestExecute_MissingApprovalEndsContextUnavailable(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil }})
	st := explorationgraph.StateOpen
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: "act-ghost", TaskID: "t-ghost", Kind: core.KindAction, State: &st,
		Content:  json.RawMessage(`{"instruction":"x"}`),
		Metadata: json.RawMessage(`{"approval_id":"ap-lost"}`),
	})
	require.NoError(t, err)
	ok, err := graph.ClaimAction(t.Context(), "t-ghost", "act-ghost", testRunID)
	require.NoError(t, err)
	require.True(t, ok)
	node, err := graph.GetNode(t.Context(), "act-ghost")
	require.NoError(t, err)
	_, err = e.Execute(t.Context(), *node)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrContextUnavailable, "审批读不到按约束缺失交还")
}
