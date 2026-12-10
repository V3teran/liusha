package cognition

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// CompletionDetector 是任务终止判定的唯一入口：人工中止（含暂停）> 收敛 > 动作预算。
// 动作预算与报告统计都从图上计数，不依赖事件总线。

const detTask = "t1"

func newDetector(t *testing.T, maxActions int) (*CompletionDetector, *explorationgraph.Store) {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	d := NewCompletionDetector(Config{
		TaskID:        detTask,
		Graph:         store,
		Logger:        zerolog.Nop(),
		MaxActions:    maxActions,
		CheckInterval: 10 * time.Millisecond,
	})
	return d, store
}

// seedAction 建一个动作；claimed 为真时模拟已被执行者认领（执行过）。
func seedAction(t *testing.T, store *explorationgraph.Store, id string, claimed bool) {
	t.Helper()
	ctx := context.Background()
	open := explorationgraph.StateOpen
	_, err := store.CreateNode(ctx, explorationgraph.Node{
		ID: id, TaskID: detTask, Kind: core.KindAction, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"x"}`),
	})
	require.NoError(t, err)
	if claimed {
		ok, err := store.ClaimAction(ctx, detTask, id, "run-1")
		require.NoError(t, err)
		require.True(t, ok)
	}
}

// 动作预算按「执行过的动作」计数（被认领过即算），未执行的 open 动作不占预算；达到预算后
// 不抢跑掐死在途动作与待验证假设，等它们全部落定后再以动作预算收尾。
func TestCompletionDetector_ActionBudgetCountsExecutedActions(t *testing.T) {
	d, store := newDetector(t, 2)
	ctx := context.Background()
	seedAction(t, store, "a1", true)
	seedAction(t, store, "a2", false)

	_, done := d.checkCompletion()
	assert.False(t, done, "执行过 1 个动作，未到预算 2")

	seedAction(t, store, "a3", true)
	_, done = d.checkCompletion()
	assert.False(t, done, "预算已达 2，但 a1/a3 仍在 running，不半途腰斩")

	// a1 完结并上报一条待验证假设，a3 也完结：在途动作归零，但假设仍在验证中
	ok, err := store.FinishAction(ctx, detTask, "a1", "run-1", explorationgraph.StateCompleted, "")
	require.NoError(t, err)
	require.True(t, ok)
	pending := explorationgraph.VerificationPending
	_, err = store.CreateNode(ctx, explorationgraph.Node{ID: "h1", TaskID: detTask, Kind: core.KindObservation,
		VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"待验主张"}`)})
	require.NoError(t, err)
	ok, err = store.FinishAction(ctx, detTask, "a3", "run-1", explorationgraph.StateCompleted, "")
	require.NoError(t, err)
	require.True(t, ok)

	_, done = d.checkCompletion()
	assert.False(t, done, "待验证假设尚未落定，不能带着悬空假设按预算完成")

	// 假设验证落定后，即便还有未认领的 open 动作（a2），也立刻按动作预算收尾
	require.NoError(t, store.UpdateNodeMetadata(ctx, "h1", explorationgraph.MustJSON(map[string]string{
		"verification_status": string(explorationgraph.VerificationConfirmed),
	})))
	res, done := d.checkCompletion()
	require.True(t, done, "预算用尽且在途动作与待验证假设全部落定，立即收尾")
	assert.Equal(t, StopReasonActionBudget, res.StopReason)
	assert.Equal(t, 2, res.Actions)
}

// 报告统计从图上读：执行过的动作、坐实结果、提出的假设。
func TestCompletionDetector_ReportStatsFromGraph(t *testing.T) {
	d, store := newDetector(t, 0)
	ctx := context.Background()
	seedAction(t, store, "a1", true)
	seedAction(t, store, "a2", false)
	pending := explorationgraph.VerificationPending
	_, err := store.CreateNode(ctx, explorationgraph.Node{ID: "h1", TaskID: detTask, Kind: core.KindObservation,
		VerificationStatus: &pending, Content: []byte(`{"statement":"h"}`)})
	require.NoError(t, err)
	_, err = store.CreateNode(ctx, explorationgraph.Node{ID: "f1", TaskID: detTask, Kind: core.KindObservation,
		Content: []byte(`{"statement":"fact"}`)})
	require.NoError(t, err)
	_, err = store.CreateNode(ctx, explorationgraph.Node{ID: "r1", TaskID: detTask, Kind: core.KindResult,
		Content: []byte(`{"statement":"r"}`)})
	require.NoError(t, err)

	got := d.makeResult(StopReasonConverged)
	assert.Equal(t, 1, got.Actions, "只计执行过的动作")
	assert.Equal(t, 1, got.Results)
}

func TestCompletionDetector_AbortWins(t *testing.T) {
	d, _ := newDetector(t, 0)

	d.Abort(StopReasonTerminated)
	res, done := d.checkCompletion()
	require.True(t, done, "外部叫停应立即判定完成")
	assert.Equal(t, StopReasonTerminated, res.StopReason)
}

