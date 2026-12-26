package planner

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/runtime"
)

// 规划失败的处置：输入超过单条消息的上限是确定性的，立刻终止本轮运行；其余失败进入冷却，
// 冷却随连续失败的次数增长，成功一次清零。
func TestPlanFailure_InputTooLongIsFatal(t *testing.T) {
	a := &Agent{logger: zerolog.Nop()}
	err := fmt.Errorf("plan: ReAct 规划失败: LLM 调用失败: message modifier chain failed: %w", runtime.ErrMessageTooLong)

	got := a.planFailure(err, "定期规划")

	require.ErrorIs(t, got, runtime.ErrMessageTooLong, "原样交还，由认知循环终结本轮运行")
	assert.False(t, a.coolingDown(), "致命失败不进入冷却")
}

// 冷却的时刻是精确的：第一次失败冷却 5 秒，连续 6 次之后封顶 2 分钟。
func TestPlanFailure_OtherFailuresCoolDownWithBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &Agent{logger: zerolog.Nop()}
		now := time.Now()

		require.NoError(t, a.planFailure(errors.New("图库连接中断"), "定期规划"))
		assert.True(t, a.coolingDown())
		assert.Equal(t, now.Add(5*time.Second), a.planRetryAt)

		for i := 0; i < 6; i++ {
			require.NoError(t, a.planFailure(errors.New("图库连接中断"), "定期规划"))
		}
		assert.Equal(t, now.Add(2*time.Minute), a.planRetryAt, "冷却封顶 2 分钟")

		require.NoError(t, a.planFailure(nil, "定期规划"))
		assert.False(t, a.coolingDown(), "成功一次即清零")
		assert.Zero(t, a.planFailures)
	})
}

func TestPlanBackoff(t *testing.T) {
	for failures, want := range map[int]time.Duration{0: 5 * time.Second, 1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 4: 40 * time.Second, 5: 80 * time.Second, 6: 2 * time.Minute, 50: 2 * time.Minute} {
		assert.Equal(t, want, planBackoff(0, failures), "连续失败 %d 次", failures)
	}
	assert.Equal(t, time.Millisecond, planBackoff(time.Millisecond, 1))
	assert.Equal(t, 24*time.Millisecond, planBackoff(time.Millisecond, 9), "封顶随起点缩放")
}

// 非瞬时的失败连续到上限：带着最后一次的原因终止本轮运行，不再只带着冷却撞下去。
func TestPlanFailure_PersistentHardFailuresEndTheRun(t *testing.T) {
	a := &Agent{logger: zerolog.Nop()}
	for i := 1; i < persistentPlanFailures; i++ {
		require.NoError(t, a.planFailure(errors.New("图库连接中断"), "定期规划"), "第 %d 次不应终止", i)
	}
	err := a.planFailure(errors.New("图库连接中断"), "定期规划")
	require.Error(t, err)
	require.ErrorContains(t, err, "图库连接中断")
	assert.Contains(t, err.Error(), fmt.Sprintf("规划连续 %d 次失败", persistentPlanFailures))
}

// 模型服务的瞬时故障（额度窗口、网络、超时）不计上限，还会把连续非瞬时的计数清零；被停掉的
// 那一轮不是规划的失败。
func TestPlanFailure_TransientAndCanceledFailuresDoNotCount(t *testing.T) {
	a := &Agent{logger: zerolog.Nop()}
	for i := 1; i < persistentPlanFailures; i++ {
		require.NoError(t, a.planFailure(errors.New("图库连接中断"), "定期规划"), "第 %d 次不应终止", i)
	}
	transient := fmt.Errorf("plan: 重试 3 次后仍失败: %w", context.DeadlineExceeded)
	for i := 0; i < 3*persistentPlanFailures; i++ {
		require.NoError(t, a.planFailure(transient, "定期规划"), "瞬时故障再多次也不终止")
	}
	require.NoError(t, a.planFailure(errors.New("图库连接中断"), "定期规划"), "瞬时故障之后计数已清零")
	require.NoError(t, a.planFailure(fmt.Errorf("ReAct 规划失败: %w", context.Canceled), "定期规划"), "被取消的一轮不算失败")
	for i := 2; i < persistentPlanFailures; i++ {
		require.NoError(t, a.planFailure(errors.New("图库连接中断"), "定期规划"))
	}
	assert.Error(t, a.planFailure(errors.New("图库连接中断"), "定期规划"))
}

// ─── 事件循环：按出厂的冷却节奏走（假时钟，不等真实时间） ─────────────────────────

