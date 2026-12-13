package executor

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/llm/llmtest"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/registry"
)

// vetoedAction 造出一个被人连动作一起否决的动作：执行到一半被拦下、动作挂起等人决定，人驳回这一次
// 调用时否决了整个动作。动作回到待执行，返回它与审批。
func vetoedAction(t *testing.T, graph *explorationgraph.Store, taskID, note string) (explorationgraph.Node, approval.Request) {
	t.Helper()
	ctx := context.Background()
	action := heldAction(t, graph, taskID, "改数据")
	notified := &notifiedApprovals{}
	require.NoError(t, newApprovalEngine(t, graph, notified).suspend(ctx, *action, suspendedOnApproval(t, graph, taskID, "")))
	require.Len(t, notified.got, 1)
	require.NoError(t, graph.DecideApprovalInMemory(ctx, notified.got[0].ID, approval.Decision{Note: note, VetoAction: true}))
	action, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	return *action, notified.got[0]
}

// vetoEngine 是带工具与审批规则的执行引擎：模型服务按 replies 依次回复，工具是过门的 echo（过门的
// 口径同工具链上的审批门）。不配讲述者：配了它模型调用走流式，假服务只应答非流式。
func vetoEngine(t *testing.T, graph *explorationgraph.Store, taskID string, replies ...llmtest.Reply) (*Engine, *llmtest.Server, *gatedEcho) {
	t.Helper()
	srv := llmtest.New(t, replies...)
	echo := newGatedEcho(graph, taskID)
	reg := registry.New()
	reg.Register(echo)
	return NewEngine(EngineConfig{
		Router: srv.Router(), Graph: graph, AgentRunID: testRunID, Charter: "章程", Logger: zerolog.Nop(),
		Registry: NewRegistry(reg), FunctionTools: []string{"*"},
		ApprovalRules: func(context.Context) ([]approval.Rule, error) { return testRules, nil },
	}), srv, echo
}

// 人连动作一起否决：执行者重新认领后只跑一轮没有工具的收尾——人的决定（含否决）作为被拦下的那次
// 调用的结果交回，模型把已经查明的事实写成终稿；观察照常落图，动作以被人否决结束（否决方是人、
// 只否决这一步、原因是人的理由）。模型想接着调工具也没有工具可用：被拦下的调用不执行。
func TestVetoedAction_WrapsUpWithoutToolsAndEndsRejected(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-veto"
	action, _ := vetoedAction(t, graph, taskID, "这个数据不许动")
	assert.Equal(t, explorationgraph.StateOpen, *action.State, "连动作一起否决，动作同样回到待执行：由执行者交回已查明的事实后收尾")
	assert.True(t, action.Reviewed(), "人决定过：排在规划者的动作前面被认领")

	engine, srv, echo := vetoEngine(t, graph, taskID, llmtest.Text(outputJSON))
	a := NewAgent(AgentConfig{TaskID: taskID, AgentRunID: testRunID, Graph: graph, Executor: engine,
		EventBus: bus.New(ctx), Logger: zerolog.Nop()})
	require.NoError(t, a.executeAction(ctx, claimed(t, a, graph, action.ID)))

	got := mustNode(t, graph, "act-1")
	assert.Equal(t, explorationgraph.StateRejected, *got.State, "动作以被人否决结束")
	assert.Equal(t, explorationgraph.SourceUser, got.RejectedBy())
	assert.Equal(t, explorationgraph.RejectStep, got.RejectionScope())
	require.NotNil(t, got.StateReason)
	assert.Equal(t, "这个数据不许动", *got.StateReason, "原因是人写的理由")
	obs, err := graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	require.NoError(t, err)
	require.Len(t, obs, 1, "收尾交回的观察照常落图")
	assert.Equal(t, "admin/password 可登录", obs[0].Statement())
	assert.Empty(t, echo.calls, "被拦下的调用不执行")

	// 只调一次模型：系统提示里不列工具，人的决定（含否决）作为被拦下的那次调用的结果交回，终稿即是收尾
	reqs := srv.Requests()
	require.Len(t, reqs, 1, "收尾一轮只有一次模型调用")
	system := reqs[0].Messages[0].Content
	assert.Contains(t, system, "（无可用工具）", "这一轮不装配工具")
	assert.NotContains(t, system, "- echo:", "工具清单里没有本来可用的工具")
	assert.NotContains(t, system, "<approval_rules>", "没有工具就没有要过门的调用，规则块不拼")
	last := reqs[0].Messages[len(reqs[0].Messages)-1]
	assert.Equal(t, llm.RoleTool, last.Role)
	assert.Equal(t, "人驳回了这一调用（H1「写操作」），理由：这个数据不许动。这一调用没有执行。"+
		"人同时否决了这个动作：余下的步骤不再做，这次运行没有提供工具。", last.Content)

	// 决定至多续跑一次：收尾之后动作已结束，审批记着人连动作一起否决了它
	all, err := graph.TaskApprovals(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, approval.StatusRejected, all[0].Status)
	assert.True(t, all[0].VetoAction)
	require.NotNil(t, all[0].ResumedAt)
}

