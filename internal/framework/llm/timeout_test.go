package llm

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowProvider 的 Complete 睡固定时长（或直到 ctx 取消）。
type slowProvider struct{ delay time.Duration }

func (s *slowProvider) Complete(ctx context.Context, _ Request) (Response, error) {
	select {
	case <-time.After(s.delay):
		return Response{Content: "done"}, nil
	case <-ctx.Done():
		return Response{}, ctx.Err()
	}
}

func (s *slowProvider) Stream(_ context.Context, _ Request) (<-chan StreamEvent, error) {
	return nil, ErrStreamingUnsupported
}
func (s *slowProvider) ModelID() string    { return "slow" }
func (s *slowProvider) ProviderID() string { return "slow" }

// 单次调用的预算按出厂的单步看门狗（5 分钟）走，假时钟里瞬间到期。

// TestTimeoutProvider_Expires 验证超时预算生效：慢 provider 在预算内未完成即失败。
// dynamic 传 nil 时回退固定预算——与生产装配（动态读配置失败回退默认）同形态。
func TestTimeoutProvider_Expires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 5 * time.Minute
		p := WithDynamicCallTimeout(&slowProvider{delay: time.Hour}, budget, nil)

		start := time.Now()
		_, err := p.Complete(context.Background(), Request{}) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.Error(t, err)
		require.ErrorIs(t, err, context.DeadlineExceeded, "应为截止期超时，got %v", err)
		assert.Equal(t, budget, time.Since(start), "恰好在预算用尽时失败")
	})
}

// TestTimeoutProvider_WithinBudget 验证预算内完成不受影响。
func TestTimeoutProvider_WithinBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 5 * time.Minute
		p := WithDynamicCallTimeout(&slowProvider{delay: budget - time.Second}, budget, nil)

		resp, err := p.Complete(context.Background(), Request{}) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.NoError(t, err)
		assert.Equal(t, "done", resp.Content)
	})
}

// TestTimeoutProvider_DynamicWins 验证每次调用现读的超时覆盖默认预算。
func TestTimeoutProvider_DynamicWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := WithDynamicCallTimeout(&slowProvider{delay: time.Hour}, time.Hour,
			func(context.Context) time.Duration { return 30 * time.Second })

		start := time.Now()
		_, err := p.Complete(context.Background(), Request{}) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.Error(t, err)
		require.ErrorIs(t, err, context.DeadlineExceeded, "应为动态预算的截止期超时，got %v", err)
		assert.Equal(t, 30*time.Second, time.Since(start), "用的是现读到的预算，不是回退值")
	})
}

// streamProvider 按脚本交出事件：事件之间隔 delay，最后给收尾帧（或被 ctx 打断）。
type streamProvider struct {
	delay  time.Duration
	events []StreamEvent
}

func (p *streamProvider) Stream(ctx context.Context, _ Request) (<-chan StreamEvent, error) {
	ch := make(chan StreamEvent)
	go func() {
		defer close(ch)
		for _, ev := range p.events {
			select {
			case <-time.After(p.delay):
				ch <- ev
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func (p *streamProvider) Complete(context.Context, Request) (Response, error) {
	return Response{}, ErrStreamingUnsupported
}
func (p *streamProvider) ModelID() string    { return "stream" }
func (p *streamProvider) ProviderID() string { return "stream" }

// 流式的单次调用同样受单步看门狗钳制：预算内的事件照常到达，预算到期流被掐断（包装通道关闭），
// 调用方不会为一个挂死的流永远等下去。
func TestTimeoutProvider_StreamClosesWhenTheBudgetExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 5 * time.Minute
		inner := &streamProvider{delay: 2 * time.Minute, events: []StreamEvent{
			{Kind: StreamText, Content: "a"},
			{Kind: StreamText, Content: "b"},
			{Kind: StreamText, Content: "c"}, // 这一条要到 6 分钟后，预算内到不了
			{Kind: StreamDone},
		}}
		p := WithDynamicCallTimeout(inner, budget, nil)

		ch, err := p.Stream(t.Context(), Request{})
		require.NoError(t, err)

		start := time.Now()
		var got []string
		for ev := range ch {
			if ev.Kind == StreamText {
				got = append(got, ev.Content)
			}
		}
		assert.Equal(t, budget, time.Now().Sub(start).Round(time.Second),
			"预算到期掐断流：预算内的事件已到达，预算外的那条等不到")
		assert.Equal(t, []string{"a", "b"}, got)
	})
}

// 调用方放弃（外层 ctx 取消）：转发退出、底层流关闭，不泄漏转发协程。
func TestTimeoutProvider_StreamStopsWhenTheCallerGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &streamProvider{delay: time.Minute, events: []StreamEvent{
			{Kind: StreamText, Content: "x"},
			{Kind: StreamDone},
		}}
		p := WithDynamicCallTimeout(inner, time.Hour, nil)

		ctx, cancel := context.WithCancel(t.Context())
		ch, err := p.Stream(ctx, Request{})
		require.NoError(t, err)

		ev := <-ch
		assert.Equal(t, "x", ev.Content)
		cancel()
		synctest.Wait()
		for range ch { //nolint:revive // 读到关闭为止
		}
	})
}
