package executor

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// stuckExecutor 卡住不再有任何进展，直到 ctx 被取消。
type stuckExecutor struct{}

func (stuckExecutor) Execute(ctx context.Context, _ explorationgraph.Node) (Outcome, error) {
	<-ctx.Done()
	return OutcomeDone, ctx.Err()
}

// newWatchdogAgent 造一个带看门狗的执行者：停摆窗口按出厂的单步上限推导（单步 LLM 300 秒、
// 工具 1800 秒），巡检周期按出厂的 30 秒。
// busCtx 是事件总线的生命周期：气泡里的调用方传入气泡内派生的 ctx 并在退出前停掉总线。
func newWatchdogAgent(t *testing.T, exec ActionExecutor, activity *ActivityTracker, busCtx context.Context) (*Agent, *explorationgraph.Store) {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	open := explorationgraph.StateOpen
	_, err := store.CreateNode(context.Background(), explorationgraph.Node{ //nolint:usetesting // 这个辅助会被假时钟气泡里的用例调用，气泡内不能派生 t.Context()
		ID: "a1", TaskID: "t1", Kind: core.KindAction, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"扫描"}`),
	})
	require.NoError(t, err)
	a := NewAgent(AgentConfig{
		TaskID: "t1", AgentRunID: "run-1", Graph: store, Executor: exec,
		EventBus: bus.New(busCtx), Logger: zerolog.Nop(),
		Activity: activity, StallTimeout: StallTimeout(300*time.Second, 1800*time.Second), StallCheckInterval: 30 * time.Second,
	})
	return a, store
}

// 动作长时间没有任何进展（无工具调用、无 LLM 步）即判停摆：取消执行并记失败原因，
// 不占着并发槽等到 run 超时。假时钟里按出厂的窗口走：停摆窗口是「压缩链 + 单步 LLM + 工具
// 上限 + 30 秒」= 2285 秒，巡检每 30 秒一次，动作在窗口刚过后的那一拍（2310 秒）被取消。
func TestWatchdog_StalledActionFailsWithReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		activity := NewActivityTracker()
		busCtx, stopBus := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内
		defer stopBus()
		a, store := newWatchdogAgent(t, stuckExecutor{}, activity, busCtx)
		ctx, cancel := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		defer cancel()
		go a.watchStalls(ctx)

		start := time.Now()
		action := claimed(t, a, store, "a1")
		done := make(chan error, 1)
		go func() { done <- a.executeAction(ctx, action) }()
		err := <-done
		require.Error(t, err, "停摆是执行失败")

		stall, check := a.stallTimeout, a.stallCheckInterval
		assert.Equal(t, 2285*time.Second, stall, "停摆窗口按一步推理的最长合法耗时推导")
		assert.GreaterOrEqual(t, time.Since(start), stall, "停摆窗口没到不取消")
		assert.LessOrEqual(t, time.Since(start), stall+check, "窗口一过，下一拍巡检就取消")

		n := mustNode(t, store, "a1")
		assert.Equal(t, explorationgraph.StateFailed, *n.State)
		require.NotNil(t, n.StateReason)
		assert.Contains(t, *n.StateReason, "停摆", "原因应说明停摆：%s", *n.StateReason)
	})
}

// 有进展就不取消：窗口快到时来一次进展，巡检照常经过也不取消。
func TestWatchdog_ProgressPostponesTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		activity := NewActivityTracker()
		busCtx, stopBus := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内
		defer stopBus()
		a, store := newWatchdogAgent(t, stuckExecutor{}, activity, busCtx)
		ctx, cancel := context.WithCancel(context.Background()) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		defer cancel()
		go a.watchStalls(ctx)

		action := claimed(t, a, store, "a1")
		done := make(chan error, 1)
		go func() { done <- a.executeAction(ctx, action) }()
		synctest.Sleep(a.stallTimeout - time.Minute) // 离窗口只差一分钟
		activity.Touch("a1")                         // 一次工具调用结束
		synctest.Sleep(2 * time.Minute)              // 窗口按原时刻算已经过了
		select {
		case err := <-done:
			t.Fatalf("刚有过进展的动作不该被取消：%v", err)
		default:
		}

		// 把它停掉：中断不是失败——动作交还待执行，不记失败
		cancel()
		require.NoError(t, <-done)
		assert.Equal(t, explorationgraph.StateOpen, *mustNode(t, store, "a1").State)
	})
}

// 持续有进展的长动作不会被误杀：判据是距最近一次进展的时长，不是动作已运行多久。
// 由测试直接驱动判定（不起看门狗循环、不靠真实计时），结果与机器负载无关。
// 这里的 inFlight 是白盒：直接改 started 来摆出「已运行很久」。
func TestWatchdog_ActiveActionIsNotKilled(t *testing.T) {
	activity := NewActivityTracker()
	exec := newGatedExecutor("a1")
	a, store := newWatchdogAgent(t, exec, activity, t.Context())

	action := claimed(t, a, store, "a1")
	done := make(chan error, 1)
	go func() { done <- a.executeAction(t.Context(), action) }()
	exec.waitStarted(t, "a1")

	// 动作已运行了 10 个停摆阈值之久，但刚有过进展。
	a.inFlightMu.Lock()
	f := a.inFlight["a1"]
	f.started = time.Now().Add(-10 * a.stallTimeout)
	a.inFlight["a1"] = f
	a.inFlightMu.Unlock()
	activity.Touch("a1")
	a.cancelStalled(time.Now())

	close(exec.gates["a1"])
	require.NoError(t, <-done)
	assert.Equal(t, explorationgraph.StateCompleted, *mustNode(t, store, "a1").State)
}
