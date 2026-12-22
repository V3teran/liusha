package coordinator

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/monitor"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/worker"
)

// fakeWakeSource 是任务唤醒事件的来源替身：每个任务一个通道，ctx 结束时关闭（与真实来源同一约定）。
type fakeWakeSource struct {
	mu     sync.Mutex
	chans  map[string]chan taskwake.Event
	err    error
	called int
}

func (f *fakeWakeSource) Subscribe(ctx context.Context, taskID string) (<-chan taskwake.Event, error) {
	f.mu.Lock()
	f.called++
	if f.err != nil {
		f.mu.Unlock()
		return nil, f.err
	}
	ch := make(chan taskwake.Event, 8)
	f.chans[taskID] = ch
	f.mu.Unlock()
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

func (f *fakeWakeSource) push(t *testing.T, taskID string, ev taskwake.Event) {
	t.Helper()
	f.mu.Lock()
	ch := f.chans[taskID]
	f.mu.Unlock()
	require.NotNil(t, ch, "没有订阅这个任务")
	select {
	case ch <- ev:
	case <-time.After(5 * time.Second):
		t.Fatal("唤醒事件的通道没人读：订阅没有在分发")
	}
}

func newWakeFixture(t *testing.T, src *fakeWakeSource, mod ...func(*Deps, *agentStack)) (*TaskStateWatcher, <-chan bus.Event) {
	t.Helper()
	eventBus := bus.New(t.Context())
	d := &Deps{Logger: zerolog.Nop(), EventBus: eventBus, Wakes: src}
	watcher := &TaskStateWatcher{wakeCh: make(chan struct{}, 1)}
	stack := &agentStack{
		monitorAgent:   monitor.New(monitor.Config{}),
		evaluatorAgent: evaluator.NewAgent(evaluator.AgentConfig{}),
	}
	for _, f := range mod {
		f(d, stack)
	}
	stop := d.subscribeWakes(t.Context(), "t1", stack, watcher)
	t.Cleanup(stop)
	return watcher, eventBus.SubscribeTask("t1").Events()
}

func tookWake(t *testing.T, w *TaskStateWatcher) {
	t.Helper()
	select {
	case <-w.wakeCh:
	case <-time.After(5 * time.Second):
		t.Fatal("监视器没有被叫醒")
	}
}

func nextEvent(t *testing.T, events <-chan bus.Event) bus.Event {
	t.Helper()
	select {
	case ev := <-events:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("总线上没有事件")
		return bus.Event{}
	}
}

func noEvent(t *testing.T, events <-chan bus.Event) {
	t.Helper()
	select {
	case ev := <-events:
		t.Fatalf("不该有事件，得 %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

// 一条唤醒事件先让任务状态监视器立刻看一眼任务行，再按种类通知有关的智能体：指派了动作就让执行
// 者现在认领；审批落定了执行者与评估者都去认领；请监察者复核它就收到复核请求；暂停、继续、停止
// 这类控制操作只惊动监视器。
func TestOnWakeDispatches(t *testing.T) {
	src := &fakeWakeSource{chans: map[string]chan taskwake.Event{}}
	watcher, events := newWakeFixture(t, src)
	require.Equal(t, 1, src.called)

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindActionAssigned, ActionID: "a1"})
	tookWake(t, watcher)
	ev := nextEvent(t, events)
	assert.Equal(t, bus.EventActionProposed, ev.Type)
	assert.Equal(t, "t1", ev.TaskID)
	assert.Equal(t, "a1", ev.ActionID)

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindApprovalDecided})
	tookWake(t, watcher)
	assert.Empty(t, nextEvent(t, events).ActionID, "被拦下的可能是动作也可能是假设：不指定动作，都去认领一次")

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindReviewRequested, Reason: "按新目标复核"})
	tookWake(t, watcher)
	noEvent(t, events) // 监察者的复核请求不走上总线；请求本身由 monitor 包的测试守着

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindControl})
	tookWake(t, watcher)
	noEvent(t, events)

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindGoalChanged})
	tookWake(t, watcher)
	noEvent(t, events)
}

