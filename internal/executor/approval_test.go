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
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/reasontest"
	"github.com/V3teran/liusha/internal/registry"
)

// testRules：H1 拦 id 为 7 的 echo。
var testRules = []approval.Rule{{ID: "r1", Code: "H1", Name: "写操作", Description: "改动目标数据之前", Enabled: true,
	Triggers: []approval.Trigger{{Tool: "echo", Conditions: []approval.Condition{
		{Field: "id", Match: approval.MatchIs, Values: []string{"7"}},
	}}}}}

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

// gatedEcho 在执行之前过审批的门，口径同工具链上的拦截（coordinator 的 approval_gate）：比中规则、
// 人没决定过就挂起（内容是 approval.Suspension），人批准过就执行，驳回过就不执行、交还人的理由。
// 人的决定取本任务在图上的审批。
type gatedEcho struct {
	echoTool
	gate approval.Gate
}

func newGatedEcho(graph *explorationgraph.Store, taskID string) *gatedEcho {
	return &gatedEcho{gate: approval.Gate{
		Rules:     func(context.Context) ([]approval.Rule, error) { return testRules, nil },
		Approvals: func(ctx context.Context) ([]approval.Request, error) { return graph.TaskApprovals(ctx, taskID) },
	}}
}

func (t *gatedEcho) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	op, err := registry.ParamOperation("echo", args)
	if err != nil {
		return registry.ToolResult{}, err
	}
	a, err := t.gate.Assess(ctx, []registry.Operation{op})
	if err != nil {
		return registry.ToolResult{Error: err.Error()}, nil
	}
	switch a.Outcome {
	case approval.Denied:
		return registry.ToolResult{Error: approval.DeniedNote(a)}, nil
	case approval.Ask:
		payload, err := json.Marshal(approval.Suspension{
			Rule: a.Rule, Reason: a.Reason, Call: approval.Call{Tool: "echo", Arguments: args}, Operations: a.Operations,
		})
		if err != nil {
			return registry.ToolResult{}, err
		}
		return registry.ToolResult{Output: approval.AskNote(a), Suspend: payload}, nil
	}
	return t.echoTool.Execute(ctx, args)
}

// suspendedOnApproval 跑一次被挂起的运行，返回挂起的结果（检查点由运行时交出）：模型先调一次
// 普通的 echo，再调一次比中规则的 echo，运行停在这次调用上。
func suspendedOnApproval(t *testing.T, graph *explorationgraph.Store, taskID, systemPrompt string) *runtime.ReActResult {
	t.Helper()
	provider := llmtest.New().
		ToolCalls(llm.ToolCall{ID: "call-1", Name: "echo", Arguments: json.RawMessage(`{"id":1}`)}).
		ToolCalls(llm.ToolCall{ID: "call-9", Name: "echo", Arguments: json.RawMessage(`{"id":7}`)})
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(newGatedEcho(graph, taskID)))
	result, err := rt.Run(context.Background(), &runtime.ReActConfig{
		Objective: "## 动作指令\n改数据", SystemPrompt: systemPrompt, LLMProvider: provider.Provider(llm.CallExecutor),
		Narrator: reasontest.New(), OutputCheck: stepsEngine().finalAnswerCheck,
	})
	require.NoError(t, err)
	require.Equal(t, runtime.ReActStatusSuspended, result.Status, "调用比中规则，运行停在这次调用上")
	require.NotEmpty(t, result.Suspension.Checkpoint)
	return result
}

func heldAction(t *testing.T, graph *explorationgraph.Store, taskID, instruction string) *explorationgraph.Node {
	t.Helper()
	return heldActionID(t, graph, taskID, "act-1", instruction)
}

func heldActionID(t *testing.T, graph *explorationgraph.Store, taskID, id, instruction string) *explorationgraph.Node {
	t.Helper()
	open := explorationgraph.StateOpen
	_, err := graph.CreateNode(context.Background(), explorationgraph.Node{
		ID: id, TaskID: taskID, Kind: core.KindAction, State: &open, Content: json.RawMessage(`{"instruction":"` + instruction + `"}`),
	})
	require.NoError(t, err)
	holdAction(t, graph, taskID, id)
	action, err := graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	return action
}

