package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRouterStore 是 RouterStore 的内存实现：每个角色一张池、code → spec 的注册表。
// 缺角色 = 这个角色没有自己的池（落缺省池）；缺 code = provider 不可用。
type fakeRouterStore struct {
	pools     map[CallRole][]PoolMember // 角色 → 成员（顺位升序）
	providers map[string]ProviderSpec   // code → spec（缺 code = provider 不可用）
}

func (f *fakeRouterStore) Pools(_ context.Context) (map[CallRole][]PoolMember, error) {
	out := make(map[CallRole][]PoolMember, len(f.pools))
	for role, members := range f.pools {
		out[role] = append([]PoolMember(nil), members...)
	}
	return out, nil
}

func (f *fakeRouterStore) GetProviderSpec(_ context.Context, code string) (ProviderSpec, error) {
	if p, ok := f.providers[code]; ok {
		return p, nil
	}
	return ProviderSpec{}, fmt.Errorf("provider %q not found", code)
}

// member 构造一名启用的池成员。
func member(code string, tier int) PoolMember {
	return PoolMember{Code: code, Tier: tier, Enabled: true, HasKey: true, ContextWindow: 128000}
}

func goodSpec(code string) ProviderSpec {
	return ProviderSpec{
		Code: code, Type: ProviderTypeOpenAIChatCompletions,
		BaseURL: "http://127.0.0.1:1", Model: "m-" + code, APIKey: "k-" + code,
		MaxTokens: 16, ContextWindow: 128000,
	}
}

// newTestRouter 构造不重试的 Router：这里的用例测选择与顺延，不测重试。
func newTestRouter(store RouterStore) *Router {
	return NewRouterWithOpts(store, RetryOptions{})
}

// 缺省池：角色没有自己的池时落到 default 上——「只配一份模型，全部角色都能用」。
func TestRouter_RoleFallsBackToDefaultPool(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallDefault: {member("glm", 1)}},
		providers: map[string]ProviderSpec{"glm": goodSpec("glm")},
	})
	for _, role := range CallRoles {
		if _, err := r.For(t.Context(), role); err != nil {
			t.Fatalf("角色 %s 应落到缺省池: %v", role, err)
		}
	}
}

// 显式配置的角色池优先于缺省池：给 chat 单独配了便宜模型，它就不该用到缺省池那个。
func TestRouter_RolePoolWinsOverDefault(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools: map[CallRole][]PoolMember{
			CallAssistant: {member("cheap", 1)},
			CallDefault:   {member("strong", 1)},
		},
		providers: map[string]ProviderSpec{"cheap": goodSpec("cheap"), "strong": goodSpec("strong")},
	})
	p, err := r.For(t.Context(), CallAssistant)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ModelID(); got != "m-cheap" {
		t.Fatalf("chat 应用自己池里的成员，实际 %q", got)
	}
}

// 什么都没配（既没有角色池也没有缺省池）→ 明确报错并带补齐指引。
func TestRouter_NothingConfigured(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{pools: map[CallRole][]PoolMember{}, providers: map[string]ProviderSpec{}})
	_, err := r.For(t.Context(), CallPlanner)
	if err == nil {
		t.Fatal("零池应报错")
	}
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("应保留 ErrNotConfigured 哨兵，实际 %v", err)
	}
	if !contains(err.Error(), "模型") {
		t.Errorf("错误应含补齐指引: %v", err)
	}
}

// 顺位是次序：前一顺位可用时不用下一顺位——备份账号不该分担日常负载。
func TestRouter_PrefersEarlierTier(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools: map[CallRole][]PoolMember{CallPlanner: {
			member("primary", 1), member("backup", 2),
		}},
		providers: map[string]ProviderSpec{"primary": goodSpec("primary"), "backup": goodSpec("backup")},
	})
	for i := 0; i < 8; i++ {
		p, err := r.For(t.Context(), CallPlanner)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.ModelID(); got != "m-primary" {
			t.Fatalf("第一顺位可用时应用它，实际 %q", got)
		}
	}
}

