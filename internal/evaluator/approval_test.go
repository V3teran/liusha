package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/reasontest"
	"github.com/V3teran/liusha/internal/registry"
)

// prerunRules：H1 拦机器预跑要发的请求（测试用复现通道把配方原文记成操作，见 recipeOps）。
var prerunRules = []approval.Rule{{ID: "r1", Code: "H1", Name: "改数据", Enabled: true, Triggers: []approval.Trigger{{
	Tool: "http_request", Conditions: []approval.Condition{{Field: "recipe", Match: approval.MatchContains, Values: []string{"stub"}}},
}}}}

// countingReplayer 记下机器复现做了几次，结论按配置。
type countingReplayer struct {
	recipeOps
	runs atomic.Int32
}

func (r *countingReplayer) Replay(context.Context, json.RawMessage) (Result, error) {
	r.runs.Add(1)
	return Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}, nil
}

// scriptedJudge 记下每次判定的输入与取走的决定（与真的判定一样，开始判定时才取）；errs 按次序
// 交回（如判定停在要先经人批准的一步上），用完之后坐实。
type scriptedJudge struct {
	mu      sync.Mutex
	inputs  []JudgeInput
	resumes []*explorationgraph.Resumption // 每次判定取走的决定（没有要取的为 nil）
	errs    []error                        // 按次序交回的错误，用完之后判定坐实
}

func (j *scriptedJudge) Judge(ctx context.Context, in JudgeInput) (Verdict, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.inputs = append(j.inputs, in)
	var resume *explorationgraph.Resumption
	if in.TakeResume != nil {
		r, err := in.TakeResume(ctx)
		if err != nil {
			return Verdict{}, err
		}
		if r != nil && len(r.Checkpoint) > 0 {
			resume = r
		}
	}
	j.resumes = append(j.resumes, resume)
	if len(j.errs) > 0 {
		err := j.errs[0]
		j.errs = j.errs[1:]
		return Verdict{}, err
	}
	return Verdict{Verdict: VerdictConfirmed, Reasoning: "复现成立"}, nil
}

// approvalFixture 是一条待验证假设（stub 形状的配方），连同评估者、它的门与记下的审批通知。
type approvalFixture struct {
	graph    *explorationgraph.Store
	agent    *Agent
	replayer *countingReplayer
	judge    *scriptedJudge
	notified []approval.Request
	rulesErr error // 非 nil 时读审批规则失败（配置库不可达）
}

const approvalTask = "t-eval-approval"

func newApprovalFixture(t *testing.T, rules []approval.Rule, judgeErrs ...error) *approvalFixture {
	t.Helper()
	f := &approvalFixture{graph: explorationgraph.NewMemoryStore(), replayer: &countingReplayer{}, judge: &scriptedJudge{errs: judgeErrs}}
	gate := gateWith(f.graph, f.replayer, &fakeClaimSink{}).WithJudge(f.judge)
	f.agent = NewAgent(AgentConfig{

		TaskID: approvalTask, AgentRunID: "run-1", Gate: gate, EventBus: bus.New(context.Background()), Graph: f.graph,
		Logger: zerolog.Nop(),
		Approvals: approval.Gate{
			Rules:     func(context.Context) ([]approval.Rule, error) { return rules, f.rulesErr },
			Approvals: func(ctx context.Context) ([]approval.Request, error) { return f.graph.TaskApprovals(ctx, approvalTask) },
		},
		OnApproval: func(_ context.Context, r approval.Request) { f.notified = append(f.notified, r) },
	})
	return f
}

// hypothesis 建一条待验证假设并返回它的 ID。
func (f *approvalFixture) hypothesis(t *testing.T, id, statement string) string {
	t.Helper()
	pending := explorationgraph.VerificationPending
	_, err := f.graph.CreateNode(context.Background(), explorationgraph.Node{
		ID: id, TaskID: approvalTask, Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		VerificationStatus: &pending, CreatedAt: time.Now(),
		Content: json.RawMessage(`{"category":"hypothesis","statement":"` + statement +
			`","repro":{"kind":"stub","recipe":{"op":"change"},"assert":{"marker":"x"}}}`),
	})
	require.NoError(t, err)
	return id
}

// verify 按轮询入口的做法从图上读出假设、验证一次。
func (f *approvalFixture) verify(t *testing.T, id string) {
	t.Helper()
	node, err := f.graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	claim, err := f.agent.claimFromHypothesis(*node)
	require.NoError(t, err)
	require.NoError(t, verifyClaimed(f.agent, id, claim))
}

