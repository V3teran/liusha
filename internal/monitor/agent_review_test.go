package monitor

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 复核请求在被消费前合并为一个信号，各来源的理由逐条保留（相同理由只留一条），退路按先后排着。
func TestRequestReview_CoalescesSignalKeepsEveryReason(t *testing.T) {
	a := &Agent{reviewCh: make(chan struct{}, 1)}
	called := map[string]int{}
	otherwise := func(name string) func() { return func() { called[name]++ } }

	a.RequestReview("任务目标已调整")
	a.RequestReview("任务目标已调整")
	a.RequestReviewOr("群主请它复核", otherwise("第一次"))
	a.RequestReviewOr("群主请它复核", otherwise("第二次")) // 同一句话再问一遍是另一条消息：退路各走各的

	select {
	case <-a.reviewCh:
	default:
		t.Fatal("请求后应有一个待处理的复核信号")
	}
	select {
	case <-a.reviewCh:
		t.Fatal("多次请求应合并为一个信号")
	default:
	}
	pending := a.takeReviewRequests()
	assert.Equal(t, []string{"任务目标已调整", "群主请它复核"}, pending.reasons)
	assert.Len(t, pending.otherwise, 2, "没有退路的请求不占位，两个请求各带一条")
	assert.Empty(t, a.takeReviewRequests().reasons)

	a.handOff(pending)
	assert.Equal(t, map[string]int{"第一次": 1, "第二次": 1}, called)
}

// 复核的理由进评估目标：监察者知道为什么提前评估、要看什么。
func TestEvaluationObjective_IncludesReviewReasons(t *testing.T) {
	a := &Agent{taskID: "t1"}
	assert.NotContains(t, a.buildEvaluationObjective(nil), "本轮是复核")
	objective := a.buildEvaluationObjective([]string{"任务目标已被用户调整"})
	assert.Contains(t, objective, "本轮是复核")
	assert.Contains(t, objective, "任务目标已被用户调整")
}

// runningMonitor 起一个循环在跑的监察者（图上没有动作，不会评估、不调模型）。
func runningMonitor(t *testing.T, ctx context.Context) *Agent {
	t.Helper()
	a := &Agent{
		taskID: "t1", graph: explorationgraph.NewMemoryStore(), interval: time.Hour,
		logger: zerolog.Nop(), reviewCh: make(chan struct{}, 1),
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Run(ctx) }()
	t.Cleanup(func() { <-done })
	return a
}

// 等到 cond 为真。
func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		require.True(t, time.Now().Before(deadline), "等不到预期的结果")
		time.Sleep(5 * time.Millisecond)
	}
}

// 群主在群里请它复核，请求到的时候有在途动作、轮到它时已经落定：复核没有对象，请求交还请求方
// （改以回应轮答复）——落了回执就不能没有下文。没有退路的请求（目标被调整这类）照旧只是跳过。
func TestReviewOr_HandsOffWhenNothingLeftToReview(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := runningMonitor(t, ctx)

	var handed atomic.Int32
	a.RequestReviewOr("现在的动作还合目标吗", func() { handed.Add(1) })
	waitUntil(t, func() bool { return handed.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int32(1), handed.Load(), "每个请求只交还一次")

	a.RequestReview("任务目标已被用户调整") // 没有退路：跳过即可，不能卡住循环
	a.RequestReviewOr("再看一眼", func() { handed.Add(1) })
	waitUntil(t, func() bool { return handed.Load() == 2 })
}

// 这一轮运行在请求轮到之前就结束了：没轮到的请求交还请求方；实例已经停了之后再来的请求不排队，
// 当场交还——事件订阅比监察者晚一步停，这一小段时间里到的请求不能凭空消失。
func TestReviewOr_HandsOffWhenRunEndsFirst(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	started := &flagWriter{}
	a := &Agent{
		taskID: "t1", graph: explorationgraph.NewMemoryStore(), interval: time.Hour,
		logger: zerolog.New(started), reviewCh: make(chan struct{}, 1),
	}
	var mu sync.Mutex
	handed := 0
	otherwise := func() { mu.Lock(); handed++; mu.Unlock() }
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Run(ctx) }()
	waitUntil(t, started.hit.Load)
	a.RequestReviewOr("现在的动作还合目标吗", otherwise)
	cancel() // 请求与结束信号几乎同时到：无论循环先看到哪一个，请求都只能交还一次
	<-done
	mu.Lock()
	require.Equal(t, 1, handed, "没轮到的请求交还一次")
	mu.Unlock()

	a.RequestReviewOr("运行结束后才到", otherwise)
	a.RequestReviewOr("又一条", otherwise)
	mu.Lock()
	assert.Equal(t, 3, handed, "停了之后的请求不排队，当场交还")
	mu.Unlock()
}

// flagWriter 记下监察者是不是已经写出了启动日志（循环就要开始等事件了）。
type flagWriter struct{ hit atomic.Bool }

func (w *flagWriter) Write(p []byte) (int, error) {
	w.hit.Store(true)
	return len(p), nil
}

// 这一轮复核没有出结论（组装系统提示词失败这类非致命的失败）：请求同样交还请求方。致命失败
// （模型配置错误）照旧终止循环，交还的只有没轮到的请求。
func TestReviewOr_HandsOffWhenReviewDrawsNoConclusion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	graph := explorationgraph.NewMemoryStore()
	open := explorationgraph.StateOpen
	now := time.Now()
	_, err := graph.CreateNode(t.Context(), explorationgraph.Node{
		ID: "a1", TaskID: "t1", Kind: core.KindAction, State: &open, SourceType: explorationgraph.SourcePlanner,
		Content: []byte(`{"instruction":"看一下登录页"}`), CreatedAt: now, UpdatedAt: now,
	})
	require.NoError(t, err)
	a := &Agent{
		taskID: "t1", graph: graph, interval: time.Hour, logger: zerolog.Nop(), reviewCh: make(chan struct{}, 1),
		charter:      "监察章程",
		announcement: func(context.Context) (string, error) { return "", errors.New("读不到群公告") }, // 每次评估都在组装系统提示词时失败
	}
	var handed atomic.Int32
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	a.RequestReviewOr("现在的动作还合目标吗", func() { handed.Add(1) })
	waitUntil(t, func() bool { return handed.Load() == 1 })
}