// 前一顺位整体不可用（停用、缺密钥）才顺延到下一顺位。
func TestRouter_SkipsUnusableTier(t *testing.T) {
	stopped := member("stopped", 1)
	stopped.Enabled = false
	noKey := member("nokey", 1)
	noKey.HasKey = false
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallExecutor: {stopped, noKey, member("backup", 2)}},
		providers: map[string]ProviderSpec{"stopped": goodSpec("stopped"), "nokey": goodSpec("nokey"), "backup": goodSpec("backup")},
	})
	p, err := r.For(t.Context(), CallExecutor)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ModelID(); got != "m-backup" {
		t.Fatalf("停用与缺密钥都应跳过，实际 %q", got)
	}
}

// 顺位内并行分担：同一顺位有多个成员时，选择要摊开而不是锁死第一个。
func TestRouter_SpreadsWithinTier(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools: map[CallRole][]PoolMember{CallExecutor: {
			member("a", 1), member("b", 1), member("c", 1),
		}},
		providers: map[string]ProviderSpec{"a": goodSpec("a"), "b": goodSpec("b"), "c": goodSpec("c")},
	})
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p, err := r.For(t.Context(), CallExecutor)
		if err != nil {
			t.Fatal(err)
		}
		seen[p.ModelID()] = true
	}
	if len(seen) < 2 {
		t.Fatalf("同一顺位里的成员应被摊开使用，实际只用到 %v", seen)
	}
}

// 同一顺位里按负载倾斜：占满名额的成员被跳过，先去用闲着的那个。
func TestRouter_PicksLeastLoadedWithinTier(t *testing.T) {
	busySpec := goodSpec("busy")
	busySpec.Concurrency = 2
	busy := member("busy", 1)
	busy.Concurrency = busySpec.Concurrency // 上限来自 provider 行，经池快照带过来
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallEvaluator: {busy, member("idle", 1)}},
		providers: map[string]ProviderSpec{"busy": busySpec, "idle": goodSpec("idle")},
	})
	// 先把两个成员都构造一次：账号身份要构造之后才学得到（选择时不解密密钥）。
	for i := 0; i < 32; i++ {
		if _, err := r.For(t.Context(), CallEvaluator); err != nil {
			t.Fatal(err)
		}
	}
	// 把 busy 的账号占满：它在同顺位里的负载高于 idle，选择应避开它。
	account := quotaIdentity(busySpec.BaseURL, busySpec.APIKey)
	hold, err := r.governor.quota.(*inflight).acquire(t.Context(), account, busySpec.Concurrency, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()

	p, err := r.For(t.Context(), CallEvaluator)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ModelID(); got != "m-idle" {
		t.Fatalf("同一顺位里应挑负载最低的成员，实际 %q", got)
	}
}

// 全部成员都不可用时照旧挑一个交给调用层等待，而不是报成配置错误——那会直接终结任务。
func TestRouter_AllUnusableStillPicksOne(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallMonitor: {member("only", 1)}},
		providers: map[string]ProviderSpec{"only": goodSpec("only")},
	})
	r.breakMember("only")
	if _, err := r.For(t.Context(), CallMonitor); err != nil {
		t.Fatalf("熔断期间仍要交出成员（由调用层等待恢复），实际 %v", err)
	}
}

// 全部成员都"不能选"（停用或缺密钥）才是配置错误。
func TestRouter_NoUsableMemberIsNotConfigured(t *testing.T) {
	off := member("off", 1)
	off.Enabled = false
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallDistill: {off}},
		providers: map[string]ProviderSpec{"off": goodSpec("off")},
	})
	_, err := r.For(t.Context(), CallDistill)
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("全部停用应是 ErrNotConfigured，实际 %v", err)
	}
}