type notifiedApprovals struct{ got []approval.Request }

func (n *notifiedApprovals) record(_ context.Context, r approval.Request) { n.got = append(n.got, r) }

func newApprovalEngine(t *testing.T, graph *explorationgraph.Store, notified *notifiedApprovals) *Engine {
	t.Helper()
	return NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		OnApproval:    notified.record,
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil }})
}

// rejectedInForce 列出本任务仍然作数的驳回（规划者看到的「人驳回的操作」）。
func rejectedInForce(t *testing.T, graph *explorationgraph.Store, taskID string) []approval.Request {
	t.Helper()
	all, err := graph.TaskApprovals(context.Background(), taskID)
	require.NoError(t, err)
	return approval.RejectedInForce(all)
}

// 挂起落图：动作转入待批准、带审批 ID，审批存下被拦下的调用、比中规则的操作与检查点（记在执行者
// 名下）；人批准后动作回到待执行，重新认领时取走决定（至多一次），系统原样执行被批准的调用——
// 它照样过审批的门，人批准过这个操作，门放行——结果作为挂起的那次调用的结果交回，系统提示换成
// 新组装的：挂着之前做过的都在对话里。
func TestSuspendApproveResume(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-approval"
	action := heldAction(t, graph, taskID, "改数据")
	notified := &notifiedApprovals{}
	e := newApprovalEngine(t, graph, notified)

	suspended := suspendedOnApproval(t, graph, taskID, "旧系统提示")
	require.NoError(t, e.suspend(ctx, *action, suspended))

	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateAwaitingApproval, *action.State)
	require.Len(t, notified.got, 1)
	req := notified.got[0]
	assert.Equal(t, req.ID, action.ApprovalID())
	assert.Equal(t, approval.RequestedByExecutor, req.RequestedBy)
	assert.Equal(t, "H1", req.RuleCode)
	assert.Contains(t, req.Reason, "比中 H1「写操作」", "审批上的理由写明比中了哪条规则")
	assert.Equal(t, "echo", req.Call.Tool)
	assert.JSONEq(t, `{"id":7}`, string(req.Call.Arguments))
	assert.Equal(t, []registry.Operation{{Tool: "echo", Fields: map[string]string{"id": "7"}}}, req.Operations,
		"审批存下比中规则的操作：人决定的就是它")

	// 人批准（批注随结果交还），动作回到待执行；新一次执行认领它
	require.NoError(t, graph.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: true, Note: "只改这一条。"}))
	action, err = graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, *action.State)
	assert.True(t, action.Reviewed(), "经人审过的动作监察者不能否决")
	assert.Equal(t, 0, explorationgraph.DispatchRank(*action, nil), "经人审过的动作带着断点在等，派发与用户指派同档")
	holdAction(t, graph, taskID, "act-1")

	ac, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, ac.decision, "批准后重新认领，人已决定的审批等着续跑")
	assert.Nil(t, ac.interrupted)

	// 一切就绪之后才取走决定：取走了就一定续跑，被批准的调用经运行时原样执行一次
	echo := newGatedEcho(graph, taskID)
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	continued := llmtest.New().Reply(outputJSON)
	config := &runtime.ReActConfig{SystemPrompt: "新系统提示", LLMProvider: continued.Provider(llm.CallExecutor),
		Narrator: reasontest.New(), OutputCheck: stepsEngine().finalAnswerCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	require.Len(t, echo.calls, 1, "被批准的调用原样执行一次：门放行了人批准过的操作")
	assert.JSONEq(t, `{"id":7}`, string(echo.calls[0]))

	again, err := rt.Run(ctx, config)
	require.NoError(t, err)
	assert.Equal(t, runtime.ReActStatusSuccess, again.Status)
	assert.Len(t, echo.calls, 1, "续跑不重放被批准的调用")
	sent := continued.Calls()[0].Messages
	require.Len(t, sent, 6)
	assert.Equal(t, llm.Message{Role: llm.RoleSystem, Content: "新系统提示"}, sent[0], "系统提示换成新组装的（规则可能已改）")
	assert.Equal(t, "## 动作指令\n改数据", sent[1].Content, "目标还在，不重给")
	assert.Equal(t, "执行了 {\"id\":1}", sent[3].Content, "挂着之前做过的都在")
	assert.Equal(t, "echo", sent[4].ToolCalls[0].Name, "停在执行者自己发出的那次调用上")
	assert.Equal(t, llm.RoleTool, sent[5].Role)
	assert.Equal(t, "call-9", sent[5].ToolCallID, "人的决定作为挂起的那个调用的结果交回")
	assert.Contains(t, sent[5].Content, "批注：只改这一条。系统已把它交付执行", "人的批注交还执行者；批注自带的句号不会拼成「。。」")
	assert.Contains(t, sent[5].Content, `执行了 {"id":7}`)

	// 至多续跑一次：再次认领时决定已取走，之前的执行被中断时如实说明
	settled, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	assert.Nil(t, settled.decision)
	require.NotNil(t, settled.interrupted)
	note := interruptedApprovalNote(*settled.interrupted)
	assert.Contains(t, note, "上次续跑被中断的批准调用")
	assert.Contains(t, note, "可能已经执行过")
	assert.Contains(t, note, "不会再问", "人批准过这个操作：重做时照常调用，门放行")
}

