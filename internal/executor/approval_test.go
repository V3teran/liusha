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

// 挂起落图：动作转入待批准、带审批 ID，审批存下调用与对话历史；人批准后动作回到待执行，
// 重新认领时取走被批准的调用（至多一次），系统原样执行，结果补在挂起的那个调用之后、
// 系统提示换成新组装的。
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

	payload, err := json.Marshal(approvalSuspension{Rule: testRules[0], Reason: "要改一条测试数据",
		Call: approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":7}`)}})
	require.NoError(t, err)
	suspended := &runtime.ReActResult{
		Status: runtime.ReActStatusSuspended,
		MessageHistory: []llm.Message{
			{Role: llm.RoleSystem, Content: "旧系统提示"},
			{Role: llm.RoleUser, Content: "## 动作指令\n改数据"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call-9", Name: approvalRequestName, Arguments: payload}}},
		},
		Suspension: &runtime.Suspension{ToolCallID: "call-9", ToolName: approvalRequestName, Payload: payload},
	}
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

	ac, res, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, res, "批准后重新认领，取走被批准的调用")
	assert.Equal(t, res.Approval.ID, ac.approved["H1"], "本动作批准过的规则，它上报的假设随这次批准待验证")
	echo := &echoTool{}
	observation := e.decisionResult(ctx, []registry.Tool{echo}, res)
	require.Len(t, echo.calls, 1, "被批准的调用原样执行一次")
	assert.JSONEq(t, `{"id":7}`, string(echo.calls[0]))
	assert.Contains(t, observation, "只改这一条", "人的批注交还执行者")
	assert.Contains(t, observation, `执行了 {"id":7}`)

	history, err := resumeHistory(res.Checkpoint, "新系统提示", observation)
	require.NoError(t, err)
	require.Len(t, history, 4)
	assert.Equal(t, llm.Message{Role: llm.RoleSystem, Content: "新系统提示"}, history[0], "系统提示换成新组装的（约束与规则可能已改）")
	assert.Equal(t, llm.RoleAssistant, history[2].Role)
	assert.Equal(t, llm.Message{Role: llm.RoleTool, ToolCallID: "call-9", Content: observation}, history[3])

	// 至多执行一次：再次认领时不再取到；之前的执行被中断时如实说明
	_, again, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	assert.Nil(t, again)
	ac, _, err = e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, ac.interrupted)
	assert.Contains(t, interruptedApprovalNote(*ac.interrupted), "不要再执行同一操作")
}

// 驳回的是那一次调用而不是动作：动作同样回到待执行、断点保留，重新认领时调用不执行，交还的是
// 人的理由，执行者从断点继续做完其余部分——驳回前这个动作做过的（包括此前批准执行过的调用的
// 结果）都在对话历史里，不丢。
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

	payload, err := json.Marshal(approvalSuspension{Rule: testRules[0], Reason: "再改一条",
		Call: approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":8}`)}})
	require.NoError(t, err)
	suspended := &runtime.ReActResult{
		Status: runtime.ReActStatusSuspended,
		MessageHistory: []llm.Message{
			{Role: llm.RoleUser, Content: "## 动作指令\n改数据"},
			{Role: llm.RoleTool, ToolCallID: "call-1", Content: "此前批准执行的结果：登录成功"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call-2", Name: approvalRequestName, Arguments: payload}}},
		},
		Suspension: &runtime.Suspension{ToolCallID: "call-2", ToolName: approvalRequestName, Payload: payload},
	}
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

	ac, res, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, res, "驳回后重新认领，同样从断点继续")
	assert.Empty(t, ac.approved, "驳回的规则不算批准过")
	echo := &echoTool{}
	observation := e.decisionResult(ctx, []registry.Tool{echo}, res)
	assert.Empty(t, echo.calls, "驳回的调用不执行")
	assert.Contains(t, observation, "不许再改")
	assert.Contains(t, observation, "没有执行")

	history, err := resumeHistory(res.Checkpoint, "新系统提示", observation)
	require.NoError(t, err)
	require.Len(t, history, 5)
	assert.Equal(t, "此前批准执行的结果：登录成功", history[2].Content, "驳回前做过的都在")
	assert.Equal(t, llm.Message{Role: llm.RoleTool, ToolCallID: "call-2", Content: observation}, history[4])

	_, again, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	assert.Nil(t, again, "每个决定至多续跑一次")
	ac, _, err = e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, ac.interrupted)
	note := interruptedApprovalNote(*ac.interrupted)
	assert.Contains(t, note, "被驳回的申请")
	assert.Contains(t, note, "不许再改")
}

// 假设的复现配方含规则所指的操作：以待批准写入并建审批；同一动作批准过这条规则的随那次批准
// 直接待验证；引用不成立的（没有这条规则就没有审批）照常待验证。终稿验收同样拦下不成立的引用。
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

	inherited := claim(&ClaimApproval{Rule: "H1", Reason: "复现会改数据"}, &approvalContext{rules: testRules, approved: map[string]string{"H1": "ap-1"}})
	assert.True(t, inherited.HasVerificationStatus(explorationgraph.VerificationPending), "本动作批准过这条规则，随那次批准待验证")
	assert.Equal(t, "ap-1", inherited.ApprovalID())

	plain := claim(&ClaimApproval{Rule: "H9", Reason: "r"}, ac)
	assert.True(t, plain.HasVerificationStatus(explorationgraph.VerificationPending), "没有这条规则就没有审批")
	assert.Len(t, notified, 1)

	check := outputCheckFor(ac)
	assert.NoError(t, check(`{"status":"completed","observations":[{"category":"hypothesis","approval":{"rule":"H1","reason":"r"}}]}`))
	assert.Error(t, check(`{"status":"completed","observations":[{"category":"hypothesis","approval":{"rule":"H9","reason":"r"}}]}`))
	assert.Error(t, outputCheckFor(&approvalContext{})(`{"status":"completed","observations":[{"approval":{"rule":"H1","reason":"r"}}]}`),
		"没有审批规则时不应引用")
}