// 部署方配置的重试次数原样生效：写 0 就是该类错误不重试，不被换成内置值（框架不内置退避表，
// 出厂值只在 config.yaml 的 llm.retry）。
func TestNewRouterWithOpts_HonorsZeroRetries(t *testing.T) {
	r := NewRouterWithOpts(&fakeRouterStore{pools: map[CallRole][]PoolMember{}, providers: map[string]ProviderSpec{}}, RetryOptions{})
	if r.retryOpts.MaxRetries429 != 0 || r.retryOpts.MaxRetries529 != 0 || r.retryOpts.MaxRetries5xx != 0 || r.retryOpts.MaxRetriesNet != 0 {
		t.Fatalf("重试次数被改写: %+v", r.retryOpts)
	}
}

// 账号在途上限按 provider 行声明，按账号归属生效：共用一把密钥的两个 provider 是同一份
// 额度，换了密钥的另一个 provider 不受约束。
func TestRouter_ConcurrencyIsEnforcedPerAccount(t *testing.T) {
	shared := goodSpec("a")
	shared.Concurrency = 1
	sibling := goodSpec("a2")
	sibling.APIKey = shared.APIKey // 同一服务地址、同一把密钥：同一个账号
	sibling.Concurrency = 1
	other := goodSpec("b") // 另一把密钥：另一个账号
	other.Concurrency = 1
	srv, _ := captureServer(t, openAIOK)
	shared.BaseURL, sibling.BaseURL, other.BaseURL = srv.URL, srv.URL, srv.URL
	r := newTestRouter(&fakeRouterStore{
		pools: map[CallRole][]PoolMember{
			CallPlanner:    {member("a", 1)},
			CallEvaluator:  {member("a2", 1)},
			CallCompaction: {member("b", 1)},
		},
		providers: map[string]ProviderSpec{"a": shared, "a2": sibling, "b": other},
	})
	hold, err := r.governor.quota.Acquire(t.Context(), quotaIdentity(shared.BaseURL, shared.APIKey), shared.Concurrency, false)
	require.NoError(t, err)
	defer hold()

	// 每次请求各有一份预算；只在假时钟里等名额，真实的回环请求留在外面。
	synctest.Test(t, func(t *testing.T) {
		for _, role := range []CallRole{CallPlanner, CallEvaluator} {
			ctx := giveUpCtx()
			p, err := r.For(ctx, role)
			require.NoError(t, err)
			start := time.Now()
			_, err = p.Complete(ctx, Request{})
			require.ErrorIs(t, err, ErrInflightBusy, "同账号的 %s 不应拿到名额", role)
			require.Equal(t, 80*time.Millisecond, time.Since(start), "%s 应有独立的排队预算", role)
		}
	})

	p, err := r.For(t.Context(), CallCompaction)
	require.NoError(t, err)
	resp, err := p.Complete(t.Context(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}})
	require.NoError(t, err, "另一个账号的调用应照常发出")
	require.Equal(t, "ok", resp.Content)
}

// 对话侧没有外层重认领循环：两种「本可以等一等」的情况——账号的在途名额已满、上游处于
// 额度窗口——都不等，立即交还。等下去（名额排满时至多排掉预算的一半、额度窗口内至多
// 一分钟）只会把一句清楚的原因拖成连接超时。
func TestRouter_FailFastReturnsInsteadOfWaiting(t *testing.T) {
	spec := goodSpec("a")
	spec.Concurrency = 1
	r := NewRouterWithOpts(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallAssistant: {member("a", 1)}},
		providers: map[string]ProviderSpec{"a": spec},
	}, RetryOptions{})
	r.FailFast()
	account := quotaIdentity(spec.BaseURL, spec.APIKey)
	ctx, cancel := withBudget(10 * time.Second) // 预算很宽：要等的话等得到超时
	defer cancel()
	p, err := r.For(ctx, CallAssistant)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("名额已满", func(t *testing.T) {
		hold, err := r.governor.quota.(*inflight).acquire(ctx, account, spec.Concurrency, false)
		if err != nil {
			t.Fatal(err)
		}
		defer hold()

		start := time.Now()
		_, err = p.Complete(ctx, Request{})
		if !errors.Is(err, ErrInflightBusy) {
			t.Fatalf("应因排不到在途名额而交还，实际 %v", err)
		}
		if waited := time.Since(start); waited >= 2*time.Second {
			t.Fatalf("不应为名额排队，实际等了 %v", waited)
		}
	})

	t.Run("额度窗口", func(t *testing.T) {
		r.governor.cooldown.open(account, time.Now().Add(time.Hour), quotaError(time.Hour), time.Now())

		start := time.Now()
		_, err := p.Complete(ctx, Request{})
		assertNeverSent(t, err)
		if waited := time.Since(start); waited >= 2*time.Second {
			t.Fatalf("不应在额度窗口内等候，实际等了 %v", waited)
		}
	})
}