// 等人决定期间，人对同一个操作又做了新的决定（驳回）：续跑时被批准的调用照样过门，人最新的决定
// 是驳回，就不执行——交还的结果写明人驳回过这个操作，不能写着执行了。
func TestApprovedCall_DeniedOnResumeByLaterRejection(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-overruled"
	notified := &notifiedApprovals{}
	e := newApprovalEngine(t, graph, notified)
	for _, id := range []string{"act-1", "act-2"} {
		action := heldActionID(t, graph, taskID, id, "改数据")
		require.NoError(t, e.suspend(ctx, *action, suspendedOnApproval(t, graph, taskID, "")))
	}
	require.Len(t, notified.got, 2)
	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[0].ID, approval.Decision{Approve: true}))
	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[1].ID, approval.Decision{Note: "改主意了"}))

	holdAction(t, graph, taskID, "act-1")
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	echo := newGatedEcho(graph, taskID)
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	config := &runtime.ReActConfig{LLMProvider: llmtest.New().Provider(llm.CallExecutor), Narrator: reasontest.New(),
		OutputCheck: stepsEngine().finalAnswerCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	assert.Empty(t, echo.calls, "人最新的决定是驳回：被批准的调用也不执行")
	assert.Contains(t, config.Resume.Result, "人驳回过这个操作")
	assert.Contains(t, config.Resume.Result, "改主意了")
}

