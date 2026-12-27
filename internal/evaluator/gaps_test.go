package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// 判定输入的组装：假设陈述缺失时如实写「从配方与证据推断」，目标与节点编号随行；
// 结论叙述对「无理由」的判定只给结论一行，再次确认写明折叠去向。
func TestJudgeInputRendering(t *testing.T) {
	j := &RouterJudge{}
	obj := j.buildObjective(JudgeInput{Goal: "摸清目标站", NodeID: "h-1"})
	assert.Contains(t, obj, "## 任务目标")
	assert.Contains(t, obj, "节点：h-1")
	assert.Contains(t, obj, "（陈述缺失，从配方与证据推断）", "没有陈述时给出推断指引")

	obj = j.buildObjective(JudgeInput{Hypothesis: "后台可匿名访问", Confirmed: []ConfirmedResult{{NodeID: "r-1", Statement: "既有结果"}}})
	assert.Contains(t, obj, "后台可匿名访问")
	assert.Contains(t, obj, "[R1] 既有结果", "已坐实结果以短号进判定输入")

	narrative := verdictNarrative(Verdict{Verdict: "refuted", Confidence: 0.8})
	assert.Contains(t, narrative, "评估结论：证伪（置信度 80%）")
	assert.NotContains(t, narrative, "理由：", "没有理由的判定只有一行结论")
	assert.Contains(t, verdictNarrative(Verdict{Verdict: "confirmed", Confidence: 0.5, Reasoning: "因为", DuplicateOf: "r-1"}), "再次确认")
}

// 系统提示词的护栏：审批规则读不出来时不带着「不知道规则」的背景取证；资源目录按白名单
// 列技能索引与 CLI 目录。
func TestJudgeSystemPrompt_GuardsAndResources(t *testing.T) {
	j := &RouterJudge{charter: "判定章程", logger: zerolog.Nop()}
	j.WithApprovalRules(approval.RuleSource(func(context.Context) ([]approval.Rule, error) {
		return nil, errors.New("规则库不可用")
	}))
	_, err := j.systemPrompt(t.Context())
	require.ErrorIs(t, err, ErrContextUnavailable)
	assert.Contains(t, err.Error(), "读取审批规则")

	cliManifest := &manifest.ToolManifest{Tools: []manifest.Tool{{Name: "nmap", Description: "端口扫描"}}}
	j2 := &RouterJudge{
		charter: "判定章程", logger: zerolog.Nop(),
		skills:        []*skill.Card{{Key: "s-1", Name: "技巧一", Description: "怎么绕"}},
		functionTools: []string{"skill_read"},
		cliManifest:   cliManifest,
	}
	res := j2.resources()
	assert.Contains(t, res, "技巧一", "白名单里有 skill_read 才列技能索引")
	assert.Contains(t, res, "nmap", "CLI 目录随系统提示词给出")
	empty := (&RouterJudge{}).resources()
	assert.Empty(t, empty, "没有技能与 CLI 目录时资源目录为空")
}

// 判定的入口护栏：模型路由取不到 provider 时如实报错。
func TestJudge_ProviderUnavailableIsAnError(t *testing.T) {
	j := NewRouterJudge(llm.NewRouterWithOpts(emptyJudgeRouterStore{}, llm.RetryOptions{}), zerolog.Nop())
	_, err := j.Judge(t.Context(), JudgeInput{NodeID: "h-1"})
	require.Error(t, err)
}

// emptyJudgeRouterStore 是没配任何模型池的路由存储：For 返回配置错误。
type emptyJudgeRouterStore struct{}

func (emptyJudgeRouterStore) Pools(context.Context) (map[llm.CallRole][]llm.PoolMember, error) {
	return map[llm.CallRole][]llm.PoolMember{}, nil
}

func (emptyJudgeRouterStore) GetProviderSpec(context.Context, string) (llm.ProviderSpec, error) {
	return llm.ProviderSpec{}, errors.New("不该被问到：池是空的")
}