// 暂停退出复用中止通道，且优先于动作预算：停止原因必须原样透传给 runner 分流。
func TestCompletionDetector_AbortCarriesPauseReason(t *testing.T) {
	d, store := newDetector(t, 1)
	seedAction(t, store, "a1", true)
	d.Abort(StopReasonPaused)

	res, done := d.checkCompletion()
	require.True(t, done)
	assert.Equal(t, StopReasonPaused, res.StopReason)
}

// 叫停与 ctx 取消同时到来（任务刚被暂停，run 超时或停机也到了）：叫停优先。报成「被打断」
// 的话 runner 按停机收尾，恢复监控会续跑一个已经暂停的任务。
func TestCompletionDetector_AbortBeatsCancellation(t *testing.T) {
	d, _ := newDetector(t, 0)
	d.Abort(StopReasonPaused)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res := d.Start(ctx)
	assert.Equal(t, StopReasonPaused, res.StopReason)
}

// agent 致命失败（如模型配置错误）必须终结检测循环并携带错误——否则任务永不收敛，
// 停在 active。
func TestCompletionDetector_FailStopsWithError(t *testing.T) {
	d, _ := newDetector(t, 0)
	cause := errors.New("planner agent: http 401")
	go d.Fail(cause)

	done := make(chan Result, 1)
	go func() { done <- d.Start(context.Background()) }()
	select {
	case res := <-done:
		if !errors.Is(res.Err, cause) {
			t.Fatalf("Result.Err 应携带致命错误，得 %v", res.Err)
		}
		if res.StopReason != StopReasonAgentFailed {
			t.Fatalf("StopReason 应为 %q，得 %q", StopReasonAgentFailed, res.StopReason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Fail 后检测循环未退出")
	}
}

// 收敛由规划者直接通知，检测器立即结束（不等定时兜底检查）。
func TestCompletionDetector_ConvergeStopsImmediately(t *testing.T) {
	d := NewCompletionDetector(Config{
		TaskID: detTask, Graph: explorationgraph.NewMemoryStore(), Logger: zerolog.Nop(), CheckInterval: time.Hour,
	})
	done := make(chan Result, 1)
	go func() { done <- d.Start(context.Background()) }()

	basis := explorationgraph.GoalBasis{ObjectiveID: "root", Version: 3}
	d.Converge("目标已有答案", basis)

	select {
	case r := <-done:
		assert.Equal(t, StopReasonConverged, r.StopReason)
		assert.Equal(t, basis, r.GoalBasis, "收敛带出它所依据的目标，任务落 completed 时以它为前置")
		assert.Equal(t, "目标已有答案", r.Note, "规划者的说明成为任务的结束说明")
	case <-time.After(2 * time.Second):
		t.Fatal("收敛后检测器未结束")
	}
}

// ctx 取消（run 被打断）时检测循环结束并如实报告。
func TestCompletionDetector_ContextCancelled(t *testing.T) {
	d, _ := newDetector(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() { done <- d.Start(ctx) }()
	cancel()
	select {
	case r := <-done:
		assert.Equal(t, StopReasonCancelled, r.StopReason)
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后检测器未结束")
	}
}

// 生命周期：agent 非取消性退出时上报 onFatal；正常停止（ctx 取消）不上报。
func TestAgentLifecycle_ReportsUnexpectedExit(t *testing.T) {
	var got []string
	var mu sync.Mutex
	report := func(name string, err error) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, name+":"+err.Error())
	}
	l := newAgentLifecycle(context.Background(), zerolog.Nop(), []agentSpec{
		{code: "planner", start: func(context.Context) error { return errors.New("http 401") }},
		{code: "executor", start: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
	}, report)
	l.Start()
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	l.Stop()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "planner:http 401" {
		t.Fatalf("应只上报 planner 的异常退出，得 %v", got)
	}
}

// Abort 与后台兜底检查并发时，检查一旦观察到「已中止」就必须同时拿到调用方传入的
// 原因，绝不能回落到兜底值——否则用户的中止原因被吞。紧循环轮询放大竞态窗口。
func TestCompletionDetector_AbortReasonNeverLostToConcurrentCheck(t *testing.T) {
	const reason = "user requested termination"
	for i := 0; i < 20000; i++ {
		d := NewCompletionDetector(Config{TaskID: "t", Logger: zerolog.Nop()})
		go d.Abort(reason)
		for {
			if res, done := d.checkCompletion(); done {
				if res.StopReason != reason {
					t.Fatalf("第 %d 轮：中止原因丢失，got %q want %q", i, res.StopReason, reason)
				}
				break
			}
		}
	}
}

// 中止（暂停、停止、被回收）同样立即结束检测，不等定时兜底检查：任务行监视登记了停止原因
// 之后才去停各 agent，停的过程里不能有别的结局（动作预算、收敛）抢先落定。
func TestCompletionDetector_AbortStopsImmediately(t *testing.T) {
	d := NewCompletionDetector(Config{
		TaskID: detTask, Graph: explorationgraph.NewMemoryStore(), Logger: zerolog.Nop(), CheckInterval: time.Hour,
	})
	done := make(chan Result, 1)
	go func() { done <- d.Start(context.Background()) }()

	d.Abort(StopReasonPaused)

	select {
	case r := <-done:
		assert.Equal(t, StopReasonPaused, r.StopReason)
	case <-time.After(2 * time.Second):
		t.Fatal("中止后检测器未结束")
	}
}