func (f *approvalFixture) node(t *testing.T, id string) *explorationgraph.Node {
	t.Helper()
	n, err := f.graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	return n
}

// 机器预跑要发的请求比中规则、人没决定过：不预跑、不判定，假设转给人（审批记在评估者名下，没有
// 断点——验证还没开始）。人批准后假设回到待验证，再验证时门放行人批准过的请求，从头验证。
func TestScreenPrerun_AskThenApproved(t *testing.T) {
	f := newApprovalFixture(t, prerunRules)
	id := f.hypothesis(t, "h-1", "改名接口越权")

	f.verify(t, id)
	assert.Zero(t, f.replayer.runs.Load(), "比中规则的预跑不做")
	assert.Empty(t, f.judge.inputs, "没有判定")
	n := f.node(t, id)
	assert.True(t, n.HasVerificationStatus(explorationgraph.VerificationAwaitingApproval))
	require.Len(t, f.notified, 1)
	req := f.notified[0]
	assert.Equal(t, n.ApprovalID(), req.ID)
	assert.Equal(t, approval.RequestedByEvaluator, req.RequestedBy)
	assert.Equal(t, "H1", req.RuleCode)
	assert.Equal(t, replayTool, req.Call.Tool, "审批上记的是这次重放")
	ops, err := f.agent.gate.ReplayOperations(mustClaimRepro(t, n))
	require.NoError(t, err)
	assert.Equal(t, ops, req.Operations)

	require.NoError(t, f.graph.DecideApprovalInMemory(context.Background(), req.ID, approval.Decision{Approve: true}))
	require.True(t, f.node(t, id).HasVerificationStatus(explorationgraph.VerificationPending))

	f.verify(t, id)
	assert.EqualValues(t, 1, f.replayer.runs.Load(), "人批准过的预跑照常做")
	require.Len(t, f.judge.inputs, 1)
	assert.Nil(t, f.judge.resumes[0], "预跑之前被拦下的没有断点：从头判定")
	assert.Equal(t, ops, f.judge.inputs[0].ReplayOps, "判定拿到一次重放会做的操作（重放工具据它过门）")
	assert.True(t, f.node(t, id).HasVerificationStatus(explorationgraph.VerificationConfirmed))
	assert.Len(t, f.notified, 1, "批准过的不再问")
	all, err := f.graph.TaskApprovals(context.Background(), approvalTask)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.NotNil(t, all[0].ResumedAt, "决定已取走")
}

// 人驳回过同样的请求：验证要的正是这一步，不预跑、不再问，假设落为无定论（not_approved）。
func TestScreenPrerun_DeniedSettlesInconclusive(t *testing.T) {
	f := newApprovalFixture(t, prerunRules)
	first := f.hypothesis(t, "h-1", "改名接口越权")
	f.verify(t, first)
	require.Len(t, f.notified, 1)
	require.NoError(t, f.graph.DecideApprovalInMemory(context.Background(), f.notified[0].ID,
		approval.Decision{Note: "不允许改数据"}))
	assert.True(t, f.node(t, first).HasVerificationStatus(explorationgraph.VerificationInconclusive))

	second := f.hypothesis(t, "h-2", "改名接口可越权修改他人资料")
	f.verify(t, second)
	assert.Zero(t, f.replayer.runs.Load())
	assert.Empty(t, f.judge.inputs)
	assert.Len(t, f.notified, 1, "人驳回过同样的请求：不再问第二遍")
	n := f.node(t, second)
	assert.True(t, n.HasVerificationStatus(explorationgraph.VerificationInconclusive))
	assert.Equal(t, explorationgraph.InconclusiveNotApproved, n.InconclusiveReason())
	assert.Contains(t, n.InconclusiveDetail(), "不允许改数据")
}

// 没有规则：照常预跑、判定，不读人的决定。
func TestScreenPrerun_NoRules(t *testing.T) {
	f := newApprovalFixture(t, nil)
	id := f.hypothesis(t, "h-1", "改名接口越权")
	f.verify(t, id)
	assert.EqualValues(t, 1, f.replayer.runs.Load())
	assert.True(t, f.node(t, id).HasVerificationStatus(explorationgraph.VerificationConfirmed))
	assert.Empty(t, f.notified)
}