// fakeRespondQueue 记下排进来的回应（*worker.Client 满足同一个接口）。
type fakeRespondQueue struct {
	mu  sync.Mutex
	got []worker.RespondRequest
	err error
}

func (f *fakeRespondQueue) EnqueueRespond(_ context.Context, r worker.RespondRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, r)
	return nil
}

func (f *fakeRespondQueue) enqueued() []worker.RespondRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

// 群里来的复核请求带着落点：监察者的循环在跑（图上没有动作），复核被跳过时改请它以回应轮答复
// 那条消息；没有落点的请求（界面上的请求复核）不排回应。
func TestReviewRequestedFromGroup_FallsBackToRespond(t *testing.T) {
	src := &fakeWakeSource{chans: map[string]chan taskwake.Event{}}
	queue := &fakeRespondQueue{}
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	started := make(chan struct{})
	watcher, _ := newWakeFixture(t, src, func(d *Deps, stack *agentStack) {
		d.Respond = queue
		stack.monitorAgent = monitor.New(monitor.Config{Graph: explorationgraph.NewMemoryStore(), Interval: time.Hour, Logger: zerolog.Nop()})
		go func() {
			defer close(done)
			close(started)
			_ = stack.monitorAgent.Run(runCtx)
		}()
	})
	t.Cleanup(func() { cancel(); <-done })
	<-started

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindReviewRequested, Reason: "现在的动作还合目标吗", ConversationID: "c1", ReplyTo: 7})
	tookWake(t, watcher)
	want := []worker.RespondRequest{{ConversationID: "c1", TaskID: "t1", Member: "monitor", ReplyTo: 7}}
	assert.Eventually(t, func() bool { return len(queue.enqueued()) == 1 }, 5*time.Second, 5*time.Millisecond, "复核被跳过后应当排一次监察者的回应")
	assert.Equal(t, want, queue.enqueued())

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindReviewRequested, Reason: "任务目标已被用户调整"})
	tookWake(t, watcher)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, want, queue.enqueued(), "没有落点的请求没有退路")
}

// 停止函数返回后订阅随之取消：这一轮 run 结束了，不再分发任何事件。
func TestSubscribeWakesStopEndsDispatch(t *testing.T) {
	src := &fakeWakeSource{chans: map[string]chan taskwake.Event{}}
	eventBus := bus.New(t.Context())
	d := &Deps{Logger: zerolog.Nop(), EventBus: eventBus, Wakes: src}
	watcher := &TaskStateWatcher{wakeCh: make(chan struct{}, 1)}
	stop := d.subscribeWakes(t.Context(), "t1", &agentStack{}, watcher)

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindActionAssigned, ActionID: "a1"})
	tookWake(t, watcher)
	stop()
	// 订阅已随停止函数取消：通道关闭，之后往里发会 panic——所以这里只核对它关了
	src.mu.Lock()
	ch := src.chans["t1"]
	src.mu.Unlock()
	select {
	case _, ok := <-ch:
		assert.False(t, ok)
	case <-time.After(5 * time.Second):
		t.Fatal("停止之后订阅没有取消")
	}
}

// 订阅不上不阻断这一轮：只返回一个什么都不做的停止函数，任务的变化由周期观察发现。
func TestSubscribeWakesFailureIsNotFatal(t *testing.T) {
	src := &fakeWakeSource{chans: map[string]chan taskwake.Event{}, err: errors.New("redis 不可用")}
	eventBus := bus.New(t.Context())
	d := &Deps{Logger: zerolog.Nop(), EventBus: eventBus, Wakes: src}
	stop := d.subscribeWakes(t.Context(), "t1", &agentStack{}, &TaskStateWatcher{})
	require.NotNil(t, stop)
	stop()
	assert.Equal(t, 1, src.called)
}
