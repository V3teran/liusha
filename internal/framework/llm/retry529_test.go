package llm

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overload529 是一次容量过载（Anthropic 的 529）。
func overload529() error { return &HTTPError{Code: 529} }

// scriptedRetryProvider 按预设次序交出结果，用完之后重复最后一个错误；数发出过几次请求。
type scriptedRetryProvider struct {
	results []attemptResult
	sent    int
}

type attemptResult struct {
	resp Response
	err  error
}

func (p *scriptedRetryProvider) Complete(_ context.Context, _ Request) (Response, error) {
	i := p.sent
	if i >= len(p.results) {
		i = len(p.results) - 1
	}
	p.sent++
	return p.results[i].resp, p.results[i].err
}

func (p *scriptedRetryProvider) Stream(ctx context.Context, req Request) (<-chan StreamEvent, error) {
	return nil, errors.New("not used")
}

func (p *scriptedRetryProvider) ModelID() string    { return "m" }
func (p *scriptedRetryProvider) ProviderID() string { return "p" }

// 529 过载：按退避表等一等再发；第二次成功则整个调用成功。
func TestRetry529_RecoversWithinTheRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &scriptedRetryProvider{results: []attemptResult{
			{err: overload529()},
			{resp: Response{Content: "恢复了"}},
		}}
		opts := RetryOptions{MaxRetries529: 2, Backoff529: time.Second}
		p := WithRetry(inner, opts, testGovernor(newCooldown()), testAccount, 0)

		resp, err := p.Complete(t.Context(), Request{})
		require.NoError(t, err)
		assert.Equal(t, "恢复了", resp.Content)
		assert.Equal(t, 2, inner.sent, "过载一次，退避后重发一次")
	})
}

// 退避次数用尽仍过载：交还最后一次的错误。
func TestRetry529_ExhaustsAndReturnsTheLastOverload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &scriptedRetryProvider{results: []attemptResult{
			{err: overload529()},
			{err: overload529()},
			{err: overload529()},
		}}
		opts := RetryOptions{MaxRetries529: 2, Backoff529: time.Second}
		p := WithRetry(inner, opts, testGovernor(newCooldown()), testAccount, 0)

		_, err := p.Complete(t.Context(), Request{})
		require.Error(t, err)
		var he *HTTPError
		require.ErrorAs(t, err, &he)
		assert.Equal(t, 529, he.Code)
		assert.Equal(t, 3, inner.sent, "初次 + 两次重试")
	})
}

// 过载期间上游改报确定性错误：当场收场，不把预算耗在没意义的重试上。
func TestRetry529_StopsOnTerminalError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &scriptedRetryProvider{results: []attemptResult{
			{err: overload529()},
			{err: &HTTPError{Code: 400}},
		}}
		opts := RetryOptions{MaxRetries529: 3, Backoff529: time.Second}
		p := WithRetry(inner, opts, testGovernor(newCooldown()), testAccount, 0)

		_, err := p.Complete(t.Context(), Request{})
		var he *HTTPError
		require.ErrorAs(t, err, &he)
		assert.Equal(t, 400, he.Code, "确定性错误原样交还")
		assert.Equal(t, 2, inner.sent, "不再重试")
	})
}

// 过载退避期间调用方取消：当场交还取消，不继续退避。
func TestRetry529_HonorsCancelDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &scriptedRetryProvider{results: []attemptResult{{err: overload529()}}}
		opts := RetryOptions{MaxRetries529: 2, Backoff529: time.Hour}
		p := WithRetry(inner, opts, testGovernor(newCooldown()), testAccount, 0)

		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			synctest.Sleep(time.Second)
			cancel()
		}()
		_, err := p.Complete(ctx, Request{})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, inner.sent)
	})
}
