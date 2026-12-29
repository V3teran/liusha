package llmstore

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// fakeLLM 是带命中计数的 llmStore 假实现，用于断言列表读是否穿透到底层。
type fakeLLM struct {
	providers    []llmconfig.Provider
	providersHit int64 // ListProviders 打底层次数
	poolMembers  []llmconfig.PoolMember
	poolHit      int64 // ListPoolMembers 打底层次数
	retrievalRow llmconfig.RetrievalModel
	retrievalHit int64 // GetRetrievalModel 打底层次数
}

func (f *fakeLLM) CreateProvider(_ context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	return llmconfig.Provider{Code: p.Code}, nil
}
func (f *fakeLLM) UpdateProvider(_ context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	return llmconfig.Provider{Code: p.Code}, nil
}
func (f *fakeLLM) DeleteProvider(_ context.Context, code string) (llmconfig.Provider, error) {
	return llmconfig.Provider{Code: code}, nil
}

// GetProvider 按 code 回列表里的那一行（与真实 store 同义：列表是事实源）；
// 不在列表里时只回 code——那是「行存在但没有别的字段」的默认形状。
func (f *fakeLLM) GetProvider(_ context.Context, key string) (llmconfig.Provider, error) {
	for _, p := range f.providers {
		if p.Code == key {
			return p, nil
		}
	}
	return llmconfig.Provider{Code: key}, nil
}
func (f *fakeLLM) ListProviders(_ context.Context, _ bool) ([]llmconfig.Provider, error) {
	atomic.AddInt64(&f.providersHit, 1)
	return f.providers, nil
}
func (f *fakeLLM) SetPool(_ context.Context, role string, members []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error) {
	out := make([]llmconfig.PoolMember, 0, len(members))
	for _, m := range members {
		out = append(out, llmconfig.PoolMember{Role: role, ProviderCode: m.ProviderCode, Tier: m.Tier})
	}
	return out, nil
}
func (f *fakeLLM) ClearPool(_ context.Context, role string) ([]llmconfig.PoolMember, error) {
	var out []llmconfig.PoolMember
	for _, m := range f.poolMembers {
		if m.Role == role {
			out = append(out, m)
		}
	}
	f.poolMembers = nil
	return out, nil
}
func (f *fakeLLM) ListPoolMembers(_ context.Context) ([]llmconfig.PoolMember, error) {
	atomic.AddInt64(&f.poolHit, 1)
	return f.poolMembers, nil
}

func (f *fakeLLM) GetRetrievalModel(context.Context) (llmconfig.RetrievalModel, error) {
	atomic.AddInt64(&f.retrievalHit, 1)
	return f.retrievalRow, nil
}
func (f *fakeLLM) UpsertRetrievalModel(_ context.Context, p llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error) {
	f.retrievalRow = llmconfig.RetrievalModel{
		BaseURL: p.BaseURL, EmbeddingModel: p.EmbeddingModel, RerankModel: p.RerankModel,
		EncryptedAPIKey: p.EncryptedAPIKey, APIKeyLast4: p.APIKeyLast4,
	}
	return f.retrievalRow, nil
}
func (f *fakeLLM) ClearRetrievalKey(context.Context) (bool, error) {
	had := f.retrievalRow.HasKey()
	f.retrievalRow.EncryptedAPIKey = nil
	f.retrievalRow.APIKeyLast4 = ""
	return had, nil
}

// newLLMTestStore 用 miniredis + 假底层 store 构造 Store。
func newLLMTestStore(t *testing.T, f *fakeLLM) *Store {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return newWithStore(f, cachestore.New(rdb, 0))
}

// TestListProviders_CachedAndInvalidated 验证：ListProviders 走缓存（二读不打底层），provider 写后失效。
func TestListProviders_CachedAndInvalidated(t *testing.T) {
	ctx := t.Context()
	f := &fakeLLM{providers: []llmconfig.Provider{{Code: "glm", Enabled: true}}}
	s := newLLMTestStore(t, f)

	if _, err := s.ListProviders(ctx, false); err != nil {
		t.Fatalf("first list: %v", err)
	}
	if _, err := s.ListProviders(ctx, false); err != nil {
		t.Fatalf("second list: %v", err)
	}
	if got := atomic.LoadInt64(&f.providersHit); got != 1 {
		t.Fatalf("期望列表只打底层 1 次（二读命中缓存），实际 %d", got)
	}
	if !s.cache.L1Has(keyProvidersList(false)) {
		t.Fatal("首读后 providers 列表键应回填 L1")
	}
	// UpdateProvider → providerKeys 含两个列表键，应失效。
	if _, err := s.UpdateProvider(ctx, llmconfig.ProviderParams{Code: "glm"}); err != nil {
		t.Fatalf("save provider: %v", err)
	}
	if s.cache.L1Has(keyProvidersList(false)) {
		t.Fatal("providers 列表键应被失效")
	}
	if _, err := s.ListProviders(ctx, false); err != nil {
		t.Fatalf("relist: %v", err)
	}
	if got := atomic.LoadInt64(&f.providersHit); got != 2 {
		t.Fatalf("失效后重读应再打底层 1 次（共 2），实际 %d", got)
	}
}

