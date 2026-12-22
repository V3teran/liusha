package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
)

// attemptsAgent 建一个带内存图的评估者，图上放一条待验证的假设，返回它的编号。
func attemptsAgent(t *testing.T) (*Agent, *explorationgraph.Store, string) {
	t.Helper()
	graph := explorationgraph.NewMemoryStore()
	a := NewAgent(AgentConfig{
		AgentRunID: "run-1", TaskID: "t1", EventBus: bus.New(context.Background()), Graph: graph,
		Logger: zerolog.New(io.Discard),
	})
	pending := explorationgraph.VerificationPending
	const id = "obs-a"
	_, err := graph.CreateNode(context.Background(), explorationgraph.Node{
		ID: id, TaskID: "t1", Kind: core.KindObservation, Content: json.RawMessage(`{"statement":"S"}`), VerificationStatus: &pending,
	})
	require.NoError(t, err)
	return a, graph, id
}

// claimAndFail 按生产路径走一遍：认领，再记一次失败。
func claimAndFail(t *testing.T, a *Agent, graph *explorationgraph.Store, id string, cause error) {
	t.Helper()
	ok, err := graph.ClaimHypothesis(context.Background(), "t1", id, "run-1")
	require.NoError(t, err)
	require.True(t, ok, "假设应已交还待验证，才轮得到下一次认领")
	a.recordVerifyFailure(context.Background(), id, Claim{TaskID: "t1", NodeID: id}, cause)
}

// 不计入上限的失败只交还、不动已累计的次数。此前交还一律把次数写成 0：一条已经失败过两次的
// 假设，遇到一次模型服务限流、一次任务暂停就从头再数，上限对它数不满。
func TestRecordVerifyFailure_UncountedFailuresKeepAttempts(t *testing.T) {
	a, graph, id := attemptsAgent(t)
	counted := errors.New("promote: verifier: 复现执行失败: 目标返回了登录页")
	claimAndFail(t, a, graph, id, counted)
	claimAndFail(t, a, graph, id, counted)
	require.Equal(t, maxVerifyAttempts-1, attemptsOf(t, graph, id))

	for name, cause := range map[string]error{
		"模型服务限流":        fmt.Errorf("promote: %w: verifier: LLM 判定失败: %w", ErrJudgeUnavailable, &llm.HTTPError{Code: 429}),
		"验证被取消":         fmt.Errorf("promote: %w: verifier: LLM 判定失败: %w", ErrJudgeUnavailable, context.Canceled),
		"复现通道暂不可用":      fmt.Errorf("verifier: 复现执行失败: %w", ErrReplayUnavailable),
		"读不到约束与审批规则":    fmt.Errorf("%w: 规则读失败", ErrContextUnavailable),
		"重放被取消（不是目标故障）": fmt.Errorf("http 复现: 重发失败: %w", fmt.Errorf("%w: %w", ErrTargetUnreachable, context.Canceled)),
	} {
		claimAndFail(t, a, graph, id, cause)
		assert.Equal(t, maxVerifyAttempts-1, attemptsOf(t, graph, id), "%s：已累计的次数不动", name)
	}

	// 数满才出圈：之前那几次不计入的失败没有替它出圈，也没有替它清零
	claimAndFail(t, a, graph, id, counted)
	node, err := graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationRefuted), "第三次计入的失败出圈")
	vers, err := graph.ListVerificationsByTask(context.Background(), "t1", 10)
	require.NoError(t, err)
	require.Len(t, vers, 1)
	assert.Contains(t, string(vers[0].Evidence), fmt.Sprintf(`"verify_attempts":%d`, maxVerifyAttempts), "出圈审计记的是数满的那一次")
}

// 任务停止、暂停时判定那一环被取消，与重放被取消同样不计入：重复多少次都不出圈。此前只有
// 「目标不可达 + 取消」被识别为取消，判定被取消按评估者不可用记账，三次暂停就把假设落成无定论。
func TestRecordVerifyFailure_CanceledJudgeNeverExhausts(t *testing.T) {
	a, graph, id := attemptsAgent(t)
	cause := fmt.Errorf("promote: %w: verifier: LLM 判定失败: %w", ErrJudgeUnavailable, context.Canceled)
	for i := 0; i < maxVerifyAttempts+2; i++ {
		claimAndFail(t, a, graph, id, cause)
	}
	node, err := graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationPending))
	assert.Equal(t, 0, node.VerifyAttempts)
}

