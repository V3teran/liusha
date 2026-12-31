//go:build integration

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/monitor"
	"github.com/V3teran/liusha/internal/taskwake"
)

func TestGroupNoticeAfterEnqueueTimeout(t *testing.T) {
	ctx := t.Context()
	convs := conversation.NewStore(dbtest.NewPgPool(t))
	conv, err := convs.CreateConversation(ctx, "复核超时", "")
	require.NoError(t, err)

	// 模拟排队耗尽了全部时限，失败通知仍应落库。
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	require.ErrorIs(t, expired.Err(), context.DeadlineExceeded)
	d := &Deps{Conversations: convs, Logger: zerolog.Nop()}
	d.groupNotice(expired, conv.ID, "复核没能进行")
	msgs, err := convs.ListMessages(ctx, conv.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.Equal(t, "复核没能进行", msgs[0].Content)
	require.Equal(t, conversation.KindEvent, msgs[0].Kind)
}

// 退路也排不上回应（回应队列不可用）时，往群里落一条提示：群主看得到「已请监察者复核」的回执，
// 不能没有交代。
func TestReviewFallback_NotifiesTheGroupWhenRespondCannotBeQueued(t *testing.T) {
	ctx := t.Context()
	convs := conversation.NewStore(dbtest.NewPgPool(t))
	conv, err := convs.CreateConversation(ctx, "复核", "")
	require.NoError(t, err)

	src := &fakeWakeSource{chans: map[string]chan taskwake.Event{}}
	queue := &fakeRespondQueue{err: errors.New("队列不可用")}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	started := make(chan struct{})
	watcher, _ := newWakeFixture(t, src, func(d *Deps, stack *agentStack) {
		d.Respond, d.Conversations = queue, convs
		stack.monitorAgent = monitor.New(monitor.Config{Graph: explorationgraph.NewMemoryStore(), Interval: time.Hour, Logger: zerolog.Nop()})
		go func() {
			defer close(done)
			close(started)
			_ = stack.monitorAgent.Run(runCtx)
		}()
	})
	t.Cleanup(func() { cancel(); <-done })
	<-started

	src.push(t, "t1", taskwake.Event{Kind: taskwake.KindReviewRequested, Reason: "现在的动作还合目标吗", ConversationID: conv.ID, ReplyTo: 7})
	tookWake(t, watcher)

	var msgs []conversation.Message
	assert.Eventually(t, func() bool {
		msgs, err = convs.ListMessages(ctx, conv.ID, 0, 10)
		return err == nil && len(msgs) > 0
	}, 5*time.Second, 10*time.Millisecond, "群里应当落一条提示")
	// 提示是系统的事件：不挂在助手名下
	last := msgs[len(msgs)-1]
	var meta struct {
		Kind string `json:"kind"`
	}
	require.NoError(t, json.Unmarshal(last.Metadata, &meta), "提示带着它的类别")
	assert.Equal(t, "（监察者这次没能复核，请稍后重新请它复核）", last.Content)
	assert.Equal(t, conversation.RoleAssistant, last.Role)
	assert.Equal(t, conversation.KindEvent, last.Kind)
	assert.Equal(t, conversation.KindNotice, meta.Kind)
	assert.Empty(t, queue.enqueued())
}
