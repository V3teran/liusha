// Package llm 是模型接入的框架层：按调用者角色从模型池里选一名成员，交给调用方一份已构造、
// 带重试与账户节律治理的 Provider。框架层自包含：它只认「已解析」的连接参数，密钥解密与库表
// 都在业务侧（internal/llmconfig / internal/llmstore）经 RouterStore 注入。
//
// 模型池：每个角色（见 spec.go 的 CallRole）一张有序成员表。顺位是同一角色内的次序，小的先用；
// 同一顺位之间并行分担负载。顺位只在「前一顺位整体不可用」时才顺延——停用、缺密钥、已熔断、
// 账号处于额度窗口；「忙」不算不可用，忙就排队：排队比换到备份账号、再把这一轮从头重做便宜。
package llm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// providerCacheTTL 是已构造 Provider 实例的缓存有效期，也是模型配置变更生效时间的上界。
// 实例把密钥、模型、服务地址烤在里面：读路径（llmstore）的缓存在写入后即刻失效，已构造的
// 实例不会——持有 Router 的组件在模型配置变更时调 InvalidateAll 丢掉它们；没经它作废的
// 变更（绕过写路径直接改库）由这个 TTL 兜底。
//
// 只缓存实例，不缓存「这次该用哪个成员」：选成员每次调用现算，缓存了就锁死同一成员，
// 同顺位之间的负载均衡等于没做。
const providerCacheTTL = 30 * time.Second

// memberBrokenFor 是一名成员被判为「配置错误」后的熔断时长。配置错误不会自己好（密钥错、
// 模型名错），但人可能正在改——模型配置一改（InvalidateAll）立即清空，这个时长只是兜底。
const memberBrokenFor = 5 * time.Minute

// loadEpsilon 是负载比较的容差：比值相同即视为并列，随机取一个把并发调用摊开。
const loadEpsilon = 1e-9

// ErrMemberBroken 标记这次调用选中的成员报配置错误（密钥、权限、模型名），而同角色还有别的
// 可用成员。它不是对这一步的判决：这一轮交还，下一轮换一名成员即可。
var ErrMemberBroken = errors.New("模型成员不可用")

// cachedProvider 是已构造实例的缓存条目（实例 + 构造时刻 + 随成员走的两个事实）。
type cachedProvider struct {
	p             Provider
	builtAt       time.Time
	outputLimit   int
	contextWindow int
}

// Router 按调用者角色选成员并交出 Provider，内部缓存已构造实例（线程安全）。模型配置变更时经
// InvalidateAll 作废它们，此后按新配置构造；条目另有 providerCacheTTL 的有效期。
type Router struct {
	store     RouterStore
	pool      *ClientPool
	retryOpts RetryOptions
	// governor 是账户级的节律治理（额度窗口的冷却、在途名额的上限）。额度与并发都是账户级的
	// 状态，同一账户的所有 provider、所有角色、所有调用方共用一份；挂在 Router 上是因为已构造
	// 的 Provider 实例会定期重建。
	governor *governor
	// providerWrapper 可选装饰钩子：build() 产出 Provider 后包一层（埋点/限流等）。
	// 在首次 For() 之前设置；并发不安全。
	providerWrapper func(Provider) Provider
	mu              sync.Mutex
	cached          map[string]cachedProvider // provider code → 已构造实例
	// accounts 是 provider code → 账号标识，构造时学到。账号要明文密钥才算得出来（见 quotaIdentity），
	// 所以在构造之后才有；它的用途只有一个：选择成员时跳过已知处于额度窗口的账号、估算各成员的负载。
	accounts map[string]string
	// broken 是 provider code → 熔断截止时刻。配置错误就地熔断，逐次尝试会白烧调用方的预算。
	broken map[string]time.Time
	// invalidations 是缓存被整体作废的次数：一次构造若跨越了作废，它读到的可能是作废前的
	// 配置，结果不进缓存（见 cachedOrBuild）。调用方持锁。
	invalidations uint64
}

// NewRouterWithOpts 构造 Router，按 opts 原样执行重试（次数为 0 即该类错误不重试）。
// 部署方的重试策略来自配置 llm.retry，不在这里补值。
func NewRouterWithOpts(store RouterStore, opts RetryOptions) *Router {
	return &Router{
		store:     store,
		pool:      NewClientPool(),
		retryOpts: opts,
		governor:  &governor{cooldown: newCooldown(), quota: NewProcessQuota()},
		cached:    make(map[string]cachedProvider),
		accounts:  make(map[string]string),
		broken:    make(map[string]time.Time),
	}
}

