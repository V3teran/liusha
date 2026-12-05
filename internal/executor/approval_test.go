package executor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/registry"
)

var testRules = []approval.Rule{{ID: "r1", Code: "H1", Name: "写操作", Condition: "改动目标数据之前", Enabled: true}}

// echoTool 原样回显参数（被批准的调用由系统原样执行，结果交还执行者）。
type echoTool struct{ calls []json.RawMessage }

func (t *echoTool) Name() string            { return "echo" }
func (t *echoTool) ShortDesc() string       { return "回显" }
func (t *echoTool) Desc() string            { return "回显" }
func (t *echoTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *echoTool) Timeout() time.Duration  { return 0 }
func (t *echoTool) Execute(_ context.Context, args json.RawMessage) (registry.ToolResult, error) {
	t.calls = append(t.calls, args)
	return registry.ToolResult{Output: "执行了 " + string(args)}, nil
}

// approval_request 只接受引用适用规则、指向本次能用的工具、带参数对象的申请；成立的申请挂起
// 运行，挂起内容就是规则快照、理由与那一次调用。
func TestApprovalRequestTool_ValidatesAndSuspends(t *testing.T) {
	tool := &approvalRequestTool{rules: testRules, tools: map[string]bool{"echo": true}}
	call := func(args string) registry.ToolResult {
		t.Helper()
		res, err := tool.Execute(context.Background(), json.RawMessage(args))
		require.NoError(t, err)
		return res
	}

	for name, args := range map[string]string{
		"规则不存在":  `{"rule":"H9","reason":"r","tool":"echo","arguments":{}}`,
		"没写理由":   `{"rule":"H1","reason":" ","tool":"echo","arguments":{}}`,
		"工具不可用":  `{"rule":"H1","reason":"r","tool":"rm","arguments":{}}`,
		"申请自己":   `{"rule":"H1","reason":"r","tool":"approval_request","arguments":{}}`,
		"参数不是对象": `{"rule":"H1","reason":"r","tool":"echo","arguments":"x"}`,
	} {
		res := call(args)
		assert.NotEmpty(t, res.Error, name)
		assert.Empty(t, res.Suspend, "%s：不成立的申请不挂起", name)
	}

	res := call(`{"rule":"H1","reason":"要改一条测试数据","tool":"echo","arguments":{"id":7}}`)
	require.Empty(t, res.Error)
	var s approvalSuspension
	require.NoError(t, json.Unmarshal(res.Suspend, &s))
	assert.Equal(t, "H1", s.Rule.Code)
	assert.Equal(t, "要改一条测试数据", s.Reason)
	assert.Equal(t, "echo", s.Call.Tool)
	assert.JSONEq(t, `{"id":7}`, string(s.Call.Arguments))
}

// suspendedOnApproval 跑一次被 approval_request 挂起的运行，返回挂起的结果（检查点由运行时
// 交出）：模型先直接调一次 echo，再申请批准另一次 echo 调用，运行停在这次申请上。
func suspendedOnApproval(t *testing.T, systemPrompt, reason string) *runtime.ReActResult {
	t.Helper()
	args, err := json.Marshal(map[string]any{
		"rule": "H1", "reason": reason, "tool": "echo", "arguments": json.RawMessage(`{"id":7}`),
	})
	require.NoError(t, err)
	provider := &scriptedProvider{responses: []llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "echo", Arguments: json.RawMessage(`{"id":1}`)}}},
		{ToolCalls: []llm.ToolCall{{ID: "call-9", Name: approvalRequestName, Arguments: args}}},
	}}
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(&echoTool{}))
	require.NoError(t, rt.RegisterTool(&approvalRequestTool{rules: testRules, tools: map[string]bool{"echo": true}}))
	result, err := rt.Run(context.Background(), &runtime.ReActConfig{
		Objective: "## 动作指令\n改数据", SystemPrompt: systemPrompt, LLMProvider: provider,
		OutputCheck: outputCheckFor(&approvalContext{rules: testRules}),
	})
	require.NoError(t, err)
	require.Equal(t, runtime.ReActStatusSuspended, result.Status, "模型申请批准，运行停在这次申请上")
	require.NotEmpty(t, result.Suspension.Checkpoint)
	return result
}