// 驳回的是那一次调用而不是动作：动作同样回到待执行、断点保留，重新认领时调用不执行，交回的是
// 人的理由，执行者从断点继续做完其余部分——驳回前这个动作做过的都在对话历史里，不丢。
func TestSuspendRejectResume(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-reject"
	action := heldAction(t, graph, taskID, "改数据")
	notified := &notifiedApprovals{}
	e := newApprovalEngine(t, graph, notified)

	require.NoError(t, e.suspend(ctx, *action, suspendedOnApproval(t, graph, taskID, "")))
	require.Len(t, notified.got, 1)

	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[0].ID, approval.Decision{Note: "不许再改。"}))
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, *action.State, "驳回不结束动作")
	assert.True(t, action.Reviewed())
	rejected := rejectedInForce(t, graph, taskID)
	require.Len(t, rejected, 1, "规划者从人驳回的操作得知不得再安排它")
	assert.Equal(t, "echo", rejected[0].Call.Tool)
	holdAction(t, graph, taskID, "act-1")

	ac, err := e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	require.NotNil(t, ac.decision, "驳回后重新认领，同样从断点继续")
	echo := newGatedEcho(graph, taskID)
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	continued := llmtest.New().Reply(outputJSON)
	config := &runtime.ReActConfig{SystemPrompt: "新系统提示", LLMProvider: continued.Provider(llm.CallExecutor),
		Narrator: reasontest.New(), OutputCheck: stepsEngine().finalAnswerCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	_, err = rt.Run(ctx, config)
	require.NoError(t, err)
	assert.Empty(t, echo.calls, "驳回的调用不执行")
	sent := continued.Calls()[0].Messages
	require.Len(t, sent, 6)
	assert.Equal(t, "执行了 {\"id\":1}", sent[3].Content, "驳回前做过的都在")
	assert.Equal(t, llm.RoleTool, sent[5].Role)
	assert.Equal(t, "call-9", sent[5].ToolCallID)
	assert.Contains(t, sent[5].Content, "理由：不许再改。这一调用没有执行。", "人的理由交还执行者；理由自带的句号不会拼成「。。」")
	assert.NotContains(t, sent[5].Content, "。。")

	ac, err = e.prepareApproval(ctx, *action)
	require.NoError(t, err)
	assert.Nil(t, ac.decision, "每个决定至多续跑一次")
	require.NotNil(t, ac.interrupted)
	// 被驳回的调用不另写说明（那次续跑被中断对它没有别的含义）：它列在「人驳回的操作」里，带着人的理由
	assert.Contains(t, interruptedApprovalNote(*ac.interrupted), "")
	// 被驳回的操作进系统提示词，不再走 objective 路径；ac.rejected 仍携带数据
	assert.Len(t, ac.rejected, 1)
	assert.Contains(t, approval.RejectedBlock(ac.rejected), "理由：不许再改\n")
	assert.NotContains(t, approval.RejectedBlock(ac.rejected), "。。")
}

// 读执行上下文不取走决定：约束、线索读不到时动作交还待执行，下一次认领照常续跑。取走只发生在
// 续跑那一刻，且只有一次。
func TestApprovalContext_DoesNotConsumeTheDecision(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-late"
	action := heldAction(t, graph, taskID, "改数据")
	notified := &notifiedApprovals{}
	e := newApprovalEngine(t, graph, notified)
	require.NoError(t, e.suspend(ctx, *action, suspendedOnApproval(t, graph, taskID, "")))
	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[0].ID, approval.Decision{Approve: true}))
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	holdAction(t, graph, taskID, "act-1")

	for range 2 {
		ac, err := e.prepareApproval(ctx, *action)
		require.NoError(t, err)
		require.NotNil(t, ac.decision, "读上下文不动决定：交还待执行之后，下一次认领仍续得上")
	}

	echo := newGatedEcho(graph, taskID)
	rt := runtime.NewReActRuntime()
	require.NoError(t, rt.RegisterTool(echo))
	config := &runtime.ReActConfig{LLMProvider: llmtest.New().Provider(llm.CallExecutor), Narrator: reasontest.New(),
		OutputCheck: stepsEngine().finalAnswerCheck}
	require.NoError(t, e.resume(ctx, rt, *action, config))
	require.Len(t, echo.calls, 1, "被批准的调用只执行这一次")
	assert.Contains(t, config.Resume.Result, `执行了 {"id":7}`)

	again := &runtime.ReActConfig{LLMProvider: llmtest.New().Provider(llm.CallExecutor), Narrator: reasontest.New(),
		OutputCheck: stepsEngine().finalAnswerCheck}
	require.ErrorContains(t, e.resume(ctx, rt, *action, again), "已不待续跑", "决定已经取走，续不上第二次")
	assert.Nil(t, again.Resume)
	assert.Len(t, echo.calls, 1, "调用不重放")
}

