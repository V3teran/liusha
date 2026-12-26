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