// 挂起落图：动作转入待批准、带审批 ID，审批存下调用与检查点；人批准后动作回到待执行，重新
// 认领时取走被批准的调用（至多一次），系统原样执行，结果作为挂起的那个调用的结果交回、
// 系统提示换成新组装的——挂着之前做过的都在对话里。
func TestSuspendApproveResume(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-approval"
	open := explorationgraph.StateOpen
	_, err := graph.CreateNode(ctx, explorationgraph.Node{
		ID: "act-1", TaskID: taskID, Kind: core.KindAction, State: &open, Content: json.RawMessage(`{"instruction":"改数据"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, taskID, "act-1")

	var notified []approval.Request
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval: func(_ context.Context, r approval.Request) { notified = append(notified, r) }})

	suspended := suspendedOnApproval(t, "旧系统提示", "要改一条测试数据")
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	require.NoError(t, e.suspend(ctx, *action, suspended))

	action, err = graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateAwaitingApproval, *action.State)
	require.Len(t, notified, 1)
	assert.Equal(t, notified[0].ID, action.ApprovalID())
	assert.Equal(t, approval.SubjectAction, notified[0].Subject)

	// 人批准（批注随结果交还），动作回到待执行；新一次执行认领它
	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified[0].ID, explorationgraph.ApprovalDecision{Approve: true, Note: "只改这一条"}))
	action, err = graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, *action.State)
	assert.True(t, action.Reviewed(), "经人审过的动作监察者不能否决")
	assert.Equal(t, 0, dispatchRank(*action, nil), "经人审过的动作带着断点在等，派发与用户指派同档")
	holdAction(t, graph, taskID, "act-1")

	ac, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, ac.decision, "批准后重新认领，人已决定的审批等着续跑")
	assert.Nil(t, ac.interrupted)

	// 一切就绪之后才取走决定：取走了就一定续跑，被批准的调用经运行时原样执行一次
	echo := &echoTool{}
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	continued := &scriptedProvider{responses: []llm.Response{{Content: outputJSON}}}
	config := &runtime.ReActConfig{SystemPrompt: "新系统提示", LLMProvider: continued, OutputCheck: outputCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	require.Len(t, echo.calls, 1, "被批准的调用原样执行一次")
	assert.JSONEq(t, `{"id":7}`, string(echo.calls[0]))

	again, err := rt.Run(ctx, config)
	require.NoError(t, err)
	assert.Equal(t, runtime.ReActStatusSuccess, again.Status)
	sent := continued.requests[0].Messages
	require.Len(t, sent, 6)
	assert.Equal(t, llm.Message{Role: llm.RoleSystem, Content: "新系统提示"}, sent[0], "系统提示换成新组装的（约束与规则可能已改）")
	assert.Equal(t, "## 动作指令\n改数据", sent[1].Content, "目标还在，不重给")
	assert.Equal(t, "执行了 {\"id\":1}", sent[3].Content, "挂着之前做过的都在")
	assert.Equal(t, approvalRequestName, sent[4].ToolCalls[0].Name)
	assert.Equal(t, llm.RoleTool, sent[5].Role)
	assert.Equal(t, "call-9", sent[5].ToolCallID, "人的决定作为挂起的那个调用的结果交回")
	assert.Contains(t, sent[5].Content, "只改这一条", "人的批注交还执行者")
	assert.Contains(t, sent[5].Content, `执行了 {"id":7}`)

	// 至多续跑一次：再次认领时决定已取走，之前的执行被中断时如实说明
	settled, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	assert.Nil(t, settled.decision)
	require.NotNil(t, settled.interrupted)
	assert.Contains(t, interruptedApprovalNote(*settled.interrupted), "不要再执行同一操作")
}

// 驳回的是那一次调用而不是动作：动作同样回到待执行、断点保留，重新认领时调用不执行，交回的是
// 人的理由，执行者从断点继续做完其余部分——驳回前这个动作做过的都在对话历史里，不丢。
func TestSuspendRejectResume(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-reject"
	open := explorationgraph.StateOpen
	_, err := graph.CreateNode(ctx, explorationgraph.Node{
		ID: "act-1", TaskID: taskID, Kind: core.KindAction, State: &open, Content: json.RawMessage(`{"instruction":"改数据"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, taskID, "act-1")
	var notified []approval.Request
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval: func(_ context.Context, r approval.Request) { notified = append(notified, r) }})

	suspended := suspendedOnApproval(t, "", "再改一条")
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	require.NoError(t, e.suspend(ctx, *action, suspended))
	require.Len(t, notified, 1)

	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified[0].ID, explorationgraph.ApprovalDecision{Note: "不许再改"}))
	action, err = graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, *action.State, "驳回不结束动作")
	assert.True(t, action.Reviewed())
	rejected, err := graph.RejectedCalls(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, rejected, 1, "规划者从人驳回的操作得知不得再安排它")
	assert.Equal(t, "echo", rejected[0].Call.Tool)
	holdAction(t, graph, taskID, "act-1")

	ac, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, ac.decision, "驳回后重新认领，同样从断点继续")
	echo := &echoTool{}
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	continued := &scriptedProvider{responses: []llm.Response{{Content: outputJSON}}}
	config := &runtime.ReActConfig{SystemPrompt: "新系统提示", LLMProvider: continued, OutputCheck: outputCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	_, err = rt.Run(ctx, config)
	require.NoError(t, err)
	assert.Empty(t, echo.calls, "驳回的调用不执行")
	sent := continued.requests[0].Messages
	require.Len(t, sent, 6)
	assert.Equal(t, "执行了 {\"id\":1}", sent[3].Content, "驳回前做过的都在")
	assert.Equal(t, llm.RoleTool, sent[5].Role)
	assert.Equal(t, "call-9", sent[5].ToolCallID)
	assert.Contains(t, sent[5].Content, "不许再改")
	assert.Contains(t, sent[5].Content, "没有执行")

	ac, err = e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	assert.Nil(t, ac.decision, "每个决定至多续跑一次")
	require.NotNil(t, ac.interrupted)
	note := interruptedApprovalNote(*ac.interrupted)
	assert.Contains(t, note, "被驳回的申请")
	assert.Contains(t, note, "不许再改")
}

