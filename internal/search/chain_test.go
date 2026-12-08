package search

import (
	"context"
	"errors"
	"fmt"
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

func newChain(services ...Service) *Chain {
	return NewChain(TargetWeb, services, NewHealth(), NewPages())
}

func ok(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"results":[{"url":"https://ok.test/1"}]}`)) }
func empty(w http.ResponseWriter) {
	_, _ = w.Write([]byte(`{"results":[],"unresponsive_engines":[]}`))
}
func limited(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) }
func badKey(w http.ResponseWriter)  { w.WriteHeader(http.StatusUnauthorized) }

// many 回 n 条结果。
func many(n int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		items := make([]string, n)
		for i := range items {
			items[i] = fmt.Sprintf(`{"url":"https://ok.test/%d","title":"第 %d 条"}`, i+1, i+1)
		}
		_, _ = w.Write([]byte(`{"results":[` + strings.Join(items, ",") + `]}`))
	}
}

func TestChain_FailsOverInOrder(t *testing.T) {
	a, aCalls := fakeService(t, "a", limited)
	b, bCalls := fakeService(t, "b", badKey)
	c, cCalls := fakeService(t, "c", ok)
	chain := newChain(a, b, c)
	p, err := chain.Search(context.Background(), "q", 1)
	if err != nil || len(p.Results) != 1 {
		t.Fatalf("前两个不行时应由第三个给出结果：p=%v err=%v", p, err)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 1 || cCalls.Load() != 1 {
		t.Fatalf("调用次数 a=%d b=%d c=%d", aCalls.Load(), bCalls.Load(), cCalls.Load())
	}

	// 冷却：下一次（换个查询，不走缓存）先跳过刚失败的两个，直接由第三个回答
	if _, err := chain.Search(context.Background(), "q2", 1); err != nil {
		t.Fatal(err)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 1 || cCalls.Load() != 2 {
		t.Fatalf("冷却期内不应再先试失败的服务：a=%d b=%d c=%d", aCalls.Load(), bCalls.Load(), cCalls.Load())
	}
}

// 一个查询取回一批，翻页与重复的检索都从缓存里取，不再请求服务；页超出这一批时说清共几页。
// 缓存按检索对象分开：同一个查询检索代码时另外请求。
func TestChain_PagesFromCache(t *testing.T) {
	a, calls := fakeService(t, "a", many(23))
	pages := NewPages()
	chain := NewChain(TargetWeb, []Service{a}, NewHealth(), pages)

	p1, err := chain.Search(context.Background(), " q  词 ", 1)
	if err != nil || len(p1.Results) != PageSize || !p1.HasMore || p1.Fetched != BatchSize || p1.Cached {
		t.Fatalf("第一页：%+v %v", p1, err)
	}
	p2, err := chain.Search(context.Background(), "q 词", 2)
	if err != nil || len(p2.Results) != BatchSize-PageSize || p2.HasMore || !p2.Cached || p2.Results[0].URL != "https://ok.test/11" {
		t.Fatalf("第二页取自缓存（只差空白的查询是同一个）：%+v %v", p2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("翻页不应再请求服务，调用 %d 次", calls.Load())
	}
	var out *ErrPageOutOfRange
	if _, err := chain.Search(context.Background(), "q 词", 3); !errors.As(err, &out) || out.Pages != 2 {
		t.Fatalf("超出这一批应说清共几页：%v", err)
	}

	code := NewChain(TargetCode, []Service{a}, NewHealth(), pages)
	if _, err := code.Search(context.Background(), "q 词", 1); err != nil || calls.Load() != 2 {
		t.Fatalf("检索代码的缓存与网页分开：%v 调用 %d 次", err, calls.Load())
	}

	// 过期之后重新请求
	pages.now = func() time.Time { return time.Now().Add(pagesTTL + time.Second) }
	if _, err := chain.Search(context.Background(), "q 词", 1); err != nil || calls.Load() != 3 {
		t.Fatalf("缓存过期后应重新请求：%v 调用 %d 次", err, calls.Load())
	}
}

// 「没有结果」是完成了的检索：不换下一个服务；第一页是空的、没有下一页。
func TestChain_EmptyIsAnAnswer(t *testing.T) {
	a, _ := fakeService(t, "a", empty)
	b, bCalls := fakeService(t, "b", ok)
	p, err := newChain(a, b).Search(context.Background(), "q", 1)
	if err != nil || len(p.Results) != 0 || p.HasMore || bCalls.Load() != 0 {
		t.Fatalf("p=%+v err=%v b 调用=%d", p, err, bCalls.Load())
	}
}

func TestChain_Exhausted(t *testing.T) {
	a, _ := fakeService(t, "a", limited)
	b, _ := fakeService(t, "b", badKey)
	_, err := newChain(a, b).Search(context.Background(), "q", 1)
	var ex *Exhausted
	if !errors.As(err, &ex) || len(ex.Attempts) != 2 || !strings.Contains(ex.Advice(), "稍后再试") {
		t.Fatalf("得 %v", err)
	}

	// 全部是接入有误：重试无用
	c, _ := fakeService(t, "c", badKey)
	_, err = newChain(c).Search(context.Background(), "q", 1)
	if !errors.As(err, &ex) || !strings.Contains(ex.Advice(), "重试无用") {
		t.Fatalf("全部接入有误时应说明重试无用：%v", err)
	}
}

// 没能完成的检索不进缓存：下一次照样请求。
func TestChain_FailureNotCached(t *testing.T) {
	var healthy atomic.Bool
	a, calls := fakeService(t, "a", func(w http.ResponseWriter) {
		if healthy.Load() {
			ok(w)
			return
		}
		limited(w)
	})
	chain := newChain(a)
	if _, err := chain.Search(context.Background(), "q", 1); err == nil {
		t.Fatal("前置：第一次应失败")
	}
	healthy.Store(true)
	if p, err := chain.Search(context.Background(), "q", 1); err != nil || len(p.Results) != 1 || calls.Load() != 2 {
		t.Fatalf("失败不进缓存、唯一的服务在冷却期也照试：p=%+v err=%v 调用=%d", p, err, calls.Load())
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
	chain := NewChain(TargetWeb, []Service{a, b}, h, NewPages())
	if p, err := chain.Search(context.Background(), "q", 1); err != nil || len(p.Results) != 1 {
		t.Fatalf("第一个没接受查询，应由第二个给出结果：p=%v err=%v", p, err)
	}
	if h.cooling(a) {
		t.Fatal("查询没被接受不应让服务进入冷却")
	}
	_, _ = chain.Search(context.Background(), "q2", 1)
	if aCalls.Load() != 2 {
		t.Fatalf("下一次检索应照样先试第一个服务，调用 %d 次", aCalls.Load())
	}

	_, err := newChain(a).Search(context.Background(), "q3", 1)
	var ex *Exhausted
	if !errors.As(err, &ex) || !strings.Contains(err.Error(), "Query is too long.") || !strings.Contains(ex.Advice(), "更短、更简单") {
		t.Fatalf("原因应带上服务给的说明，下一步提示改查询：%v", err)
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
	_, err := NewChain(TargetWeb, []Service{a}, h, NewPages()).Search(ctx, "q", 1)
	if !errors.Is(err, context.Canceled) || h.cooling(a) {
		t.Fatalf("err=%v cooling=%v", err, h.cooling(a))
	}
}