// For 为这次调用选一名成员，交出它的 Provider。角色没有配自己的池时用缺省池。
//
// 一次运行里多次调用请用一个 Provider：同一轮固定模型不中途换（扩展思考块与推理项必须回传给
// 签发它的那一个模型）。
func (r *Router) For(ctx context.Context, role CallRole) (Provider, error) {
	members, err := r.members(ctx, role)
	if err != nil {
		return nil, err
	}
	m, err := r.pick(members)
	if err != nil {
		return nil, err
	}
	cp, err := r.cachedOrBuild(ctx, m.Code)
	if err != nil {
		return nil, err
	}
	return &memberProvider{
		Provider:      cp.p,
		code:          m.Code,
		role:          role,
		router:        r,
		outputLimit:   cp.outputLimit,
		contextWindow: cp.contextWindow,
	}, nil
}

// ForMember 交出点名要的那名成员给这个角色用：不看模型池、不比顺位——会话给助手另选了模型时
// 走这里。它得用得了（存在、启用、有密钥），否则报错：选它的人要看到「这个模型现在用不了」，
// 而不是悄悄换成池里的别人。
func (r *Router) ForMember(ctx context.Context, role CallRole, code string) (Provider, error) {
	cp, err := r.cachedOrBuild(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("provider/router: 指定给角色 %q 的成员不可用: %w", role, err)
	}
	return &memberProvider{
		Provider:      cp.p,
		code:          code,
		role:          role,
		router:        r,
		outputLimit:   cp.outputLimit,
		contextWindow: cp.contextWindow,
		pinned:        true,
	}, nil
}

// LeadTier 是这个角色没人另选时接活的那一档成员：顺位最小的、有人用得了的那一档，整档交出——
// 同档之间按负载分担，谁接这一次每次可能不同。只给人看「缺省是谁」，不是一次选择：选人仍走 For。
// 一档都没有（角色没配、或都停用缺密钥）时交回空。
func (r *Router) LeadTier(ctx context.Context, role CallRole) ([]PoolMember, error) {
	members, err := r.configuredMembers(ctx, role)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, tier := range tiers(members) {
		if ready, _ := r.triage(tier, now); len(ready) > 0 {
			return ready, nil
		}
	}
	return nil, nil
}

// Ready 报告每个角色当前都能选到成员（下发边界的前置检查）。只解析、不调用：停用与缺密钥
// 在这里就判得出来，构造与解密一个都不做。
func (r *Router) Ready(ctx context.Context) error {
	for _, role := range CallRoles {
		members, err := r.members(ctx, role)
		if err != nil {
			return err
		}
		if _, err := r.pick(members); err != nil {
			return err
		}
	}
	return nil
}

// InvalidateAll 作废全部已构造的实例与熔断登记，下一次 For 按当前配置重新构造。模型配置
// （provider、模型池）变更后调用。已经发出去的请求不受影响——它们用的是作废前构造的实例。
func (r *Router) InvalidateAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropCached()
}

// dropCached 作废全部已构造的实例、学到的账号与熔断登记。调用方持锁。
func (r *Router) dropCached() {
	r.cached = make(map[string]cachedProvider)
	r.accounts = make(map[string]string)
	r.broken = make(map[string]time.Time)
	r.invalidations++
}

// configuredMembers 取角色自己的池，没有则落缺省池。两者都没配置时展示为空，实际调用才报错。
func (r *Router) configuredMembers(ctx context.Context, role CallRole) ([]PoolMember, error) {
	pools, err := r.store.Pools(ctx)
	if err != nil {
		return nil, fmt.Errorf("provider/router: 读取模型池: %w", err)
	}
	if m := pools[role]; len(m) > 0 {
		return m, nil
	}
	return pools[CallDefault], nil
}

func (r *Router) members(ctx context.Context, role CallRole) ([]PoolMember, error) {
	m, err := r.configuredMembers(ctx, role)
	if err != nil || len(m) > 0 {
		return m, err
	}
	return nil, fmt.Errorf(
		"provider/router: 角色 %q 没有可用的模型（既没配自己的池，也没配缺省池）——"+
			"请在「模型」页接入 provider 并为它配置模型池: %w", role, ErrNotConfigured)
}