// 收尾一轮没能写成（模型调用出错）：人的否决不因收尾没成而作废，动作照样以否决结束。
func TestVetoedAction_EndsRejectedEvenIfWrapUpFails(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	const taskID = "t-veto-fail"
	action, _ := vetoedAction(t, graph, taskID, "不要做这个动作")
	// 假服务只备了一个回复：终稿被截断之后运行时请模型重述，之后的请求都是 500，收尾一轮以错误收场
	engine, _, _ := vetoEngine(t, graph, taskID, llmtest.Text(""))
	a := NewAgent(AgentConfig{TaskID: taskID, AgentRunID: testRunID, Graph: graph, Executor: engine,
		EventBus: bus.New(context.Background()), Logger: zerolog.Nop()})
	require.NoError(t, a.executeAction(context.Background(), claimed(t, a, graph, action.ID)))

	got := mustNode(t, graph, "act-1")
	assert.Equal(t, explorationgraph.StateRejected, *got.State, "收尾没成，动作照样以否决结束")
	assert.Equal(t, explorationgraph.SourceUser, got.RejectedBy())
	require.NotNil(t, got.StateReason)
	assert.Equal(t, "不要做这个动作", *got.StateReason)
	obs, err := graph.ListNodesByKind(context.Background(), taskID, core.KindObservation)
	require.NoError(t, err)
	assert.Empty(t, obs, "终稿没有写成，没有观察可落")
}

// 上一次的收尾一轮被打断（决定已经续跑过、断点已清）：重新认领后不再跑，也不调模型，动作直接以
// 否决结束。
func TestVetoedAction_InterruptedWrapUpEndsRejectedWithoutRunning(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-veto-cut"
	action, _ := vetoedAction(t, graph, taskID, "整个动作都不要做")
	holdAction(t, graph, taskID, "act-1") // 上一次的收尾：认领、取走决定，随后被打断
	_, err := graph.TakeDecision(ctx, taskID, action.ID, testRunID)
	require.NoError(t, err)
	// 交还给这一次（被回收或中断的动作都回到待执行，由新的认领重做）
	ok, err := graph.ReleaseAction(ctx, taskID, action.ID, testRunID)
	require.NoError(t, err)
	require.True(t, ok)

	// 假服务一个回复都不备：调了模型就会以 500 失败，这里根本不该调
	engine, srv, _ := vetoEngine(t, graph, taskID)
	holdAction(t, graph, taskID, "act-1")
	held, err := graph.GetNode(ctx, "act-1")
	require.NoError(t, err)
	outcome, err := engine.Execute(ctx, *held)
	require.NoError(t, err)
	assert.Equal(t, OutcomeRejected, outcome)
	assert.Empty(t, srv.Requests(), "不再跑收尾一轮")

	got := mustNode(t, graph, "act-1")
	assert.Equal(t, explorationgraph.StateRejected, *got.State)
	assert.Equal(t, explorationgraph.SourceUser, got.RejectedBy())
	require.NotNil(t, got.StateReason)
	assert.Equal(t, "整个动作都不要做", *got.StateReason)
}

// 时间线上这一轮的叙述写明动作被人否决，不写成「执行完成」。
func TestOutputNarrative_Vetoed(t *testing.T) {
	output := ParseOutput(&runtime.ReActResult{FinalAnswer: outputJSON})
	assert.Equal(t, "动作被人否决，交回已经查明的事实 · 1 条观察\n\n登录成功并建立了会话", outputNarrative(output, true))
	assert.Equal(t, "执行完成 · 1 条观察\n\n登录成功并建立了会话", outputNarrative(output, false), "没有否决的照旧")
}