// countingStore 数 provider spec 被解析过的次数：Router 每构造一次实例，就解析一次 spec
// （池快照每次调用都读，那是廉价的缓存读，不代表构造）。
type countingStore struct {
	fakeRouterStore
	specs atomic.Int32
}

func (s *countingStore) GetProviderSpec(ctx context.Context, code string) (ProviderSpec, error) {
	s.specs.Add(1)
	return s.fakeRouterStore.GetProviderSpec(ctx, code)
}

// gatedStore 把第一次解析 spec 停在「配置已经读完」的地方直到放行，用来让一次构造正好跨越
// 一次作废。
type gatedStore struct {
	countingStore
	read    chan struct{}
	proceed chan struct{}
}

func (s *gatedStore) GetProviderSpec(ctx context.Context, code string) (ProviderSpec, error) {
	spec, err := s.countingStore.GetProviderSpec(ctx, code)
	if s.specs.Load() == 1 {
		close(s.read)
		<-s.proceed
	}
	return spec, err
}

// 池的成员变了，下一次 For 就按新成员构造（库存的是实例，不是「这次该用谁」）；改的是
// 同一个 provider 的连接参数时，只有作废才重建——那是 InvalidateAll 的职责，TTL 兜底。
func TestRouter_PoolChangeTakesEffectInvalidateRebuildsSpec(t *testing.T) {
	s := &countingStore{fakeRouterStore: fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallPlanner: {member("p", 1)}},
		providers: map[string]ProviderSpec{"p": goodSpec("p"), "q": goodSpec("q")},
	}}
	r := newTestRouter(s)
	ctx := t.Context()

	cached, err := r.For(ctx, CallPlanner)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := r.For(ctx, CallPlanner); err != nil || innerProvider(again) != innerProvider(cached) {
		t.Fatalf("同一个成员应交出缓存里的同一个实例，实际 %v, %v", again, err)
	}

	// 换成另一个成员：选择每次都按当前池现算，下一次调用即是新成员。
	s.pools[CallPlanner] = []PoolMember{member("q", 1)}
	if p, err := r.For(ctx, CallPlanner); err != nil || p.ModelID() != "m-q" {
		t.Fatalf("池变了就该换成员，实际 %v, %v", p, err)
	}

	// 改的是同一个 provider 的连接参数：实例还缓存着，作废之后才重建。
	updated := goodSpec("q")
	updated.Model = "m-q-v2"
	s.providers["q"] = updated
	if p, err := r.For(ctx, CallPlanner); err != nil || p.ModelID() != "m-q" {
		t.Fatalf("不作废时仍是缓存里的旧实例，实际 %v, %v", p, err)
	}
	r.InvalidateAll()
	if p, err := r.For(ctx, CallPlanner); err != nil || p.ModelID() != "m-q-v2" {
		t.Fatalf("作废后应按新配置构造，实际 %v, %v", p, err)
	}
	if got := s.specs.Load(); got != 3 {
		t.Fatalf("应构造三次（p、换成 q、作废后的 q），实际 %d 次", got)
	}
}