// pick 按顺位挑一名成员：同顺位内取负载最低者（在途数 ÷ 该行声明的并发上限），平局随机；
// 前一顺位全体不可用时才看下一顺位。
//
// 「不可用」是配置或账号状态，不是负载：停用、缺密钥、已熔断、账号处于额度窗口。都不可用
// 时仍挑一名（熔断最早到期的那名）交给调用层的等待与探测——把「模型暂时都不可用」报成配置
// 错误会直接终结任务。
func (r *Router) pick(members []PoolMember) (PoolMember, error) {
	now := time.Now()
	var waiting []PoolMember
	for _, tier := range tiers(members) {
		ready, tierWaiting := r.triage(tier, now)
		if len(ready) > 0 {
			return r.leastLoaded(ready), nil
		}
		waiting = append(waiting, tierWaiting...)
	}
	if len(waiting) > 0 {
		return r.soonest(waiting, now), nil
	}
	return PoolMember{}, fmt.Errorf(
		"provider/router: 模型池里没有可用的成员（成员都已停用或缺密钥）——请在「模型」页检查: %w",
		ErrNotConfigured)
}

// triage 把一档成员分成现在就能接活的与要等的。「不可用」是配置或账号状态，不是负载：停用与
// 缺密钥直接出局；已熔断、账号处于额度窗口里的留作后备——全都不可用时仍交一名给调用层的
// 等待与探测。
func (r *Router) triage(tier []PoolMember, now time.Time) (ready, waiting []PoolMember) {
	ready = make([]PoolMember, 0, len(tier))
	for _, m := range tier {
		switch {
		case !m.Enabled || !m.HasKey:
		case r.brokenUntil(m.Code, now):
			waiting = append(waiting, m)
		case r.inQuotaWindow(m.Code, now):
			waiting = append(waiting, m)
		default:
			ready = append(ready, m)
		}
	}
	return ready, waiting
}

// tiers 把成员按顺位分组，顺位小的在前；组内保持传入次序。
func tiers(members []PoolMember) [][]PoolMember {
	out := make([][]PoolMember, 0, len(members))
	for _, m := range members {
		last := len(out) - 1
		if last >= 0 && out[last][0].Tier == m.Tier {
			out[last] = append(out[last], m)
			continue
		}
		out = append(out, []PoolMember{m})
	}
	return out
}

// leastLoaded 取负载最低的成员，并列时随机取一个：并发调用若都按固定次序取，同一瞬间的
// 若干次调用会全部压在同一名成员上。
func (r *Router) leastLoaded(members []PoolMember) PoolMember {
	best := math.Inf(1)
	var tied []PoolMember
	for _, m := range members {
		score := r.loadScore(m)
		switch {
		case score < best-loadEpsilon:
			best, tied = score, []PoolMember{m}
		case score < best+loadEpsilon:
			tied = append(tied, m)
		}
	}
	if len(tied) == 1 {
		return tied[0]
	}
	// #nosec G404 -- 并列成员之间随机取一个只为把并发调用摊开，与安全无关。
	return tied[rand.IntN(len(tied))]
}

// loadScore 是一名成员的负载：在途数 ÷ 它声明的并发上限。上限 0（不限）记作 0——这个账号
// 不会因为我们自己排满而排队，优先用它。
func (r *Router) loadScore(m PoolMember) float64 {
	if m.Concurrency <= 0 {
		return 0
	}
	account := r.accountOf(m.Code)
	if account == "" {
		return 0 // 还没构造过，不知道它属于哪个账号：当作空闲，构造之后才学得到
	}
	return float64(r.governor.quota.Load(context.Background(), account)) / float64(m.Concurrency)
}

// soonest 在全不可用时挑一名：熔断最早到期（最可能已经恢复）的那一个。
func (r *Router) soonest(members []PoolMember, now time.Time) PoolMember {
	out := members[0]
	bestUntil := r.until(out.Code, now)
	for _, m := range members[1:] {
		if until := r.until(m.Code, now); until.Before(bestUntil) {
			out, bestUntil = m, until
		}
	}
	return out
}