// 判定途中要做的一步被拦下：这次验证停在那里，假设转给人，审批带着断点；人批准后再验证时从断点
// 继续——判定拿到取走的决定与断点。
func TestJudgeSuspension_ResumesFromCheckpoint(t *testing.T) {
	ops := []registry.Operation{{Tool: "command_run", Fields: map[string]string{"command": "curl -X DELETE x"}}}
	suspended := &SuspendedError{
		Suspension: approval.Suspension{
			Rule: prerunRules[0], Reason: "比中 H1「改数据」", Call: approval.Call{Tool: "command_run", Arguments: json.RawMessage(`{"command":"curl -X DELETE x"}`)},
			Operations: ops,
		},
		Checkpoint: json.RawMessage(`{"v":1}`),
	}
	f := newApprovalFixture(t, nil, suspended)
	id := f.hypothesis(t, "h-1", "删除接口未鉴权")

	f.verify(t, id)
	require.Len(t, f.judge.inputs, 1)
	n := f.node(t, id)
	assert.True(t, n.HasVerificationStatus(explorationgraph.VerificationAwaitingApproval), "停在被拦下的一步上，假设转给人")
	require.Len(t, f.notified, 1)
	req := f.notified[0]
	assert.Equal(t, approval.RequestedByEvaluator, req.RequestedBy)
	assert.Equal(t, "command_run", req.Call.Tool)
	assert.Equal(t, ops, req.Operations)

	require.NoError(t, f.graph.DecideApprovalInMemory(context.Background(), req.ID, approval.Decision{Approve: true, Note: "只删测试数据"}))
	f.verify(t, id)
	require.Len(t, f.judge.inputs, 2)
	resume := f.judge.resumes[1]
	require.NotNil(t, resume, "从断点继续")
	assert.JSONEq(t, `{"v":1}`, string(resume.Checkpoint))
	assert.Equal(t, req.ID, resume.Approval.ID)
	assert.Equal(t, approval.StatusApproved, resume.Approval.Status)
	assert.Equal(t, "只删测试数据", resume.Approval.Note)
	assert.True(t, f.node(t, id).HasVerificationStatus(explorationgraph.VerificationConfirmed))
}

// 人批准之后再验证，复现前的核对读不到审批规则：这一轮不开始、不计失败，人的决定还挂在原处——
// 下一轮照样从断点继续。此前先取走决定再核对，核对一失败决定就没了（续跑时刻已记、断点已清），
// 人批准之前那次判定做到一半的工作全部作废，只能从头验证。
func TestJudgeSuspension_DecisionSurvivesUnreadableRules(t *testing.T) {
	suspended := &SuspendedError{
		Suspension: approval.Suspension{
			Rule: prerunRules[0], Reason: "比中 H1「改数据」", Call: approval.Call{Tool: "command_run", Arguments: json.RawMessage(`{"command":"curl -X DELETE x"}`)},
			Operations: []registry.Operation{{Tool: "command_run", Fields: map[string]string{"command": "curl -X DELETE x"}}},
		},
		Checkpoint: json.RawMessage(`{"v":1}`),
	}
	f := newApprovalFixture(t, nil, suspended)
	id := f.hypothesis(t, "h-1", "删除接口未鉴权")
	f.verify(t, id)
	require.Len(t, f.notified, 1)
	req := f.notified[0]
	require.NoError(t, f.graph.DecideApprovalInMemory(context.Background(), req.ID, approval.Decision{Approve: true}))

	f.rulesErr = errors.New("配置库不可达")
	node, err := f.graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	claim, err := f.agent.claimFromHypothesis(*node)
	require.NoError(t, err)
	err = verifyClaimed(f.agent, id, claim)
	require.ErrorIs(t, err, ErrContextUnavailable, "读不到规则：这一轮不开始，不计失败")
	all, err := f.graph.TaskApprovals(context.Background(), approvalTask)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Nil(t, all[0].ResumedAt, "决定还挂在原处，没有被这一轮取走")

	f.rulesErr = nil
	f.verify(t, id)
	resume := f.judge.resumes[len(f.judge.resumes)-1]
	require.NotNil(t, resume, "下一轮从断点继续")
	assert.JSONEq(t, `{"v":1}`, string(resume.Checkpoint))
	assert.True(t, f.node(t, id).HasVerificationStatus(explorationgraph.VerificationConfirmed))
}