// 没经作废的变更（绕过写路径直接改库）由缓存的有效期兜底：有效期（出厂 30 秒）之内沿用
// 已构造的实例，过了那一刻，下一次调用按当前配置重建。这也是模型配置变更生效时间的上界。
func TestRouter_CachedInstanceExpiresAfterTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &countingStore{fakeRouterStore: fakeRouterStore{
			pools:     map[CallRole][]PoolMember{CallPlanner: {member("p", 1)}},
			providers: map[string]ProviderSpec{"p": goodSpec("p")},
		}}
		r := newTestRouter(s)
		first, err := r.For(context.Background(), CallPlanner) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.NoError(t, err)

		updated := goodSpec("p")
		updated.Model = "m-p-v2"
		s.providers["p"] = updated // 没有人调 InvalidateAll

		synctest.Sleep(providerCacheTTL - time.Nanosecond)
		p, err := r.For(context.Background(), CallPlanner) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.NoError(t, err)
		assert.Same(t, innerProvider(first), innerProvider(p), "有效期之内仍是缓存里的实例")
		assert.EqualValues(t, 1, s.specs.Load())

		synctest.Sleep(time.Nanosecond)
		p, err = r.For(context.Background(), CallPlanner) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.NoError(t, err)
		assert.Equal(t, "m-p-v2", p.ModelID(), "过了有效期按当前配置重建")
		assert.EqualValues(t, 2, s.specs.Load())
	})
}

// 一次构造跨越了作废：它读到的是作废前的配置，结果不进缓存——进了就要再活一个 TTL，这次
// 变更对该成员就不是立即生效。这一次调用照用它的结果：它开始于作废之前。
func TestRouter_ConstructionSpanningInvalidationIsNotCached(t *testing.T) {
	s := &gatedStore{countingStore: countingStore{fakeRouterStore: fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallPlanner: {member("old", 1)}},
		providers: map[string]ProviderSpec{"old": goodSpec("old"), "new": goodSpec("new")},
	}}, read: make(chan struct{}), proceed: make(chan struct{})}
	r := newTestRouter(s)
	ctx := t.Context()

	type outcome struct {
		p   Provider
		err error
	}
	first := make(chan outcome, 1)
	go func() {
		p, err := r.For(ctx, CallPlanner)
		first <- outcome{p, err}
	}()

	<-s.read // 构造已读完池（读到的是 old），停在回填缓存之前
	s.pools[CallPlanner] = []PoolMember{member("new", 1)}
	r.InvalidateAll()
	close(s.proceed)

	got := <-first
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.p.ModelID() != "m-old" {
		t.Fatalf("这一次调用开始于作废之前，应照用作废前读到的配置，实际 %q", got.p.ModelID())
	}

	next, err := r.For(ctx, CallPlanner)
	if err != nil {
		t.Fatal(err)
	}
	if next.ModelID() != "m-new" {
		t.Fatalf("跨越作废的构造不进缓存，下一次 For 应按新配置构造，实际 %q", next.ModelID())
	}
	if again, err := r.For(ctx, CallPlanner); err != nil || innerProvider(again) != innerProvider(next) {
		t.Fatalf("作废之后的构造应照常进缓存，实际 %v, %v", again, err)
	}
	if got := s.specs.Load(); got != 2 {
		t.Fatalf("除跨越作废的那一次外，新旧配置各只构造一次，实际构造了 %d 次", got)
	}
}