// until 是一名成员最早可能恢复的时刻：熔断截止与账号额度窗口取较晚的那个；都没有则零值。
func (r *Router) until(code string, now time.Time) time.Time {
	until := r.brokenDeadline(code)
	if w := r.governor.cooldown.until(r.accountOf(code), now); w.After(until) {
		until = w
	}
	return until
}

// brokenUntil 报告成员是否正在熔断期。
func (r *Router) brokenUntil(code string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.broken[code]
	return ok && now.Before(until)
}

// brokenDeadline 返回熔断截止时刻（没有则零值）。
func (r *Router) brokenDeadline(code string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.broken[code]
}

// breakMember 熔断一名成员（配置错误）。
func (r *Router) breakMember(code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.broken[code] = time.Now().Add(memberBrokenFor)
}

// accountOf 返回一名成员所属的账号标识（还没构造过时为空）。
func (r *Router) accountOf(code string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accounts[code]
}

// inQuotaWindow 报告成员的账号是否正处于上游告知的额度窗口。未知账号按可用处理。
func (r *Router) inQuotaWindow(code string, now time.Time) bool {
	account := r.accountOf(code)
	return account != "" && r.governor.cooldown.inWindow(account, now)
}

// hasUsableOther 报告同一角色里是否还有别的可用成员（没有被熔断的）。用完不复活：熔断过的
// 那个不参与判断，否则「刚坏的那名」会一直把错误改写成瞬时，换不了成员。
func (r *Router) hasUsableOther(ctx context.Context, role CallRole, code string) bool {
	members, err := r.members(ctx, role)
	if err != nil {
		return false
	}
	now := time.Now()
	for _, m := range members {
		if m.Code == code || !m.Enabled || !m.HasKey {
			continue
		}
		if !r.brokenUntil(m.Code, now) {
			return true
		}
	}
	return false
}

// cachedOrBuild 取已构造的实例，没有则按当前配置构造并缓存。
func (r *Router) cachedOrBuild(ctx context.Context, code string) (cachedProvider, error) {
	r.mu.Lock()
	if e, ok := r.cached[code]; ok && time.Since(e.builtAt) < providerCacheTTL {
		r.mu.Unlock()
		return e, nil
	}
	seen := r.invalidations
	r.mu.Unlock()

	cp, err := r.build(ctx, code)
	if err != nil {
		return cachedProvider{}, err
	}

	r.mu.Lock()
	// 构造期间缓存被作废过：这次读到的可能是作废前的配置，结果不进缓存——进了就要再活一个
	// TTL，这次变更对这名成员就不是立即生效。这一次调用照用它的结果：它开始于作废之前，
	// 与已经发出去的请求同样不受影响。
	if r.invalidations == seen {
		r.cached[code] = cp
	}
	r.mu.Unlock()
	return cp, nil
}

// build 按 provider code 构造实例：解析连接参数（解密密钥）、构造 client、包上重试与埋点。
func (r *Router) build(ctx context.Context, code string) (cachedProvider, error) {
	spec, err := r.store.GetProviderSpec(ctx, code)
	if err != nil {
		return cachedProvider{}, fmt.Errorf("provider/router: provider %q 不可用: %w", code, err)
	}
	g, err := BuildGeneratorWithKey(ctx, spec, r.pool)
	if err != nil {
		return cachedProvider{}, fmt.Errorf("provider/router: provider %q 无法构造 client: %w", code, err)
	}
	account := quotaIdentity(spec.BaseURL, spec.APIKey)
	prov := WithRetry(NewProvider(g), r.retryOpts, r.governor, account, spec.Concurrency)
	if r.providerWrapper != nil {
		prov = r.providerWrapper(prov)
	}
	r.mu.Lock()
	r.accounts[code] = account
	r.mu.Unlock()
	return cachedProvider{
		p:             prov,
		builtAt:       time.Now(),
		outputLimit:   spec.MaxTokens,
		contextWindow: spec.ContextWindow,
	}, nil
}

// OutputLimiter 是能报告自己单次输出上限的 Provider：Router 给选中的成员标上 spec 里的值
// （provider 配置的「单次最大输出」）。运行时的收尾据此请求输出预算——低于它，收尾会比常规
// 调用更容易被截断。
type OutputLimiter interface {
	OutputLimit() int
}

// OutputLimitOf 取 provider 的单次输出上限（token 数）；没标的返回 0。
func OutputLimitOf(p Provider) int {
	l, ok := p.(OutputLimiter)
	if !ok {
		return 0
	}
	return l.OutputLimit()
}