// 取消未必以取消错误的形式出现：流被掐断之后，判定那一环报的可能是输出解析失败。验证所在的上下文
// 已经结束就是被取消，不看错误长什么样。
func TestRecordVerifyFailure_CanceledContextNotCountedEvenIfErrorHidesIt(t *testing.T) {
	a, graph, id := attemptsAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok, err := graph.ClaimHypothesis(context.Background(), "t1", id, "run-1")
	require.NoError(t, err)
	require.True(t, ok)

	a.recordVerifyFailure(ctx, id, Claim{TaskID: "t1", NodeID: id},
		fmt.Errorf("promote: %w: verifier: LLM 判定失败: judge: 解析判定失败: unexpected end of JSON input", ErrJudgeUnavailable))

	node, err := graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationPending))
	assert.Equal(t, 0, node.VerifyAttempts)
}

func attemptsOf(t *testing.T, graph *explorationgraph.Store, id string) int {
	t.Helper()
	node, err := graph.GetNode(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, node.VerificationStatus)
	return node.VerifyAttempts
}

// unreadableGraph 是一张读不了节点的图：其余操作照常落在真的内存图上，只有读节点失败。
type unreadableGraph struct {
	*explorationgraph.Store
}

func (g *unreadableGraph) GetNode(context.Context, string) (*explorationgraph.Node, error) {
	return nil, errors.New("库连接断了")
}

// 读不到节点上已有的次数：这次失败不入账，假设照常交还。按 0 起算会把已累计的次数冲掉（此前
// 如此），按耗尽处理会把没数满的假设出圈——都不如少记一次。
func TestRecordVerifyFailure_UnreadableNodeReleasesWithoutCounting(t *testing.T) {
	a, store, id := attemptsAgent(t)
	counted := errors.New("promote: verifier: 复现执行失败: 目标返回了登录页")
	claimAndFail(t, a, store, id, counted)
	claimAndFail(t, a, store, id, counted)
	require.Equal(t, maxVerifyAttempts-1, attemptsOf(t, store, id), "离出圈还差一次")

	a.graph = &unreadableGraph{store}
	claimAndFail(t, a, store, id, counted)

	node, err := store.GetNode(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationPending), "读不到次数不等于出圈，假设交还待验证")
	assert.Equal(t, maxVerifyAttempts-1, node.VerifyAttempts, "已累计的次数原样留着")

	// 确定性配方缺陷不依赖已有的次数：读不到也照常出圈
	ok, err := store.ClaimHypothesis(context.Background(), "t1", id, "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	a.recordVerifyFailure(context.Background(), id, Claim{TaskID: "t1", NodeID: id},
		fmt.Errorf("%w: 解析配方信封失败", ErrInvalidRecipe))
	node, err = store.GetNode(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationRefuted), "配方缺陷立即出圈")
}

// unsettledGraph 是一张落不了结论的图：其余操作照常落在真的内存图上，只有落定失败。
type unsettledGraph struct {
	*explorationgraph.Store
}

func (g *unsettledGraph) SettleHypothesis(context.Context, explorationgraph.HypothesisSettlement) error {
	return errors.New("库连接断了")
}

// 出圈结论没落定（库故障，或验证所在的上下文已取消）：假设交还待验证。留在验证中就没有人再领
// 它——认领只取待验证——任务等它落定，等到的是运行超时。
func TestExhaustHypothesis_SettleFailureReleasesHypothesis(t *testing.T) {
	a, store, id := attemptsAgent(t)
	counted := errors.New("promote: verifier: 复现执行失败: 目标返回了登录页")
	claimAndFail(t, a, store, id, counted)
	claimAndFail(t, a, store, id, counted)

	a.graph = &unsettledGraph{store}
	claimAndFail(t, a, store, id, counted)

	node, err := store.GetNode(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationPending), "没落定就交还，下轮轮询重新派发")
	assert.Equal(t, maxVerifyAttempts-1, node.VerifyAttempts, "次数不动：下一次失败会再走到出圈")
	vers, err := store.ListVerificationsByTask(context.Background(), "t1", 10)
	require.NoError(t, err)
	assert.Empty(t, vers)
}