// 作废与构造并发：InvalidateAll 是收到失效通知时在总线的订阅 goroutine 里调的，随时可能与
// 任何一次 For 重叠。
func TestRouter_ForAndInvalidateAllAreSafeConcurrently(t *testing.T) {
	s := &countingStore{fakeRouterStore: fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallPlanner: {member("a", 1)}},
		providers: map[string]ProviderSpec{"a": goodSpec("a")},
	}}
	r := newTestRouter(s)
	ctx := t.Context()

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if _, err := r.For(ctx, CallPlanner); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	for j := 0; j < 100; j++ {
		r.InvalidateAll()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// Router 给选中的成员标上 spec 里的事实（单次输出上限、上下文窗口），且标在全部装饰之外：
// 运行时的收尾据此请求输出预算、历史预算据此定基准，包在中间的任何装饰都不该把它们挡住。
func TestRouter_TagsProviderWithMemberFacts(t *testing.T) {
	spec := goodSpec("p")
	spec.MaxTokens = 65536
	spec.ContextWindow = 200000
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallExecutor: {member("p", 1)}},
		providers: map[string]ProviderSpec{"p": spec},
	})
	r.SetProviderWrapper(func(p Provider) Provider {
		return InstrumentProvider(WithDynamicCallTimeout(p, time.Minute, func(context.Context) time.Duration { return time.Minute }), nil)
	})
	prov, err := r.For(t.Context(), CallExecutor)
	if err != nil {
		t.Fatal(err)
	}
	if got := OutputLimitOf(prov); got != 65536 {
		t.Fatalf("OutputLimitOf = %d，应为 spec 的 MaxTokens", got)
	}
	if got := ContextWindowOf(prov); got != 200000 {
		t.Fatalf("ContextWindowOf = %d，应为 spec 的 ContextWindow", got)
	}
	if got := OutputLimitOf(providerFuncs{}); got != 0 {
		t.Fatalf("没标上限的 provider 应返回 0，实际 %d", got)
	}
	if got := ContextWindowOf(providerFuncs{}); got != 0 {
		t.Fatalf("没标窗口的 provider 应返回 0，实际 %d", got)
	}
}

// 就绪检查逐个角色看：任一角色既没自己的池、也没有缺省池可落，就报未就绪。
func TestRouter_Ready(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallDefault: {member("glm", 1)}},
		providers: map[string]ProviderSpec{"glm": goodSpec("glm")},
	})
	if err := r.Ready(t.Context()); err != nil {
		t.Fatalf("只配缺省池即应就绪: %v", err)
	}

	all := make(map[CallRole][]PoolMember, len(CallRoles))
	for _, role := range CallRoles {
		all[role] = []PoolMember{member("p", 1)}
	}
	r = newTestRouter(&fakeRouterStore{
		pools:     all,
		providers: map[string]ProviderSpec{"p": goodSpec("p")},
	})
	if err := r.Ready(t.Context()); err != nil {
		t.Fatalf("角色都配齐时应就绪: %v", err)
	}

	r = newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallAssistant: {member("p", 1)}},
		providers: map[string]ProviderSpec{"p": goodSpec("p")},
	})
	if err := r.Ready(t.Context()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("有角色解析不到成员时应未就绪，实际 %v", err)
	}
}

// 成员报配置错误时：熔断它，并把错误改成「换成员就能继续」的形状。
func TestMemberProvider_BreaksMemberAndRewritesError(t *testing.T) {
	spec := goodSpec("bad")
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallExecutor: {member("bad", 1), member("good", 2)}},
		providers: map[string]ProviderSpec{"bad": spec, "good": goodSpec("good")},
	})
	p, err := r.For(t.Context(), CallExecutor)
	if err != nil {
		t.Fatal(err)
	}
	mp, ok := p.(*memberProvider)
	if !ok {
		t.Fatalf("For 应交出带成员身份的 provider，实际 %T", p)
	}
	configErr := fmt.Errorf("401 未授权：请检查密钥: %w", &HTTPError{Code: 401})

	got := mp.screen(t.Context(), configErr)
	if !errors.Is(got, ErrMemberBroken) {
		t.Fatalf("池里还有别的成员时应交还成员故障，实际 %v", got)
	}
	if IsConfigError(got) {
		t.Fatal("改写后的错误不能再被 IsConfigError 认出来——那会让调用方按配置错误终结任务")
	}
	if Classify(got) != ClassMemberBroken {
		t.Fatalf("应分类为 ClassMemberBroken，实际 %v", Classify(got))
	}
	if !IsTransient(got) {
		t.Fatal("成员故障对调用方是瞬时的：这一轮交还、下一轮换成员")
	}
	if strings.Contains(got.Error(), "") == false || !contains(got.Error(), "401") {
		t.Fatalf("上游原文应留在消息里供人排查，实际 %q", got.Error())
	}
	if !r.brokenUntil("bad", time.Now()) {
		t.Fatal("配置错误应熔断该成员")
	}
}