// ContextWindower 是能报告自己上下文窗口的 Provider：历史预算的基准（比例 × 窗口）。它随成员
// 走——同一个角色不同成员的窗口可能差很多，预算必须按这次真正调用的那个模型算。
type ContextWindower interface {
	ContextWindow() int
}

// ContextWindowOf 取 provider 的上下文窗口（token 数）；没标的返回 0（消费方回退内置兜底）。
func ContextWindowOf(p Provider) int {
	w, ok := p.(ContextWindower)
	if !ok {
		return 0
	}
	return w.ContextWindow()
}

// SetProviderWrapper 注入 Provider 装饰钩子（埋点/限流等），在首次 For() 之前调用。
// 包裹点在 retry 之外——记录「调用方视角」的调用。
func (r *Router) SetProviderWrapper(fn func(Provider) Provider) {
	r.mu.Lock()
	r.providerWrapper = fn
	r.dropCached() // 换钩子后作废旧缓存
	r.mu.Unlock()
}

// SetQuota 换掉账户在途名额的账本（多副本部署换成跨进程的，见 internal/llmquota）。在首次
// For() 之前调用：已构造的实例不跟着换。
func (r *Router) SetQuota(q AccountQuota) {
	r.mu.Lock()
	r.governor.quota = q
	r.mu.Unlock()
}

// FailFast 让调用在两种「本可以等一等」的情况下都不等、立即交还：上游处于额度窗口，
// 或账户的在途名额已满。给没有外层重认领循环的调用方用（对话、问答、意图分类）：
// 智能体的调用方交还动作后会立即重新认领，需要调用层的等待把循环垫慢；对话侧等
// 下去（额度窗口内一分钟、名额排满时至多排掉预算的一半）只会把一句清楚的原因拖成
// 连接超时。在首次 For() 之前调用。
func (r *Router) FailFast() {
	r.governor.cooldown.holdInWindow = false
	r.governor.quota.FailFast()
}

// BuildGeneratorWithKey 用 ClientPool 共享 HTTP client 构造 Generator（按 provider 类型分派）。
// spec.APIKey 必须是已解析的明文密钥（解析归业务侧）。导出供业务策略层与 router 共用。
func BuildGeneratorWithKey(ctx context.Context, p ProviderSpec, pool *ClientPool) (Generator, error) {
	switch p.Type {
	case ProviderTypeAnthropicMessages:
		cli, err := pool.GetOrCreateAnthropicMessages(p.BaseURL, p.APIKey, p.AuthScheme)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", p.Code, err)
		}
		return NewAnthropicMessages(ctx, p.Code, AnthropicMessagesConfig{
			BaseURL: p.BaseURL, Model: p.Model,
			Limit:           pool.OutputLimitFor(p.BaseURL, p.APIKey, p.Model, p.MaxTokens),
			ReasoningEffort: p.ReasoningEffort,
		}, cli)
	case ProviderTypeOpenAIChatCompletions, "":
		cli, err := pool.GetOrCreateOpenAI(p.BaseURL, p.APIKey, p.AuthScheme)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", p.Code, err)
		}
		return NewOpenAIChatCompletions(ctx, p.Code, OpenAIChatCompletionsConfig{
			BaseURL: p.BaseURL, Model: p.Model,
			Limit:          pool.OutputLimitFor(p.BaseURL, p.APIKey, p.Model, p.MaxTokens),
			SupportsVision: p.SupportsVision, OutputLimitParam: p.OutputLimitParam,
			ReasoningEffort: p.ReasoningEffort,
		}, cli)
	case ProviderTypeOpenAIResponses:
		cli, err := pool.GetOrCreateHTTP(p.BaseURL, p.APIKey, p.AuthScheme)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", p.Code, err)
		}
		return NewOpenAIResponses(ctx, p.Code, OpenAIResponsesConfig{
			BaseURL: p.BaseURL, Model: p.Model,
			Limit:           pool.OutputLimitFor(p.BaseURL, p.APIKey, p.Model, p.MaxTokens),
			SupportsVision:  p.SupportsVision,
			ReasoningEffort: p.ReasoningEffort,
		}, cli)
	}
	return nil, fmt.Errorf("provider %q 类型 %q 未知（支持: %s）", p.Code, p.Type, strings.Join(ProviderTypes, " / "))
}
