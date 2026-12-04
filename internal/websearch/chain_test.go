package websearch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeService 起一个 SearXNG 形状的假服务，按 handler 回应，记下被调用的次数。
func fakeService(t *testing.T, id string, handler func(w http.ResponseWriter)) (Service, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		handler(w)
	}))
	t.Cleanup(srv.Close)
	return Service{ID: id, Protocol: ProtocolSearXNG, Endpoint: srv.URL}, &calls
}

func ok(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"results":[{"url":"https://ok.test/1"}]}`)) }
func empty(w http.ResponseWriter) {
	_, _ = w.Write([]byte(`{"results":[],"unresponsive_engines":[]}`))
}
func limited(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) }
func badKey(w http.ResponseWriter)  { w.WriteHeader(http.StatusUnauthorized) }

func TestChain_FailsOverInOrder(t *testing.T) {
	a, aCalls := fakeService(t, "a", limited)
	b, bCalls := fakeService(t, "b", badKey)
	c, cCalls := fakeService(t, "c", ok)
	chain := NewChain([]Service{a, b, c}, NewHealth())
	res, err := chain.Search(context.Background(), "q", 5)
	if err != nil || len(res) != 1 {
		t.Fatalf("前两个不行时应由第三个给出结果：res=%v err=%v", res, err)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 1 || cCalls.Load() != 1 {
		t.Fatalf("调用次数 a=%d b=%d c=%d", aCalls.Load(), bCalls.Load(), cCalls.Load())
	}

	// 冷却：下一次检索先跳过刚失败的两个，直接由第三个回答
	if _, err := chain.Search(context.Background(), "q", 5); err != nil {
		t.Fatal(err)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 1 || cCalls.Load() != 2 {
		t.Fatalf("冷却期内不应再先试失败的服务：a=%d b=%d c=%d", aCalls.Load(), bCalls.Load(), cCalls.Load())
	}
}

// 「没有结果」是完成了的检索：不换下一个服务。
func TestChain_EmptyIsAnAnswer(t *testing.T) {
	a, _ := fakeService(t, "a", empty)
	b, bCalls := fakeService(t, "b", ok)
	res, err := NewChain([]Service{a, b}, NewHealth()).Search(context.Background(), "q", 5)
	if err != nil || len(res) != 0 || bCalls.Load() != 0 {
		t.Fatalf("res=%v err=%v b 调用=%d", res, err, bCalls.Load())
	}
}

func TestChain_Exhausted(t *testing.T) {
	a, _ := fakeService(t, "a", limited)
	b, _ := fakeService(t, "b", badKey)
	_, err := NewChain([]Service{a, b}, NewHealth()).Search(context.Background(), "q", 5)
	var ex *Exhausted
	if !errors.As(err, &ex) || len(ex.Attempts) != 2 || !strings.Contains(ex.Advice(), "稍后再试") {
		t.Fatalf("得 %v", err)
	}

	// 全部是接入有误：重试无用
	c, _ := fakeService(t, "c", badKey)
	_, err = NewChain([]Service{c}, NewHealth()).Search(context.Background(), "q", 5)
	if !errors.As(err, &ex) || !strings.Contains(ex.Advice(), "重试无用") {
		t.Fatalf("全部接入有误时应说明重试无用：%v", err)
	}
}

// 查询没被接受：换下一个服务试，但不冷却——服务本身没毛病，下一次换个查询照样先用它。
func TestChain_QueryRefusedFailsOverWithoutCooldown(t *testing.T) {
	a, aCalls := fakeService(t, "a", func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"detail":{"error":"Query is too long."}}`))
	})
	b, _ := fakeService(t, "b", ok)
	h := NewHealth()
	chain := NewChain([]Service{a, b}, h)
	if res, err := chain.Search(context.Background(), "q", 5); err != nil || len(res) != 1 {
		t.Fatalf("第一个没接受查询，应由第二个给出结果：res=%v err=%v", res, err)
	}
	if h.cooling(a) {
		t.Fatal("查询没被接受不应让服务进入冷却")
	}
	_, _ = chain.Search(context.Background(), "q", 5)
	if aCalls.Load() != 2 {
		t.Fatalf("下一次检索应照样先试第一个服务，调用 %d 次", aCalls.Load())
	}

	_, err := NewChain([]Service{a}, NewHealth()).Search(context.Background(), "q", 5)
	var ex *Exhausted
	if !errors.As(err, &ex) || !strings.Contains(err.Error(), "Query is too long.") || !strings.Contains(ex.Advice(), "更短、更简单") {
		t.Fatalf("原因应带上服务给的说明，下一步提示改查询：%v", err)
	}
}

// 全都在冷却期时照样按顺序试一遍：不因为过期的判断让检索整个不可用。
func TestChain_AllCoolingStillTried(t *testing.T) {
	var healthy atomic.Bool
	a, aCalls := fakeService(t, "a", func(w http.ResponseWriter) {
		if healthy.Load() {
			ok(w)
			return
		}
		limited(w)
	})
	chain := NewChain([]Service{a}, NewHealth())
	if _, err := chain.Search(context.Background(), "q", 5); err == nil {
		t.Fatal("前置：第一次应失败")
	}
	healthy.Store(true)
	if res, err := chain.Search(context.Background(), "q", 5); err != nil || len(res) != 1 || aCalls.Load() != 2 {
		t.Fatalf("唯一的服务在冷却期也应照试：res=%v err=%v 调用=%d", res, err, aCalls.Load())
	}
}

// 冷却按配置版本记：改过配置（换了密钥）就不再沿用改之前的冷却。
func TestHealth_RevisionResets(t *testing.T) {
	h := NewHealth()
	s := Service{ID: "x", Revision: time.Unix(1, 0)}
	h.failed(s, misconfigured("密钥无效"))
	if !h.cooling(s) {
		t.Fatal("前置：失败后应在冷却期")
	}
	s.Revision = time.Unix(2, 0)
	if h.cooling(s) {
		t.Fatal("配置改过之后不应沿用旧的冷却")
	}
}

func TestHealth_Durations(t *testing.T) {
	now := time.Unix(1000, 0)
	h := NewHealth()
	h.now = func() time.Time { return now }
	s := Service{ID: "x"}
	cases := []struct {
		f    *Failure
		want time.Duration
	}{
		{unavailable("超时"), unavailableCooldown},
		{misconfigured("密钥无效"), misconfiguredCooldown},
		{&Failure{Kind: Unavailable, RetryAfter: time.Second}, minRetryAfter},
		{&Failure{Kind: Unavailable, RetryAfter: 30 * time.Second}, 30 * time.Second},
		{&Failure{Kind: Unavailable, RetryAfter: time.Hour}, maxRetryAfter},
	}
	for _, c := range cases {
		h.failed(s, c.f)
		if got := h.until[s.healthKey()].Sub(now); got != c.want {
			t.Errorf("%+v 冷却 %v，期望 %v", c.f, got, c.want)
		}
	}
}

// 调用方取消：原样交回 ctx 的错误，不当成服务故障、不登记冷却。
func TestChain_ContextCanceled(t *testing.T) {
	a, _ := fakeService(t, "a", ok)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := NewHealth()
	_, err := NewChain([]Service{a}, h).Search(ctx, "q", 5)
	if !errors.Is(err, context.Canceled) || h.cooling(a) {
		t.Fatalf("err=%v cooling=%v", err, h.cooling(a))
	}
}
