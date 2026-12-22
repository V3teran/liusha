package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func chatGenAt(t *testing.T, handler http.HandlerFunc) Generator {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	gen, err := BuildGeneratorWithKey(context.Background(), ProviderSpec{
		Code: "p", Type: ProviderTypeOpenAIChatCompletions, BaseURL: srv.URL, Model: "m", APIKey: "k", MaxTokens: 4096,
	}, NewClientPool())
	if err != nil {
		t.Fatal(err)
	}
	return gen
}

// 上游只在响应头里告知恢复时刻（Retry-After）：限流错误要带上它，否则进不了额度窗口，
// 只能按本地退避表接着撞限流。流式与非流式同一口径。
func TestChatCompletions_RateLimitCarriesRetryAfterHeader(t *testing.T) {
	gen := chatGenAt(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit"}}`))
	})
	check := func(name string, err error) {
		var he *HTTPError
		if !errors.As(err, &he) || he.Code != http.StatusTooManyRequests {
			t.Fatalf("%s: 应是 429 HTTPError，得 %v", name, err)
		}
		if d := time.Until(he.RetryAt); d < 100*time.Second || d > 130*time.Second {
			t.Fatalf("%s: 恢复时刻应取自 Retry-After（约 120 秒后），得 %v", name, he.RetryAt)
		}
	}
	_, err := gen.Generate(context.Background(), userMessage(), nil)
	check("非流式", err)
	_, err = gen.(StreamChatGenerator).StreamChat(context.Background(), userMessage(), nil, GenerateOptions{})
	check("流式", err)
}

// 网关返回非 JSON 的错误体（HTML 错误页）：SDK 给的是另一种错误类型，也要带着状态码交还——
// 否则 502 不按瞬时故障重试，401 不按配置错误止损。
func TestChatCompletions_NonJSONErrorBodyKeepsStatus(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusBadGateway} {
		gen := chatGenAt(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`<html><body>gateway error</body></html>`))
		})
		_, err := gen.Generate(context.Background(), userMessage(), nil)
		var he *HTTPError
		if !errors.As(err, &he) || he.Code != code {
			t.Fatalf("%d: 应带状态码交还 HTTPError，得 %v", code, err)
		}
	}
	gen := chatGenAt(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`<html>401</html>`))
	})
	if _, err := gen.Generate(context.Background(), userMessage(), nil); !IsConfigError(err) {
		t.Fatalf("非 JSON 的 401 应判为配置错误，得 %v", err)
	}
}