// flakyReleaseGraph 是一张交还偶尔写不进去的图：前 failures 次交还失败，之后的照常落在真的内存图上。
type flakyReleaseGraph struct {
	*explorationgraph.Store
	failures int
}

func (g *flakyReleaseGraph) ReleaseHypothesis(ctx context.Context, taskID, nodeID, runID string) (bool, error) {
	if g.failures > 0 {
		g.failures--
		return false, errors.New("库连接断了")
	}
	return g.Store.ReleaseHypothesis(ctx, taskID, nodeID, runID)
}

// 交还写图失败（库故障）的假设停在验证中：认领只取待验证，没有人会再验它，任务却等它落定——此前
// 要等到运行超时。每轮轮询先把「本 run 认领、却没人在验的」交还，库恢复之后下一轮就好：这里
// 它被重新认领，因配方残缺按配方缺陷出了圈，不再卡着。
func TestAgent_HypothesisStuckVerifyingAfterFailedReleaseIsHealedOnNextPoll(t *testing.T) {
	ctx := context.Background()
	store := explorationgraph.NewMemoryStore()
	graph := &flakyReleaseGraph{Store: store, failures: 1}
	a := NewAgent(AgentConfig{
		AgentRunID: "run-1", TaskID: "t1", EventBus: bus.New(ctx), Graph: graph,
		Logger: zerolog.New(io.Discard),
	})
	pending := explorationgraph.VerificationPending
	_, err := store.CreateNode(ctx, explorationgraph.Node{
		ID: "obs-stuck", TaskID: "t1", Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content: json.RawMessage(`{"statement":"S"}`), VerificationStatus: &pending,
	})
	require.NoError(t, err)
	ok, err := store.ClaimHypothesis(ctx, "t1", "obs-stuck", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	a.hold("obs-stuck")

	// 验证被取消，交还那一次写图失败
	a.recordVerifyFailure(ctx, "obs-stuck", Claim{TaskID: "t1", NodeID: "obs-stuck"}, context.Canceled)
	node, err := store.GetNode(ctx, "obs-stuck")
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationVerifying), "交还没写成，假设还停在验证中")
	assert.False(t, a.isVerifying("obs-stuck"), "进程内已经不在途")

	// 下一轮轮询：先交还它，再照常认领；配方残缺（没有 repro），按配方缺陷出圈
	sem := make(chan struct{}, 2)
	require.NoError(t, a.pollAndVerify(ctx, sem))
	a.inFlight.Wait()

	node, err = store.GetNode(ctx, "obs-stuck")
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationRefuted), "不再卡在验证中")
	assert.Equal(t, explorationgraph.RefuteInvalidRecipe, node.RefuteReason())
}

// 在途的假设不算「没人在验的」：交还的写图还在途时它仍在进程内的在途集合里，自愈不会抢着
// 不计次数地交还它（那会把这次要记的失败次数冲掉）。
func TestAgent_OrphanScanLeavesInFlightHypothesesAlone(t *testing.T) {
	ctx := context.Background()
	a, store, id := attemptsAgent(t)
	counted := errors.New("promote: verifier: 复现执行失败: 目标返回了登录页")
	claimAndFail(t, a, store, id, counted)
	require.Equal(t, 1, attemptsOf(t, store, id))

	// 一条正在途的假设（认领了、还没开始验）：自愈扫到它也不动
	const busy = "obs-busy"
	pending := explorationgraph.VerificationPending
	_, err := store.CreateNode(ctx, explorationgraph.Node{
		ID: busy, TaskID: "t1", Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content: json.RawMessage(`{"statement":"S"}`), VerificationStatus: &pending,
	})
	require.NoError(t, err)
	ok, err := store.ClaimHypothesis(ctx, "t1", busy, "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, a.hold(busy))

	a.releaseOrphans(ctx)

	node, err := store.GetNode(ctx, busy)
	require.NoError(t, err)
	assert.True(t, node.HasVerificationStatus(explorationgraph.VerificationVerifying), "在途的假设不被自愈交还")
	assert.True(t, a.isVerifying(busy))
}