// 池里只剩它时原样交出原错误：那确实是这个部署配错了，调用方该按配置错误终结任务。
// （单 provider 部署的行为与没有模型池时一致。）
func TestMemberProvider_SingleMemberKeepsConfigError(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallExecutor: {member("only", 1)}},
		providers: map[string]ProviderSpec{"only": goodSpec("only")},
	})
	p, err := r.For(t.Context(), CallExecutor)
	if err != nil {
		t.Fatal(err)
	}
	mp := p.(*memberProvider)
	configErr := fmt.Errorf("404 模型不存在: %w", &HTTPError{Code: 404})

	got := mp.screen(t.Context(), configErr)
	if errors.Is(got, ErrMemberBroken) {
		t.Fatalf("池里只剩它时不该改写成成员故障，实际 %v", got)
	}
	if !IsConfigError(got) || Classify(got) != ClassOther {
		t.Fatalf("原错误应原样交出（IsConfigError 仍为真、分类不变），实际 %v / %v", IsConfigError(got), Classify(got))
	}
}

// refusingStore 让点名的成员像真实存储那样报「已停用」「不存在」。
type refusingStore struct {
	fakeRouterStore
	refuse map[string]error
}

func (f *refusingStore) GetProviderSpec(ctx context.Context, code string) (ProviderSpec, error) {
	if err, ok := f.refuse[code]; ok {
		return ProviderSpec{}, err
	}
	return f.fakeRouterStore.GetProviderSpec(ctx, code)
}

// 点名要的成员：不看池、不比顺位，交出的就是它（不在池里的也能点名——池是缺省的排班，不是许可
// 名单）。它报配置错误时照样熔断，但不改写成「下一轮换人」：点名要的就是它，没有别的成员可换。
// 它用不了（停用、缺密钥、不存在）时报错，不换成池里的别人。
func TestRouter_ForMember(t *testing.T) {
	store := &refusingStore{
		fakeRouterStore: fakeRouterStore{
			pools:     map[CallRole][]PoolMember{CallAssistant: {member("pool", 1)}, CallDefault: {member("d", 1)}},
			providers: map[string]ProviderSpec{"pool": goodSpec("pool"), "d": goodSpec("d"), "pick": goodSpec("pick")},
		},
		refuse: map[string]error{
			"off":  fmt.Errorf("%w: provider %q 已停用", ErrNotConfigured, "off"),
			"gone": errors.New("provider \"gone\" not found"),
		},
	}
	r := newTestRouter(store)
	p, err := r.ForMember(t.Context(), CallAssistant, "pick")
	if err != nil {
		t.Fatal(err)
	}
	mp, ok := p.(*memberProvider)
	if !ok || mp.code != "pick" || p.ModelID() != "m-pick" {
		t.Fatalf("ForMember 应交出点名的那名成员，实际 %+v", p)
	}
	configErr := fmt.Errorf("401 未授权: %w", &HTTPError{Code: 401})
	if got := mp.screen(t.Context(), configErr); errors.Is(got, ErrMemberBroken) || !IsConfigError(got) {
		t.Fatalf("点名的成员报配置错误应原样交出（不改写成换成员），实际 %v", got)
	}
	if !r.brokenUntil("pick", time.Now()) {
		t.Fatal("配置错误应熔断点名的成员")
	}

	if _, err := r.ForMember(t.Context(), CallAssistant, "off"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("点名的成员已停用应报未配置，实际 %v", err)
	}
	if _, err := r.ForMember(t.Context(), CallAssistant, "gone"); err == nil {
		t.Fatal("点名的成员不存在应报错，不换成池里的别人")
	}
	if _, err := r.ForMember(t.Context(), CallAssistant, "pool"); err != nil {
		t.Fatalf("池里的成员也能点名: %v", err)
	}
}