// TestListProviders_EnabledFlagSeparateKeys 验证：onlyEnabled 分两键，互不串味。
func TestListProviders_EnabledFlagSeparateKeys(t *testing.T) {
	ctx := t.Context()
	f := &fakeLLM{providers: []llmconfig.Provider{{Code: "glm", Enabled: true}}}
	s := newLLMTestStore(t, f)

	if _, err := s.ListProviders(ctx, false); err != nil {
		t.Fatalf("list all: %v", err)
	}
	if _, err := s.ListProviders(ctx, true); err != nil {
		t.Fatalf("list enabled: %v", err)
	}
	// 两个不同 onlyEnabled 值 = 两个键，各打一次底层。
	if got := atomic.LoadInt64(&f.providersHit); got != 2 {
		t.Fatalf("期望 all/enabled 各打底层 1 次（共 2），实际 %d", got)
	}
	if !s.cache.L1Has(keyProvidersList(true)) || !s.cache.L1Has(keyProvidersList(false)) {
		t.Fatal("两个列表键都应回填 L1")
	}
}

// TestListPoolMembers_CachedAndInvalidated 验证：池成员读走缓存，池写后失效（含池快照哨兵）。
func TestListPoolMembers_CachedAndInvalidated(t *testing.T) {
	ctx := t.Context()
	f := &fakeLLM{poolMembers: []llmconfig.PoolMember{{Role: "planner", ProviderCode: "glm", Tier: 1}}}
	s := newLLMTestStore(t, f)

	if _, err := s.ListPoolMembers(ctx); err != nil {
		t.Fatalf("first list: %v", err)
	}
	if _, err := s.ListPoolMembers(ctx); err != nil {
		t.Fatalf("second list: %v", err)
	}
	if got := atomic.LoadInt64(&f.poolHit); got != 1 {
		t.Fatalf("期望池成员只打底层 1 次（二读命中缓存），实际 %d", got)
	}
	// SetPool → poolKeys 含列表键 + 池快照哨兵，均应失效。
	if _, err := s.SetPool(ctx, "planner", []llmconfig.PoolMemberParams{{ProviderCode: "glm", Tier: 1}}); err != nil {
		t.Fatalf("set pool: %v", err)
	}
	if s.cache.L1Has(keyPoolMembers) {
		t.Fatal("池成员列表键应被失效")
	}
	if s.cache.L1Has(keyPools) {
		t.Fatal("池快照哨兵应被失效")
	}
	if _, err := s.ListPoolMembers(ctx); err != nil {
		t.Fatalf("relist: %v", err)
	}
	if got := atomic.LoadInt64(&f.poolHit); got != 2 {
		t.Fatalf("失效后重读应再打底层 1 次（共 2），实际 %d", got)
	}
}

// TestPools_SnapshotFromMembersAndProviders 验证池快照：成员带上 provider 行的事实
// （启用、有无密钥、上下文窗口、并发上限），这是「选成员不解密密钥」的前提。
func TestPools_SnapshotFromMembersAndProviders(t *testing.T) {
	ctx := t.Context()
	f := &fakeLLM{
		providers: []llmconfig.Provider{
			{Code: "a", Enabled: true, EncryptedAPIKey: []byte{1}, ContextWindow: 128000, Concurrency: 4},
			{Code: "b", Enabled: false, ContextWindow: 64000},
		},
		poolMembers: []llmconfig.PoolMember{
			{Role: "planner", ProviderCode: "a", Tier: 1},
			{Role: "planner", ProviderCode: "b", Tier: 2},
		},
	}
	s := newLLMTestStore(t, f)

	pools, err := s.Pools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	members := pools["planner"]
	if len(members) != 2 {
		t.Fatalf("planner 池应有 2 名成员，实际 %+v", members)
	}
	if m := members[0]; m.Code != "a" || m.Tier != 1 || !m.Enabled || !m.HasKey ||
		m.ContextWindow != 128000 || m.Concurrency != 4 {
		t.Fatalf("成员 a 的事实不对: %+v", m)
	}
	if m := members[1]; m.Code != "b" || m.Tier != 2 || m.Enabled || m.HasKey {
		t.Fatalf("成员 b 的事实不对（应停用、无密钥）: %+v", m)
	}

	// provider 写也失效池快照：可用性、窗口、上限都存在 provider 行上。
	if _, err := s.UpdateProvider(ctx, llmconfig.ProviderParams{Code: "a"}); err != nil {
		t.Fatal(err)
	}
	if s.cache.L1Has(keyPools) {
		t.Fatal("provider 写应失效池快照")
	}
}