// 判定运行里重放比中规则：运行停在这次重放上，以 SuspendedError 交回（带着调用、操作与断点），
// 重放没有做；人批准后从断点继续，系统先执行被批准的重放、把结果交回模型。
func TestRouterJudge_SuspendsAndResumes(t *testing.T) {
	ops := []registry.Operation{{Tool: "http_request", Fields: map[string]string{"method": "DELETE", "url": "http://127.0.0.1/x"}}}
	var replays atomic.Int32
	replay := func(context.Context) (Result, error) {
		replays.Add(1)
		return Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}, nil
	}
	approved := atomic.Bool{}
	// gateLike 模拟工具链上的审批门：人没批准时让重放挂起，批准之后放行
	gateLike := func(tl registry.Tool) registry.Tool { return &suspendUntilApproved{Tool: tl, approved: &approved} }
	in := JudgeInput{Hypothesis: "删除接口未鉴权", Recipe: json.RawMessage(`{"kind":"stub"}`), Evidence: json.RawMessage(`{}`),
		Replay: replay, ReplayOps: ops}

	model := llmtest.New().ToolCall("repro_replay", `{}`)
	// 配上记录型讲述者：模型调用走生产的流式路径
	_, err := NewRouterJudge(model.Router(t), zerolog.Nop()).WithNarrator(reasontest.New()).
		WithCharter("章程").WithFunctionTools([]string{"repro_replay"}).
		WithToolWrapper(gateLike).Judge(context.Background(), in)
	var suspended *SuspendedError
	require.True(t, errors.As(err, &suspended), "判定停在被拦下的重放上：%v", err)
	assert.Zero(t, replays.Load(), "被拦下的重放没有做")
	assert.Equal(t, "repro_replay", suspended.Suspension.Call.Tool)
	assert.Equal(t, ops, suspended.Suspension.Operations)
	require.NotEmpty(t, suspended.Checkpoint)

	approved.Store(true)
	decidedAt := time.Now()
	in.TakeResume = func(context.Context) (*explorationgraph.Resumption, error) {
		return &explorationgraph.Resumption{
			Approval: approval.Request{ID: "ap-1", Status: approval.StatusApproved, RuleCode: "H1", RuleName: "改数据", DecidedAt: &decidedAt,
				Call: suspended.Suspension.Call, Operations: ops},
			Checkpoint: suspended.Checkpoint,
		}, nil
	}
	resumed := llmtest.New().Reply(`{"verdict":"confirmed","confidence":0.9,"reasoning":"重放坐实"}`)
	tap := reasontest.New()
	v, err := NewRouterJudge(resumed.Router(t), zerolog.Nop()).WithNarrator(tap).
		WithCharter("章程").WithFunctionTools([]string{"repro_replay"}).
		WithToolWrapper(gateLike).Judge(context.Background(), in)
	require.NoError(t, err)
	assert.Equal(t, VerdictConfirmed, v.Verdict)
	assert.EqualValues(t, 1, replays.Load(), "被批准的重放执行一次")
	assert.Equal(t, `{"verdict":"confirmed","confidence":0.9,"reasoning":"重放坐实"}`, tap.Text(), "判定逐片交给讲述者，聚合成终稿")
	calls := resumed.Calls()
	require.Len(t, calls, 1)
	last := calls[0].Messages[len(calls[0].Messages)-1]
	assert.Contains(t, last.Content, "人批准了这一调用（H1「改数据」）", "人的决定作为被拦下的那次重放的结果交回")
	assert.Contains(t, last.Content, "assert_passed")
}

// suspendUntilApproved 包一层工具：会作用到外部的工具在人批准之前要求挂起（内容同审批的门给的）。
type suspendUntilApproved struct {
	registry.Tool
	approved *atomic.Bool
}

func (s *suspendUntilApproved) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	acting, ok := s.Tool.(registry.Acting)
	if !ok || s.approved.Load() {
		return s.Tool.Execute(ctx, args)
	}
	ops, err := acting.Operations(args)
	if err != nil {
		return registry.ToolResult{}, err
	}
	payload, err := json.Marshal(approval.Suspension{
		Rule: prerunRules[0], Reason: "比中 H1「改数据」", Call: approval.Call{Tool: s.Name(), Arguments: args}, Operations: ops,
	})
	if err != nil {
		return registry.ToolResult{}, err
	}
	return registry.ToolResult{Output: "等人决定", Suspend: payload}, nil
}

// mustClaimRepro 取假设节点上的复现配方。
func mustClaimRepro(t *testing.T, n *explorationgraph.Node) json.RawMessage {
	t.Helper()
	var c struct {
		Repro json.RawMessage `json:"repro"`
	}
	require.NoError(t, json.Unmarshal(n.Content, &c))
	return c.Repro
}
