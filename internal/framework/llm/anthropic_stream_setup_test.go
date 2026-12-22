package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// 建流失败（限流、鉴权被拒……）在 StreamChat 返回时就交还：重试层只在建流这一步做重试与
// 额度窗口登记，失败若到首次读取才从通道里冒出来，重试层把它当成建流成功——限流不重试、
// 不登记窗口，探测还会因此被当成成功、提前解除窗口。SDK 自带的重试也不得再叠一层：它在
// 退避期间占着在途名额，也不看额度窗口。
func TestAnthropicStreamSetupErrorReturnedSynchronously(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`))
	}))
	defer srv.Close()
	pool := NewClientPool()
	client, err := pool.GetOrCreateAnthropicMessages(srv.URL, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	gen, err := NewAnthropicMessages(context.Background(), "p", AnthropicMessagesConfig{
		Model: "m", Limit: pool.OutputLimitFor(srv.URL, "test", "m", 4096),
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := gen.(StreamChatGenerator).StreamChat(context.Background(), userMessage(), nil, GenerateOptions{})
	var he *HTTPError
	if !errors.As(err, &he) || he.Code != http.StatusTooManyRequests {
		t.Fatalf("建流的 429 应在 StreamChat 返回时以 HTTPError 交还，得 ch=%v err=%v", ch != nil, err)
	}
	if he.RetryAt.IsZero() {
		t.Fatal("应带上 Retry-After 给出的恢复时刻")
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("SDK 不应自行重试，上游收到 %d 次请求", n)
	}
}