// TestRetrievalModel_CachedAndInvalidated 验证：检索模型密钥走缓存（二读不打底层），
// 写后失效——本进程下次读即新值（跨进程靠广播，与 provider 同机制）。
func TestRetrievalModel_CachedAndInvalidated(t *testing.T) {
	f := &fakeLLM{}
	st := newLLMTestStore(t, f)
	ctx := t.Context()

	if _, err := st.RetrievalModel(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RetrievalModel(ctx); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt64(&f.retrievalHit); got != 1 {
		t.Fatalf("第二次读应命中缓存，底层读了 %d 次", got)
	}

	saved, err := st.SetRetrievalModel(ctx, llmconfig.RetrievalParams{
		BaseURL: "https://gw.example.com", EmbeddingModel: "embed-x", RerankModel: "rerank-x",
		EncryptedAPIKey: []byte("sealed"), APIKeyLast4: "abcd",
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.APIKeyLast4 != "abcd" || saved.EmbeddingModel != "embed-x" {
		t.Fatalf("保存应回读整行: %+v", saved)
	}
	row, err := st.RetrievalModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !row.HasKey() || row.APIKeyLast4 != "abcd" || row.BaseURL != "https://gw.example.com" {
		t.Fatalf("写后应读到新值: %+v", row)
	}

	if cleared, err := st.ClearRetrievalKey(ctx); err != nil || !cleared {
		t.Fatalf("清掉了一把密钥应回 true，得 %v、%v", cleared, err)
	}
	row, err = st.RetrievalModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if row.HasKey() {
		t.Fatalf("清密钥后应无密钥: %+v", row)
	}
	if row.BaseURL != "https://gw.example.com" {
		t.Fatalf("清密钥应保留地址自定义: %+v", row)
	}
}

// DeleteProvider 返回被删的那一行（审计要记下删的是哪一个）并失效 provider 相关键。
func TestDeleteProvider_InvalidatesAndReturns(t *testing.T) {
	ctx := t.Context()
	f := &fakeLLM{providers: []llmconfig.Provider{{Code: "glm", Enabled: true}}}
	s := newLLMTestStore(t, f)

	if _, err := s.ListProviders(ctx, false); err != nil {
		t.Fatalf("prime list: %v", err)
	}
	pr, err := s.DeleteProvider(ctx, "glm")
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if pr.Code != "glm" {
		t.Fatalf("应返回被删的行，得 %s", pr.Code)
	}
	if s.cache.L1Has(keyProvidersList(false)) {
		t.Fatal("删除后 providers 列表键应失效")
	}
}

// ClearPool 清空角色的模型池，返回被清掉的成员（审计用）并失效池键。
func TestClearPool_InvalidatesAndReturns(t *testing.T) {
	ctx := t.Context()
	f := &fakeLLM{poolMembers: []llmconfig.PoolMember{{Role: "executor", ProviderCode: "glm", Tier: 1}}}
	s := newLLMTestStore(t, f)

	if _, err := s.Pools(ctx); err != nil {
		t.Fatalf("prime pools: %v", err)
	}
	cleared, err := s.ClearPool(ctx, "executor")
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if len(cleared) != 1 || cleared[0].ProviderCode != "glm" {
		t.Fatalf("应返回被清掉的成员，得 %+v", cleared)
	}
	if s.cache.L1Has(keyPools) {
		t.Fatal("清空后池快照键应失效")
	}
}

// stubDecrypter 是密钥解密的桩，按需要返回明文或错误。
type stubDecrypter struct{ err error }

func (d stubDecrypter) Decrypt([]byte) (string, error) {
	if d.err != nil {
		return "", d.err
	}
	return "sk-live", nil
}

// failingRetrieval 底层只让「读检索模型行」失败，其余行为同 fakeLLM。
type failingRetrieval struct {
	*fakeLLM
	err error
}

func (f *failingRetrieval) GetRetrievalModel(context.Context) (llmconfig.RetrievalModel, error) {
	return llmconfig.RetrievalModel{}, f.err
}

// RetrievalModels 是知识库运行期的模型来源：任何不可用都只是退化（零值 + 原因），不阻塞；
// 未配密钥安静退化（无原因）；解不开与读失败带原因；正常时按配置装配向量与重排。
func TestRetrievalModels(t *testing.T) {
	ctx := t.Context()

	// 未配密钥：零值、无原因（页面提示去配置，不算故障）。
	f := &fakeLLM{}
	s := newLLMTestStore(t, f)
	models, reason := s.RetrievalModels(stubDecrypter{})(ctx)
	if models.Embedder != nil || reason != "" {
		t.Fatalf("未配密钥应零值且无原因，得 (%+v, %q)", models, reason)
	}

	// 密文解不开：零值 + 原因。
	f = &fakeLLM{retrievalRow: llmconfig.RetrievalModel{EncryptedAPIKey: []byte("sealed")}}
	s = newLLMTestStore(t, f)
	models, reason = s.RetrievalModels(stubDecrypter{err: errors.New("key 换了")})(ctx)
	if models.Embedder != nil || !strings.Contains(reason, "无法解密") {
		t.Fatalf("解不开应零值并带原因，得 (%+v, %q)", models, reason)
	}

	// 读取故障：零值 + 原因。
	{
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		s = newWithStore(&failingRetrieval{fakeLLM: &fakeLLM{}, err: errors.New("库炸了")}, cachestore.New(rdb, 0))
	}
	models, reason = s.RetrievalModels(stubDecrypter{})(ctx)
	if models.Embedder != nil || !strings.Contains(reason, "读取") {
		t.Fatalf("读取故障应零值并带原因，得 (%+v, %q)", models, reason)
	}

	// 正常：按配置的模型名装配（构造不发网络请求）。
	f = &fakeLLM{retrievalRow: llmconfig.RetrievalModel{
		BaseURL: "https://svc.example.com", EmbeddingModel: "embed-1", RerankModel: "rerank-1",
		EncryptedAPIKey: []byte("sealed"),
	}}
	s = newLLMTestStore(t, f)
	models, reason = s.RetrievalModels(stubDecrypter{})(ctx)
	if reason != "" || models.EmbeddingModel != "embed-1" || models.RerankModel != "rerank-1" {
		t.Fatalf("应按配置装配且无原因，得 (%+v, %q)", models, reason)
	}
}

// 缓存的 Redis 断了：库里已经写成，每一个写方法都必须返回成功。失效只是写的收尾，它的广播
// 失败此前被当成写的结果交回去——接口回 500，操作者重试撞上「已存在」，审计也没落。
func TestWrites_SucceedWhenCacheBusIsDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	s := newWithStore(&fakeLLM{}, cachestore.New(rdb, 0))
	ctx := t.Context()
	_ = rdb.Close()

	if pr, err := s.CreateProvider(ctx, llmconfig.ProviderParams{Code: "p1"}); err != nil || pr.Code != "p1" {
		t.Fatalf("新建：库里已写成，应返回成功，得 (%+v, %v)", pr, err)
	}
	if _, err := s.UpdateProvider(ctx, llmconfig.ProviderParams{Code: "p1"}); err != nil {
		t.Fatalf("更新：%v", err)
	}
	if _, err := s.SetPool(ctx, "planner", []llmconfig.PoolMemberParams{{ProviderCode: "p1"}}); err != nil {
		t.Fatalf("设模型池：%v", err)
	}
	if _, err := s.ClearPool(ctx, "planner"); err != nil {
		t.Fatalf("清模型池：%v", err)
	}
	if _, err := s.SetRetrievalModel(ctx, llmconfig.RetrievalParams{BaseURL: "https://svc.example.com", EmbeddingModel: "embed-1"}); err != nil {
		t.Fatalf("保存检索模型：%v", err)
	}
	if _, err := s.ClearRetrievalKey(ctx); err != nil {
		t.Fatalf("清除检索密钥：%v", err)
	}
	if pr, err := s.DeleteProvider(ctx, "p1"); err != nil || pr.Code != "p1" {
		t.Fatalf("删除：库里已删成，应返回被删的那一行，得 (%+v, %v)", pr, err)
	}
}
