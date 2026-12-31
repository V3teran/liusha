// wakes.go 任务唤醒事件的订阅：接口层改了这个任务，在跑的这一轮当场做出反应。事件只让它更快——
// 各处的周期观察（任务状态监视器、执行者与评估者的认领轮询）照旧兜底。
package coordinator

import (
	"context"
	"time"

	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/worker"
)

// subscribeWakes 订阅这个任务的唤醒事件并分发给有关的智能体；返回停止函数（这一轮 run 结束时
// 调用）。订阅不上不阻断这一轮：只记日志，变化由轮询发现。
func (d *Deps) subscribeWakes(ctx context.Context, taskID string, stack *agentStack, watcher *TaskStateWatcher) func() {
	subCtx, cancel := context.WithCancel(ctx)
	events, err := d.Wakes.Subscribe(subCtx, taskID)
	if err != nil {
		cancel()
		d.Logger.Warn().Err(err).Msg("订阅任务唤醒事件失败：任务的变化只靠周期观察发现")
		return func() {}
	}
	done := make(chan struct{})
	logx.Go(d.Logger, "task-wakes", func() {
		defer close(done)
		for ev := range events {
			d.onWake(ev, taskID, stack, watcher)
		}
	})
	return func() {
		cancel()
		<-done
	}
}

// onWake 处理一条唤醒事件。任务行的变化（目标、暂停、终态）本来由任务状态监视器按周期发现：任何
// 事件来了都先让它立刻看一眼；再按种类通知有关的智能体——执行者现在就认领动作，评估者现在就
// 认领假设，监察者现在就复核。
func (d *Deps) onWake(ev taskwake.Event, taskID string, stack *agentStack, watcher *TaskStateWatcher) {
	d.Logger.Info().Str("kind", ev.Kind).Msg("收到任务唤醒事件")
	watcher.Wake()
	switch ev.Kind {
	case taskwake.KindActionAssigned:
		d.EventBus.PublishActionProposed(taskID, ev.ActionID)
	case taskwake.KindApprovalDecided:
		// 被拦下的可能是执行者的动作，也可能是评估者的假设：都去认领一次，没有可认领的空手而回
		d.EventBus.PublishActionProposed(taskID, "")
		stack.evaluatorAgent.Wake()
	case taskwake.KindReviewRequested:
		stack.monitorAgent.RequestReviewOr(ev.Reason, d.reviewOtherwise(taskID, ev))
	}
}

// respondEnqueueTimeout 是排一次回应的时限：退路多半在运行收尾时走，不能被卡住的队列拖住收尾。
const respondEnqueueTimeout = 5 * time.Second

// reviewOtherwise 是群里的复核请求没能复核时的交代：请监察者以回应轮答复那条消息。回应轮只读图面、
// 给出意见，没有运行里复核的否决权——但群主看得到「已请监察者复核」的回执，就要等得到下文。
// 不是从群里来的请求（没有落点）、或没有回应队列时没有退路：请求照旧可能被跳过。
func (d *Deps) reviewOtherwise(taskID string, ev taskwake.Event) func() {
	if d.Respond == nil || ev.ConversationID == "" || ev.ReplyTo <= 0 {
		return nil
	}
	return func() {
		// 不沿用这一轮运行的 ctx：退路常常是运行收尾时才走的，那个 ctx 已经取消了
		ctx, cancel := context.WithTimeout(context.Background(), respondEnqueueTimeout)
		defer cancel()
		err := d.Respond.EnqueueRespond(ctx, worker.RespondRequest{
			ConversationID: ev.ConversationID, TaskID: taskID, Member: constants.AgentCodeMonitor, ReplyTo: ev.ReplyTo,
		})
		if err == nil {
			return
		}
		d.Logger.Warn().Err(err).Str("task_id", taskID).Str("conv", ev.ConversationID).Int64("reply_to", ev.ReplyTo).
			Msg("复核没能进行，改请监察者回应也没排上")
		d.groupNotice(ctx, ev.ConversationID, "（监察者这次没能复核，请稍后重新请它复核）")
	}
}

// groupNotice 往工作群的时间线落一条系统提示并广播：没有工作群（任务没有会话）时什么都不做。
func (d *Deps) groupNotice(ctx context.Context, conversationID, text string) {
	if d.Conversations == nil || conversationID == "" {
		return
	}
	// 排队超时正是要留提示的情况，写入和广播不能沿用已经耗尽的时限。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), eventWriteTimeout)
	defer cancel()
	msg, err := d.Conversations.AppendNotice(ctx, conversationID, text)
	if err != nil {
		d.Logger.Warn().Err(err).Str("conv", conversationID).Msg("群里的提示落库失败")
		return
	}
	if d.EventPublisher != nil {
		if err := d.EventPublisher.PublishMessage(ctx, conversationID, msg); err != nil {
			d.Logger.Warn().Err(err).Str("conv", conversationID).Msg("群里的提示广播失败（已落库，刷新可见）")
		}
	}
}