// 缺省时谁来答：顺位最小的、有人用得了的那一档，整档交出（同档之间按负载分担，谁接这一次
// 每次可能不同）。角色没配自己的池时是缺省池的那一档；一档都没有时交回空。
func TestRouter_LeadTier(t *testing.T) {
	disabled := member("off", 1)
	disabled.Enabled = false
	r := newTestRouter(&fakeRouterStore{
		pools: map[CallRole][]PoolMember{
			CallAssistant: {disabled, member("a", 2), member("b", 2), member("c", 3)},
			CallDefault:   {member("d", 1)},
		},
		providers: map[string]ProviderSpec{"a": goodSpec("a"), "b": goodSpec("b"), "d": goodSpec("d")},
	})
	lead, err := r.LeadTier(t.Context(), CallAssistant)
	if err != nil || len(lead) != 2 || lead[0].Code != "a" || lead[1].Code != "b" {
		t.Fatalf("助手缺省的第一档应是 a、b（停用的 off 出局），实际 %+v（错误 %v）", lead, err)
	}
	if lead, err = r.LeadTier(t.Context(), CallPlanner); err != nil || len(lead) != 1 || lead[0].Code != "d" {
		t.Fatalf("没配自己池的角色应是缺省池的那一档，实际 %+v（错误 %v）", lead, err)
	}

	empty := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallAssistant: {disabled}},
		providers: map[string]ProviderSpec{},
	})
	if lead, err = empty.LeadTier(t.Context(), CallAssistant); err != nil || len(lead) != 0 {
		t.Fatalf("一档都没有应交回空，实际 %+v（错误 %v）", lead, err)
	}
}

// 非配置错误（限流、网络）不熔断：换成员只是把同一件事换个地方做。
func TestMemberProvider_DoesNotBreakOnTransientErrors(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallExecutor: {member("a", 1), member("b", 2)}},
		providers: map[string]ProviderSpec{"a": goodSpec("a"), "b": goodSpec("b")},
	})
	p, err := r.For(t.Context(), CallExecutor)
	if err != nil {
		t.Fatal(err)
	}
	mp := p.(*memberProvider)
	transient := fmt.Errorf("429 too many requests: %w", &HTTPError{Code: 429})

	if got := mp.screen(t.Context(), transient); errors.Is(got, ErrMemberBroken) || Classify(got) != Class429 {
		t.Fatalf("瞬时错误应原样交出（分类不变），实际 %v / %v", got, Classify(got))
	}
	if r.brokenUntil("a", time.Now()) {
		t.Fatal("瞬时错误不该熔断成员")
	}
}

// 熔断后选择跳过它；熔断登记在配置变更（InvalidateAll）时清空——人可能正是去改配置了。
func TestRouter_BreakerSkipsMemberAndClearsOnInvalidate(t *testing.T) {
	r := newTestRouter(&fakeRouterStore{
		pools:     map[CallRole][]PoolMember{CallExecutor: {member("a", 1), member("b", 1)}},
		providers: map[string]ProviderSpec{"a": goodSpec("a"), "b": goodSpec("b")},
	})
	r.breakMember("a")
	for i := 0; i < 20; i++ {
		p, err := r.For(t.Context(), CallExecutor)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.ModelID(); got != "m-b" {
			t.Fatalf("熔断中的成员应被跳过，实际 %q", got)
		}
	}
	r.InvalidateAll()
	if r.brokenUntil("a", time.Now()) {
		t.Fatal("配置变更应清空熔断登记")
	}
}

// innerProvider 取 memberProvider 里那个已构造的 provider 实例：For 每次都交出一层新的
// 成员包装（它带着这次的角色），缓存的是里面那个实例。
func innerProvider(p Provider) Provider {
	if mp, ok := p.(*memberProvider); ok {
		return mp.Provider
	}
	return p
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