// 读执行上下文不取走决定：约束、线索读不到时动作交还待执行，下一次认领照常续跑。取走只发生在
// 续跑那一刻，且只有一次。
func TestApprovalContext_DoesNotConsumeTheDecision(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	open := explorationgraph.StateOpen
	_, err := graph.CreateNode(ctx, explorationgraph.Node{
		ID: "act-1", TaskID: "t-late", Kind: core.KindAction, State: &open, Content: json.RawMessage(`{"instruction":"改数据"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, "t-late", "act-1")
	var notified []approval.Request
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval: func(_ context.Context, r approval.Request) { notified = append(notified, r) }})
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	require.NoError(t, e.suspend(ctx, *action, suspendedOnApproval(t, "", "要改一条测试数据")))
	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified[0].ID, explorationgraph.ApprovalDecision{Approve: true}))
	action, err = graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	holdAction(t, graph, "t-late", "act-1")

	for range 2 {
		ac, err := e.prepareApproval(ctx, *action)
		require.NoError(t, err)
		require.NotNil(t, ac.decision, "读上下文不动决定：交还待执行之后，下一次认领仍续得上")
	}

	echo := &echoTool{}
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	config := &runtime.ReActConfig{LLMProvider: &scriptedProvider{}, OutputCheck: outputCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	require.Len(t, echo.calls, 1, "被批准的调用只执行这一次")
	assert.Contains(t, config.Resume.Result, `执行了 {"id":7}`)

	again := &runtime.ReActConfig{LLMProvider: &scriptedProvider{}, OutputCheck: outputCheck}
	require.ErrorContains(t, e.resume(ctx, rt, *action, again), "已不待续跑", "决定已经取走，续不上第二次")
	assert.Nil(t, again.Resume)
	assert.Len(t, echo.calls, 1, "调用不重放")
}

// 人的最新决定作数：同一次调用先被驳回、后来又被批准，先前的驳回不再列进「人驳回的操作」。
func TestRejectedCalls_LaterApprovalLiftsTheRejection(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-lift"
	open := explorationgraph.StateOpen
	var notified []approval.Request
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval: func(_ context.Context, r approval.Request) { notified = append(notified, r) }})
	for _, id := range []string{"act-rejected", "act-approved"} {
		_, err := graph.CreateNode(ctx, explorationgraph.Node{
			ID: id, TaskID: taskID, Kind: core.KindAction, State: &open, Content: json.RawMessage(`{"instruction":"改数据"}`),
		})
		require.NoError(t, err)
		holdAction(t, graph, taskID, id)
		action, err := graph.GetNode(ctx, id)
		require.NoError(t, err)
		require.NoError(t, e.suspend(ctx, *action, suspendedOnApproval(t, "", "要改一条测试数据")))
	}
	require.Len(t, notified, 2)

	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified[0].ID, explorationgraph.ApprovalDecision{Note: "先不做"}))
	rejected, err := graph.RejectedCalls(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, rejected, 1, "驳回之后列在人驳回的操作里")

	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified[1].ID, explorationgraph.ApprovalDecision{Approve: true}))
	rejected, err = graph.RejectedCalls(ctx, taskID)
	require.NoError(t, err)
	assert.Empty(t, rejected, "同一次调用后来又被批准：先前的驳回不再作数")
}

// 假设的复现配方含规则所指的操作：以待批准写入并建审批——同一动作里批准过的调用不顶替，复现要
// 人单独批准；引用不成立的（没有这条规则就没有审批）照常待验证。终稿验收同样拦下不成立的引用。
func TestClaimGate(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-claim"
	open := explorationgraph.StateOpen
	_, err := graph.CreateNode(ctx, explorationgraph.Node{
		ID: "act-1", TaskID: taskID, Kind: core.KindAction, State: &open, Content: json.RawMessage(`{"instruction":"x"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, taskID, "act-1")
	var notified []approval.Request
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval: func(_ context.Context, r approval.Request) { notified = append(notified, r) }})
	envelope := json.RawMessage(`{"kind":"steps","recipe":{"steps":"改数据"},"assert":{"description":"看到改动"}}`)
	claim := func(cite *ClaimApproval, ac *approvalContext) *explorationgraph.Node {
		t.Helper()
		node, err := e.createObservationNode(ctx, taskID, "act-1",
			Observation{Statement: "主张", Category: explorationgraph.CategoryHypothesis, Repro: envelope, Approval: cite}, ac)
		require.NoError(t, err)
		return node
	}

	ac := &approvalContext{rules: testRules}
	gated := claim(&ClaimApproval{Rule: "H1", Reason: "复现会改数据"}, ac)
	assert.True(t, gated.HasVerificationStatus(explorationgraph.VerificationAwaitingApproval))
	require.Len(t, notified, 1)
	assert.Equal(t, approval.SubjectClaim, notified[0].Subject)
	assert.Equal(t, gated.ID, notified[0].NodeID)

	again := claim(&ClaimApproval{Rule: "H1", Reason: "复现会改数据"}, ac)
	assert.True(t, again.HasVerificationStatus(explorationgraph.VerificationAwaitingApproval), "每条假设的复现各自要人批准")
	require.Len(t, notified, 2)

	plain := claim(&ClaimApproval{Rule: "H9", Reason: "r"}, ac)
	assert.True(t, plain.HasVerificationStatus(explorationgraph.VerificationPending), "没有这条规则就没有审批")
	assert.Len(t, notified, 2)

	check := outputCheckFor(ac)
	assert.NoError(t, check(`{"status":"completed","observations":[{"category":"hypothesis","approval":{"rule":"H1","reason":"r"}}]}`))
	assert.Error(t, check(`{"status":"completed","observations":[{"category":"hypothesis","approval":{"rule":"H9","reason":"r"}}]}`))
	assert.Error(t, outputCheckFor(&approvalContext{})(`{"status":"completed","observations":[{"approval":{"rule":"H1","reason":"r"}}]}`),
		"没有审批规则时不应引用")
}