// 人的最新决定作数：同一个操作先被驳回、后来又被批准，先前的驳回不再列进「人驳回的操作」。
func TestRejectedCalls_LaterApprovalLiftsTheRejection(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-lift"
	notified := &notifiedApprovals{}
	e := newApprovalEngine(t, graph, notified)
	for _, id := range []string{"act-rejected", "act-approved"} {
		action := heldActionID(t, graph, taskID, id, "改数据")
		require.NoError(t, e.suspend(ctx, *action, suspendedOnApproval(t, graph, taskID, "")))
	}
	require.Len(t, notified.got, 2)

	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[0].ID, approval.Decision{Note: "先不做"}))
	require.Len(t, rejectedInForce(t, graph, taskID), 1, "驳回之后列在人驳回的操作里")

	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[1].ID, approval.Decision{Approve: true}))
	assert.Empty(t, rejectedInForce(t, graph, taskID), "同一个操作后来又被批准：先前的驳回不再作数")
}

// 假设写入即待验证：验证要做的调用要不要人批准，由评估者那一侧的门判断，执行者只如实上报——
// 有审批规则也不在执行者这里拦。
func TestHypothesisIsReportedPending(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-claim"
	heldAction(t, graph, taskID, "x")
	notified := &notifiedApprovals{}
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil },
		OnApproval:    notified.record})

	node, err := e.createObservationNode(ctx, taskID, "act-1", Observation{
		Statement: "主张", Category: explorationgraph.CategoryHypothesis,
		Repro: json.RawMessage(`{"kind":"steps","recipe":{"steps":"改数据"},"assert":{"description":"看到改动"}}`),
	})
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationPending))
	assert.Empty(t, notified.got, "执行者不为假设发起审批")
}

// 本任务里人驳回过的调用列进别的动作的输入：门只认一模一样的操作，换个写法拦不住，执行者要知道
// 人已经说了不——拦下它的规则后来一条都不剩时照样列。批准过的、没有审批的门时都不列。
func TestRejectedOperationsListedForOtherActions(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-rejected"
	heldActionID(t, graph, taskID, "a-old", "改一条数据")
	call := approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":7}`)}
	req, err := graph.SuspendAction(ctx, taskID, "a-old", testRunID, approval.Draft{Suspension: approval.Suspension{
		Rule: testRules[0], Reason: "比中 H1", Call: call,
		Operations: []registry.Operation{{Tool: "echo", Fields: map[string]string{"id": "7"}}},
	}})
	require.NoError(t, err)
	require.NoError(t, graph.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Note: "不许改这一条。"}))

	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil }})
	ac, err := e.prepareApproval(ctx, explorationgraph.Node{ID: "a-new", TaskID: taskID})
	require.NoError(t, err)
	require.Len(t, ac.rejected, 1)
	note := approval.RejectedBlock(ac.rejected)
	// 只陈述数据：被驳回的操作（与门比对的是同一个写法）、规则、人的理由，以及系统的处置范围；人说了不
	// 之后怎么做写在章程里，这里没有指导语
	for _, want := range []string{"- echo（id：7）（H1「写操作」），理由：不许改这一条\n", "工具与参数都与它们相同的操作，系统不再执行"} {
		assert.Contains(t, note, want)
	}
	assert.NotContains(t, note, "不要")
	assert.NotContains(t, note, "。。")

	// 拦下它的规则后来一条都不剩：门不再挡这个操作，人说过的话却不作废，照样列
	ruleless := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop(),
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return nil, nil }})
	ac, err = ruleless.prepareApproval(ctx, explorationgraph.Node{ID: "a-new", TaskID: taskID})
	require.NoError(t, err)
	assert.Len(t, ac.rejected, 1, "规则都不剩时，仍然作数的驳回照样列")

	none := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	ac, err = none.prepareApproval(ctx, explorationgraph.Node{ID: "a-new", TaskID: taskID})
	require.NoError(t, err)
	assert.Empty(t, approval.RejectedBlock(ac.rejected), "没有审批的门时不读也不列")
}
