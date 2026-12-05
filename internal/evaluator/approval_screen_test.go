package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

var screenRules = []approval.Rule{{ID: "r1", Code: "H1", Name: "提交表单", Condition: "向目标提交表单之前", Enabled: true}}

// 核对的回复：规则编号为空即不需要人批准；引用成立的建审批；回复取不出或引用不成立的，按
// 评估环节没跑通处理——核对不了就不复现。
func TestScreenVerdict(t *testing.T) {
	draft, err := screenVerdict(`{"rule":"","reason":""}`, screenRules)
	require.NoError(t, err)
	assert.Nil(t, draft)

	draft, err = screenVerdict("核对结论：\n```json\n{\"rule\":\"H1\",\"reason\":\"第 2 步提交登录表单\"}\n```", screenRules)
	require.NoError(t, err)
	require.NotNil(t, draft)
	assert.Equal(t, "H1", draft.Rule.Code)
	assert.Equal(t, "第 2 步提交登录表单", draft.Reason)

	for name, reply := range map[string]string{
		"取不出 JSON": "不需要",
		"规则不存在":    `{"rule":"H9","reason":"r"}`,
		"没写理由":     `{"rule":"H1","reason":" "}`,
	} {
		_, err := screenVerdict(reply, screenRules)
		assert.ErrorIs(t, err, ErrJudgeUnavailable, name)
	}
}

// 没有适用的规则时不核对（也就不调用模型）；读不到规则时这一轮不开始。经人批准的假设不核对，
// 由评估者在调用之前跳过（见 TestAgent_HoldsGatedClaimBeforeReplay）。
func TestRouterJudge_ScreenRecipeSkips(t *testing.T) {
	ctx := context.Background()
	judge := NewRouterJudge(nil, zerolog.Nop()) // 走到调用模型这一步会因路由为空而失败

	draft, err := judge.ScreenRecipe(ctx, baseClaim())
	require.NoError(t, err)
	assert.Nil(t, draft, "没有规则来源")

	draft, err = judge.WithApprovalRules(func(context.Context) ([]approval.Rule, error) { return nil, nil }).ScreenRecipe(ctx, baseClaim())
	require.NoError(t, err)
	assert.Nil(t, draft, "没有适用的规则")

	_, err = judge.WithApprovalRules(func(context.Context) ([]approval.Rule, error) { return nil, errors.New("库故障") }).ScreenRecipe(ctx, baseClaim())
	assert.ErrorIs(t, err, ErrContextUnavailable)
}

type fixedScreen struct {
	draft *approval.Draft
	err   error
}

func (s fixedScreen) ScreenRecipe(context.Context, Claim) (*approval.Draft, error) {
	return s.draft, s.err
}

type countingReplayer struct{ calls atomic.Int32 }

func (r *countingReplayer) Replay(context.Context, json.RawMessage) (Result, error) {
	r.calls.Add(1)
	return Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}, nil
}

// 核对出配方含规则所指的操作：假设转为待批准、建审批（申请方是评估者）并通知人，不复现；核对
// 失败也不复现。
func TestAgent_HoldsGatedClaimBeforeReplay(t *testing.T) {
	ctx := context.Background()
	g := explorationgraph.NewMemoryStore()
	claim := baseClaim()
	_, err := g.CreateNode(ctx, explorationgraph.Node{ID: claim.NodeID, TaskID: claim.TaskID, Kind: core.KindObservation,
		Content: appendJSONField(t, string(claim.Content), "repro", claim.Repro), VerificationStatus: pendingStatus()})
	require.NoError(t, err)

	replayer := &countingReplayer{}
	gate := gateWith(&fakeGraphStore{}, replayer, &fakeClaimSink{}).WithJudge(stubJudge{verdict: VerdictConfirmed})
	var notified []approval.Request
	a := NewAgent(AgentConfig{TaskID: claim.TaskID, Gate: gate, EventBus: bus.New(ctx), Graph: g, Logger: zerolog.New(io.Discard),
		Screen:     fixedScreen{draft: &approval.Draft{Rule: screenRules[0], Reason: "第 2 步提交登录表单"}},
		OnApproval: func(_ context.Context, r approval.Request) { notified = append(notified, r) },
	})

	require.NoError(t, a.verifyObservation(ctx, claim.NodeID, claim))
	assert.Zero(t, replayer.calls.Load(), "人批准之前不复现")
	node, err := g.GetNode(ctx, claim.NodeID)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationAwaitingApproval))
	require.Len(t, notified, 1)
	assert.Equal(t, notified[0].ID, node.ApprovalID())
	assert.Equal(t, approval.SubjectClaim, notified[0].Subject)
	assert.Equal(t, approval.RequestedByEvaluator, notified[0].RequestedBy)

	// 人批准后带着审批 ID 回到待验证：claimFromHypothesis 认出它已批准，不再核对；复现时判定输入
	// 带上那次批准——依据的规则与人的附言，评估者据它守住批准的范围
	require.NoError(t, g.DecideApprovalInMemory(ctx, notified[0].ID, explorationgraph.ApprovalDecision{Approve: true, Note: "只复现一次"}))
	node, err = g.GetNode(ctx, claim.NodeID)
	require.NoError(t, err)
	back, err := a.claimFromHypothesis(*node)
	require.NoError(t, err)
	assert.Equal(t, notified[0].ID, back.ApprovalID)

	judge := &recordingJudge{verdict: Verdict{Verdict: VerdictConfirmed}}
	approvedRun := NewAgent(AgentConfig{TaskID: claim.TaskID, Gate: gateWith(&fakeGraphStore{}, replayer, &fakeClaimSink{}).WithJudge(judge),
		EventBus: bus.New(ctx), Graph: g, Logger: zerolog.New(io.Discard),
		Screen: fixedScreen{err: errors.New("已批准的不应再核对")}})
	require.NoError(t, approvedRun.verifyObservation(ctx, claim.NodeID, back))
	require.NotNil(t, judge.input.Approval)
	assert.Equal(t, "H1", judge.input.Approval.RuleCode)
	objective := NewRouterJudge(nil, zerolog.Nop()).buildObjective(judge.input)
	assert.Contains(t, objective, "## 人的批准\n依据审批规则 H1「提交表单」（向目标提交表单之前）")
	assert.Contains(t, objective, "附言：只复现一次")
	assert.NotContains(t, NewRouterJudge(nil, zerolog.Nop()).buildObjective(JudgeInput{}), "人的批准")
	replays := replayer.calls.Load()

	failing := NewAgent(AgentConfig{TaskID: claim.TaskID, Gate: gate, EventBus: bus.New(ctx), Graph: g, Logger: zerolog.New(io.Discard),
		Screen: fixedScreen{err: ErrJudgeUnavailable}})
	assert.ErrorIs(t, failing.verifyObservation(ctx, claim.NodeID, claim), ErrJudgeUnavailable)
	assert.Equal(t, replays, replayer.calls.Load(), "核对不了就不复现")
}