// countingPlanner 每次规划都返回同一个错误，并数自己被调用了几次。计数是原子的：事件循环跑在
// 另一个协程里时，测试要在它停稳之后读。
type countingPlanner struct {
	calls atomic.Int32
	err   error
}

func (p *countingPlanner) Plan(context.Context, *explorationgraph.Store, string, PlanRequest) (PlanOutcome, error) {
	p.calls.Add(1)
	return PlanOutcome{}, p.err
}

// runnableAgent 是一个只差事件循环的规划者：真实的内存总线与内存图，轮询间隔按出厂的 10 秒，
// 冷却起点按出厂的 5 秒。用例在假时钟里推进时间。
// busCtx 是事件总线的生命周期：气泡里的调用方传入气泡内派生的 ctx 并在退出前停掉总线，
// 不留一个堵在气泡里的后台协程。
func runnableAgent(t *testing.T, planner GraphPlanner, busCtx context.Context) *Agent {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	_, err := store.CreateNode(context.Background(), revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0)) //nolint:usetesting // 这个辅助会被假时钟气泡里的用例调用，气泡内不能派生 t.Context()
	require.NoError(t, err)
	return &Agent{
		// 真实的事件总线：Run 要订阅它（测试替身的 SubscribeTask 返回空）
		taskID: revisionTask, graph: store, planner: planner, eventBus: bus.New(busCtx), logger: zerolog.Nop(),
		pollInterval: 10 * time.Second, stopCh: make(chan struct{}), replanCh: make(chan struct{}, 1),
	}
}

// 事件循环层面：规划一直非瞬时地失败，Run 在冷却走完之后带着原因退出，而不是被运行恢复器
// 当成僵尸收场。冷却按出厂节奏 5 秒起每次翻倍、封顶 2 分钟，规划只发生在每 10 秒一次的轮询点上：
// 第 n 次失败发生在 0、10、20、40、80、160、280、400、520、640 秒——第 10 次撞上上限，Run 带着
// 原因退出，全程 10 分 40 秒（手册写的「约 11 分钟」）。
func TestRun_PersistentHardFailureEndsTheRunWithTheCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &countingPlanner{err: errors.New("图库连接中断")}
		busCtx, stopBus := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内
		defer stopBus()
		a := runnableAgent(t, planner, busCtx)
		start := time.Now()

		err := a.Run(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外

		require.Error(t, err)
		require.ErrorContains(t, err, "图库连接中断")
		assert.Equal(t, 10*time.Minute+40*time.Second, time.Since(start), "按冷却节奏走完 10 次，不多撞也不早退")
		assert.EqualValues(t, persistentPlanFailures, planner.calls.Load())
	})
}

// 规划持续失败时不再每隔几秒撞一次：第一次失败之后进入冷却，轮询与事件都不再触发规划。
// 曾有一轮规划在两个半小时里失败了 1342 次。
func TestRun_PersistentPlanningFailureCoolsDownInsteadOfHamming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &countingPlanner{err: errors.New("图库连接中断")}
		busCtx, stopBus := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内
		defer stopBus()
		a := runnableAgent(t, planner, busCtx)
		ctx, cancel := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		defer cancel()

		done := make(chan error, 1)
		go func() { done <- a.Run(ctx) }()
		synctest.Wait()
		require.EqualValues(t, 1, planner.calls.Load(), "初始规划一次")

		// 冷却的 5 秒里：10 秒一次的轮询还没到，到点也不规划；图上的事件到来同样跳过。
		synctest.Sleep(4 * time.Second)
		a.eventBus.PublishVerificationPassed(revisionTask, "n1")
		synctest.Wait()
		assert.EqualValues(t, 1, planner.calls.Load(), "冷却期里事件不触发规划")

		// 第 10 秒是冷却到期后的第一次轮询：规划一次，再次进入冷却。
		synctest.Sleep(6 * time.Second)
		synctest.Wait()
		assert.EqualValues(t, 2, planner.calls.Load(), "冷却一过，兜底轮询接上")

		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

// 输入超长：Run 以那个错误退出，而不是带着一个永远排不出动作的规划者继续空转。
func TestRun_InputTooLongEndsTheRun(t *testing.T) {
	planner := &countingPlanner{err: fmt.Errorf("message 1 exceeds max length: 103778 > 100000: %w", runtime.ErrMessageTooLong)}
	busCtx, stopBus := context.WithCancel(t.Context())
	defer stopBus()
	a := runnableAgent(t, planner, busCtx)

	err := a.Run(t.Context())

	require.ErrorIs(t, err, runtime.ErrMessageTooLong)
	assert.EqualValues(t, 1, planner.calls.Load())
}
