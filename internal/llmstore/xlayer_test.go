package llmstore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// 跨层：provider 行上声明的账号上限必须真的把请求挡在门口。行上写 1，同时发四个请求，上游
// 任何时刻只该见到一个——这是「页面填了上限、实际不限」的回归测试：框架 spec 少带这一个字段，
// 闸门拿到 0 就放行一切，谁也不会报错，只是账号被并发打到限流。
func TestRouter_DeclaredConcurrencyGatesRequests(t *testing.T) {
	var inFlight, maxSeen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := inFlight.Add(1)
		for {
			old := maxSeen.Load()
			if n <= old || maxSeen.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond) // 留出窗口：不设限时才看得到重叠
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer srv.Close()

	f := &fakeLLM{
		providers: []llmconfig.Provider{{
			Code: "solo", Type: string(fwllm.ProviderTypeOpenAIChatCompletions),
			BaseURL: srv.URL, DefaultModel: "m", EncryptedAPIKey: sealed("k"),
			ContextWindow: 128000, MaxTokens: 16, Enabled: true, Concurrency: 1,
		}},
		poolMembers: []llmconfig.PoolMember{{Role: "executor", ProviderCode: "solo", Tier: 1}},
	}
	r := fwllm.NewRouterWithOpts(newLLMTestStore(t, f).AsRouterStore(plainCipher{}), fwllm.RetryOptions{})

	p, err := r.For(context.Background(), fwllm.RoleExecutor)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := make(chan error, 4)
	for range 4 {
		go func() {
			_, err := p.Complete(ctx, fwllm.Request{Messages: []fwllm.Message{{Role: "user", Content: "hi"}}})
			done <- err
		}()
	}
	for range 4 {
		if err := <-done; err != nil {
			t.Fatalf("同一账号的请求应在本地排队后陆续发出，得 %v", err)
		}
	}
	if got := maxSeen.Load(); got != 1 {
		t.Fatalf("行上声明上限 1，上游同时只该见到 1 个请求，实际 %d", got)
	}
}