// 重放工具的出口：重放失败把原因交给模型；没有证据时给空对象；操作清单原样交出。
func TestReproReplayTool_Outlets(t *testing.T) {
	boom := errors.New("复现通道不可用")
	tool := newReproReplayTool(func(context.Context) (Result, error) { return Result{}, boom }, []registry.Operation{})
	res, err := tool.Execute(t.Context(), nil)
	require.NoError(t, err)
	assert.Contains(t, res.Error, "复现通道不可用", "重放失败的原因交给模型")

	tool = newReproReplayTool(func(context.Context) (Result, error) { return Result{}, nil }, nil)
	res, err = tool.Execute(t.Context(), nil)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Output)
	ops, err := tool.Operations(nil)
	require.NoError(t, err)
	assert.Empty(t, ops, "操作清单原样交出（空就是空）")
}

// 判定挂起的错误把拦下它的规则与名字说清楚；假设陈述缺内容时验证键退化为纯配方哈希。
func TestSuspendedErrorAndClaimStatement(t *testing.T) {
	err := &SuspendedError{Suspension: approval.Suspension{Rule: approval.Rule{Code: "H1", Name: "不得删库"}}}
	assert.Contains(t, err.Error(), "H1")
	assert.Contains(t, err.Error(), "不得删库")

	assert.Empty(t, claimStatement(Claim{Content: json.RawMessage(`不是 JSON`)}), "陈述解析失败退化为空串")
	assert.Equal(t, "后台可匿名访问", claimStatement(Claim{Content: json.RawMessage(`{"statement":"后台可匿名访问"}`)}))
}

// 落定与转人的入口在「假设已不在本轮验证名下」时安静退出：假设还是待验证（没有本轮的
// 认领），另一轮的落定与转人都不越权。
func TestSettleAndSuspend_ExitQuietlyWhenNotClaimed(t *testing.T) {
	s := explorationgraph.NewMemoryStore()
	ctx := t.Context()
	pending := explorationgraph.VerificationPending
	_, err := s.CreateNode(ctx, explorationgraph.Node{ID: "h-1", TaskID: "t", Kind: core.KindObservation,
		VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"主张"}`)})
	require.NoError(t, err)
	a := &Agent{graph: s, taskID: "t", agentRunID: "run-1", logger: zerolog.Nop()}

	require.NoError(t, a.settleNotApproved(ctx, "h-1", Claim{}, "人驳回过"),
		"假设不在本轮名下（ErrHypothesisSettled）时安静退出，不改状态")
	n, err := s.GetNode(ctx, "h-1")
	require.NoError(t, err)
	require.NotNil(t, n.VerificationStatus)
	assert.Equal(t, explorationgraph.VerificationPending, *n.VerificationStatus, "被拒的落定不改验证状态")

	full := approval.Draft{Suspension: approval.Suspension{
		Rule:       approval.Rule{Code: "H1", Name: "不得删库"},
		Reason:     "要先经人批准",
		Call:       approval.Call{Tool: "http_request", Arguments: json.RawMessage(`{}`)},
		Operations: []registry.Operation{{Tool: "http_request", Fields: map[string]string{"args": "{}"}}},
	}}
	require.NoError(t, a.suspend(ctx, "h-1", full), "转人同样安静退出")
}

// closeRound 给没有复现就落定的那一轮写终稿（归属假设节点）；没有讲述者时什么都不做。
func TestCloseRound(t *testing.T) {
	done := make(chan reasoning.Round, 1)
	a := &Agent{agentRunID: "run-1", narrator: closeRoundTap{done: done}}
	a.closeRound(t.Context(), "h-1", "没有复现，假设落为无定论")
	round := <-done
	require.NotNil(t, round.Subject)
	assert.Equal(t, explorationgraph.KindHypothesis, round.Subject.Kind)
	assert.Equal(t, "h-1", round.Subject.ID)

	(&Agent{agentRunID: "run-1"}).closeRound(t.Context(), "h-1", "无讲述者")
}

// closeRoundTap 是只收终稿的讲述者替身。
type closeRoundTap struct{ done chan reasoning.Round }

func (n closeRoundTap) TextDelta(context.Context, string)         {}
func (n closeRoundTap) ThinkingDelta(context.Context, string)     {}
func (n closeRoundTap) Step(context.Context, runtime.Step)        {}
func (n closeRoundTap) Done(_ context.Context, r reasoning.Round) { n.done <- r }
