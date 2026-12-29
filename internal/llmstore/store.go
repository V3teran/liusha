// Package llmstore 是模型配置（provider / 模型池 / 检索模型密钥）的多级缓存读写层，
// 构建在资源无关的 cachestore 内核之上：内存 L1（本进程）→ redis L2（跨进程共享 + 失效总线）
// → DB（事实源，由 internal/llmconfig.Store 打）。
//
// 为何分层：api 与 runner 是**多进程**。前端在 api 改模型配置后，runner 的
// llm.Router 必须在下次 For(role) 时读到最新 provider 与模型池，
// 否则仍按旧配置装配。故写路径写 DB 后经 cachestore 广播失效键，各进程共享的 Subscribe
// goroutine 收到即清本地 L1 + L2，下次读回填最新值。
//
// 路由模型：调用者角色 → 模型池（有序成员）→ provider。角色取值见 framework/llm 的 CallRole；
// 选成员与顺位顺延在 framework/llm.Router，本层只管缓存池快照 + provider 行。
//
// 缓存粒度（key 空间固定的读全走 L1/L2 缓存）：
//   - 单条 provider 读（热路径：选中成员后按 code 取连接参数）。
//   - 池快照（全部角色的成员 + 选择所需事实，一次读齐），单哨兵键。
//   - 全量列表读：ListProviders（按 onlyEnabled 分 2 键）、ListPoolMembers（单键）。
//   - 检索模型密钥单行（知识库运行期模型来源），单键。
//
// 任一 provider/池写即失效其对应固定键。列表 key 空间有界，L1 无 TTL 也不会堆积。
package llmstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/embedding"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// llmStore 是 llmstore 依赖的底层持久化能力（*llmconfig.Store 自动满足）。
type llmStore interface {
	CreateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error)
	UpdateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error)
	DeleteProvider(ctx context.Context, code string) (llmconfig.Provider, error)
	GetProvider(ctx context.Context, code string) (llmconfig.Provider, error)
	ListProviders(ctx context.Context, onlyEnabled bool) ([]llmconfig.Provider, error)

	ListPoolMembers(ctx context.Context) ([]llmconfig.PoolMember, error)
	SetPool(ctx context.Context, role string, members []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error)
	ClearPool(ctx context.Context, role string) ([]llmconfig.PoolMember, error)

	// 检索模型配置（单行表，无行 = 全部出厂默认）
	GetRetrievalModel(ctx context.Context) (llmconfig.RetrievalModel, error)
	UpsertRetrievalModel(ctx context.Context, p llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error)
	ClearRetrievalKey(ctx context.Context) (bool, error)
}

// Store 编排模型配置的多级读写：底层 DB store + 共享 cachestore 内核。
type Store struct {
	db    llmStore
	cache *cachestore.Cache
}

// New 用 pgxpool + 共享 cachestore 构造 Store（生产装配用）。
// cache 由进程唯一构造并已 go cache.Subscribe(ctx)，与 configstore 等复用同一实例。
func New(pool *pgxpool.Pool, cache *cachestore.Cache) *Store {
	return newWithStore(llmconfig.NewStore(pool), cache)
}

// newWithStore 用已构造的底层 store 装配（测试注入 mock 用）。
func newWithStore(db llmStore, cache *cachestore.Cache) *Store {
	return &Store{db: db, cache: cache}
}

// ── 缓存键（L1/L2 同键，统一前缀 llmstore:）─────────────────────────────

// keyPools 是模型池快照的哨兵键：全部角色的池折进一份 map[CallRole][]PoolMember。
// 任一 provider 写（可用性、窗口、上限都在 provider 行上）或池成员写即失效它。
const keyPools = "llmstore:pools"

// keyPoolMembers 是全量池成员列表读的缓存键（单键，池页面与快照拼装共用）。任一池写即失效。
const keyPoolMembers = "llmstore:pools:members"

// keyProviderPrefix 是单条 provider 缓存键的前缀：失效回调拿到的只有键名，按它认出 provider 键
// （见 OnRoutingChange）。
const keyProviderPrefix = "llmstore:provider:code:"

func keyProvider(code string) string { return keyProviderPrefix + code }

// keyProvidersList 是全量 provider 列表读的缓存键，按 onlyEnabled 分两键（有界）。
// 任一 provider 写即失效两键（enabled 变动跨 true/false）。
func keyProvidersList(onlyEnabled bool) string {
	if onlyEnabled {
		return "llmstore:providers:list:enabled"
	}
	return "llmstore:providers:list:all"
}

// keyRetrievalModel 是检索模型密钥行的缓存键（单键）。密钥写/删即失效。
const keyRetrievalModel = "llmstore:retrieval"

// OnRoutingChange 返回挂在缓存失效总线上的回调（cachestore.Cache.OnInvalidate）：一批失效键
// 里有影响「一次对话模型调用发往哪里、用哪个模型、以及选哪个成员」的，就让 Router 丢掉按旧
// 配置构造的 Provider 与熔断登记，下一次调用按新配置构造。这类键是 provider 的单条键、两个
// 列表键、池快照与池成员列表；检索模型的密钥不在其中——它只管知识库的检索方式。
//
// 持有 Router 的组件（runner、api）装配时各挂一个。不挂时变更要等 Router 的缓存自然
// 过期（30 秒）才生效。
func OnRoutingChange(invalidate func()) func(context.Context, []string) {
	return func(_ context.Context, keys []string) {
		for _, key := range keys {
			if strings.HasPrefix(key, keyProviderPrefix) ||
				key == keyProvidersList(true) || key == keyProvidersList(false) ||
				key == keyPools || key == keyPoolMembers {
				invalidate()
				return
			}
		}
	}
}

// providerKeys 是一次 provider 写/删要清的全部缓存键：其单条缓存键 + 两个列表键 + 池快照
// （可用性、上下文窗口、并发上限都在 provider 行上，快照里存的是它们的拷贝）。
func providerKeys(code string) []string {
	return []string{keyProvider(code), keyProvidersList(true), keyProvidersList(false), keyPools}
}

// poolKeys 是一次池成员写/删要清的全部缓存键：池快照 + 池成员列表。
func poolKeys() []string {
	return []string{keyPools, keyPoolMembers}
}

// ── 单条 provider 读（L1/L2 缓存，热路径）───────────────────────────────

// ProviderByCode 按 code 读 provider（For(role) 解析出 code 后取连接参数 + 能力标志）。
func (s *Store) ProviderByCode(ctx context.Context, code string) (llmconfig.Provider, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyProvider(code),
		func(p llmconfig.Provider) []string { return []string{keyProvider(p.Code)} },
		func(ctx context.Context) (llmconfig.Provider, error) {
			return s.db.GetProvider(ctx, code)
		})
}

// Pools 读模型池快照：角色 → 有序成员（含选择所需的事实，见 fwllm.PoolMember）。缓存于哨兵键，
// 由池成员与 provider 两份缓存拼成——选成员因此只是一次缓存的读，不解密任何密钥。
func (s *Store) Pools(ctx context.Context) (map[fwllm.CallRole][]fwllm.PoolMember, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyPools,
		func(map[fwllm.CallRole][]fwllm.PoolMember) []string { return []string{keyPools} },
		s.buildPools)
}

// buildPools 拼一次池快照：池成员（顺位）与 provider 行的可用性、窗口、账号上限。
// 不存在的 provider（理论上被外键挡住）跳过：一个坏引用不该让整份快照读不出来。
func (s *Store) buildPools(ctx context.Context) (map[fwllm.CallRole][]fwllm.PoolMember, error) {
	members, err := s.ListPoolMembers(ctx)
	if err != nil {
		return nil, err
	}
	providers, err := s.ListProviders(ctx, false)
	if err != nil {
		return nil, err
	}
	byCode := make(map[string]llmconfig.Provider, len(providers))
	for _, p := range providers {
		byCode[p.Code] = p
	}
	out := make(map[fwllm.CallRole][]fwllm.PoolMember, 8)
	for _, m := range members {
		p, ok := byCode[m.ProviderCode]
		if !ok {
			continue
		}
		role := fwllm.CallRole(m.Role)
		out[role] = append(out[role], fwllm.PoolMember{
			Code:          p.Code,
			Tier:          m.Tier,
			Enabled:       p.Enabled,
			HasKey:        p.HasKey(),
			ContextWindow: p.ContextWindow,
			Concurrency:   p.Concurrency,
		})
	}
	return out, nil
}

// ── 运行期解析（热路径：两个 LLM 工厂共用）──

// ── 全量列表读（L1/L2 缓存，key 空间固定）───────────────────────────────

// ListProviders 全量 provider 列表读，走多级缓存（按 onlyEnabled 分键）。
func (s *Store) ListProviders(ctx context.Context, onlyEnabled bool) ([]llmconfig.Provider, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyProvidersList(onlyEnabled),
		func([]llmconfig.Provider) []string { return []string{keyProvidersList(onlyEnabled)} },
		func(ctx context.Context) ([]llmconfig.Provider, error) {
			return s.db.ListProviders(ctx, onlyEnabled)
		})
}

// ListPoolMembers 全量池成员读（池页面与快照拼装共用），走多级缓存（单键）。
func (s *Store) ListPoolMembers(ctx context.Context) ([]llmconfig.PoolMember, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyPoolMembers,
		func([]llmconfig.PoolMember) []string { return []string{keyPoolMembers} },
		func(ctx context.Context) ([]llmconfig.PoolMember, error) {
			return s.db.ListPoolMembers(ctx)
		})
}

// ── 写（前端 CRUD 走这里，保证跨进程一致）─────────────────────────────
//
// 每个写方法：写 DB → cachestore.Invalidate（本进程即时清 L1+L2 + 广播失效键给其它进程）。
// 库里已经写成的才算写成：失效只是收尾，广播失败由缓存层记日志，不改这次写的结果。

// CreateProvider 新建 provider（code 已存在 → llmconfig.ErrConflict），失效其 provider 键 + 列表键。
func (s *Store) CreateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	pr, err := s.db.CreateProvider(ctx, p)
	if err != nil {
		return llmconfig.Provider{}, err
	}
	s.cache.Invalidate(ctx, providerKeys(pr.Code)...)
	return pr, nil
}

// UpdateProvider 更新既有 provider（不存在 → 包装 pgx.ErrNoRows），失效其 provider 键 + 列表键。
func (s *Store) UpdateProvider(ctx context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	pr, err := s.db.UpdateProvider(ctx, p)
	if err != nil {
		return llmconfig.Provider{}, err
	}
	s.cache.Invalidate(ctx, providerKeys(pr.Code)...)
	return pr, nil
}

// DeleteProvider 按 code 删 provider，返回被删的那一行（操作审计用），失效其 provider 键 + 列表键。
// 被角色路由 FK 引用（ON DELETE RESTRICT）时撞约束，错误透传给 handler 转 409。
func (s *Store) DeleteProvider(ctx context.Context, code string) (llmconfig.Provider, error) {
	pr, err := s.db.DeleteProvider(ctx, code)
	if err != nil {
		return llmconfig.Provider{}, err
	}
	s.cache.Invalidate(ctx, providerKeys(code)...)
	return pr, nil
}

// SetPool 替换一个角色的模型池（整份原子替换），失效池快照 + 池成员列表键。
func (s *Store) SetPool(ctx context.Context, role string, members []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error) {
	out, err := s.db.SetPool(ctx, role, members)
	if err != nil {
		return nil, err
	}
	s.cache.Invalidate(ctx, poolKeys()...)
	return out, nil
}

// ClearPool 清空一个角色的模型池（此后落缺省池），返回被清掉的成员（操作审计用），失效池快照 +
// 池成员列表键。
func (s *Store) ClearPool(ctx context.Context, role string) ([]llmconfig.PoolMember, error) {
	out, err := s.db.ClearPool(ctx, role)
	if err != nil {
		return nil, err
	}
	s.cache.Invalidate(ctx, poolKeys()...)
	return out, nil
}

// ── 检索模型密钥（单行）───────────────────────────────────────────────

// RetrievalModel 读检索模型密钥行（多级缓存；无行 = 未配置，返回零值不算错误）。
func (s *Store) RetrievalModel(ctx context.Context) (llmconfig.RetrievalModel, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyRetrievalModel,
		func(llmconfig.RetrievalModel) []string { return []string{keyRetrievalModel} },
		func(ctx context.Context) (llmconfig.RetrievalModel, error) {
			return s.db.GetRetrievalModel(ctx)
		})
}

// SetRetrievalModel 保存检索模型配置（地址、模型名、密钥），失效其缓存键——本进程下次读
// 即新值，其它进程（runner）经失效广播同样即时生效。
func (s *Store) SetRetrievalModel(ctx context.Context, p llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error) {
	r, err := s.db.UpsertRetrievalModel(ctx, p)
	if err != nil {
		return llmconfig.RetrievalModel{}, err
	}
	s.cache.Invalidate(ctx, keyRetrievalModel)
	return r, nil
}

// ClearRetrievalKey 清除检索模型密钥，返回是否真的清掉了（本就没有密钥时为 false），失效其缓存键。
func (s *Store) ClearRetrievalKey(ctx context.Context) (bool, error) {
	cleared, err := s.db.ClearRetrievalKey(ctx)
	if err != nil {
		return false, err
	}
	s.cache.Invalidate(ctx, keyRetrievalModel)
	return cleared, nil
}

// RetrievalModels 返回知识库运行期的模型来源（api 与 runner 装配用）：每次操作读缓存中的
// 检索模型配置行，解密后按配置的地址与模型名构造向量与重排客户端——与对话侧
// RouterStoreAdapter 对称，本层是模型接入的运行期解析点。空字段由 embedding.NewClient
// 落到出厂默认。未配置密钥返回零值模型（无原因，知识库退字面检索、页面提示去配置）；
// 密文解不开（llm.encryption_key 被改过）返回零值并带原因；读取故障同样按不可用处理并带
// 原因。知识库永远不阻塞：任何不可用都只是退化，不挡对话与任务。
func (s *Store) RetrievalModels(cipher llmconfig.KeyDecrypter) corpus.ModelSource {
	return func(ctx context.Context) (corpus.Models, string) {
		row, err := s.RetrievalModel(ctx)
		if err != nil {
			return corpus.Models{}, fmt.Sprintf("读取检索模型配置失败: %v", err)
		}
		if !row.HasKey() {
			return corpus.Models{}, ""
		}
		key, err := cipher.Decrypt(row.EncryptedAPIKey)
		if err != nil {
			return corpus.Models{}, "检索模型密钥无法解密，请重新填写"
		}
		return embedding.Models(embedding.Config{
			APIKey: key, BaseURL: row.BaseURL,
			EmbeddingModel: row.EmbeddingModel, RerankModel: row.RerankModel,
		}), ""
	}
}

// RouterStoreAdapter 把 *Store 包装成 framework llm.RouterStore。
// key 解析（EncryptedAPIKey/ENV 回退）在此完成——框架只收已解析的 ProviderSpec。
type RouterStoreAdapter struct {
	s      *Store
	cipher llmconfig.KeyDecrypter
}

// AsRouterStore 返回满足 llm.RouterStore 的适配器（cipher 用于密钥解密）。
func (s *Store) AsRouterStore(cipher llmconfig.KeyDecrypter) *RouterStoreAdapter {
	return &RouterStoreAdapter{s: s, cipher: cipher}
}

// Pools 实现 llm.RouterStore：交出模型池快照（角色 → 有序成员）。
func (a *RouterStoreAdapter) Pools(ctx context.Context) (map[fwllm.CallRole][]fwllm.PoolMember, error) {
	return a.s.Pools(ctx)
}

// GetProviderSpec 实现 llm.RouterStore：按 provider code 读 provider 行 → 解析密钥 → 框架 spec。
func (a *RouterStoreAdapter) GetProviderSpec(ctx context.Context, code string) (fwllm.ProviderSpec, error) {
	p, err := a.s.ProviderByCode(ctx, code)
	if err != nil {
		return fwllm.ProviderSpec{}, err
	}
	if !p.Enabled {
		// 停用 = 运维显式下线：与密钥缺失同属「未配置」，路由据此降级到相邻档。
		return fwllm.ProviderSpec{}, fmt.Errorf("%w: provider %q 已停用", fwllm.ErrNotConfigured, p.Code)
	}
	apiKey, err := llmconfig.ResolveAPIKey(p, a.cipher)
	if err != nil {
		// 密钥来源缺失（密文与 env 皆空）是「未配置」而非故障：带框架哨兵上抛，
		// 任务据此致命终结并给出配置指引，不进重试。
		return fwllm.ProviderSpec{}, fmt.Errorf("%w: %w", fwllm.ErrNotConfigured, err)
	}
	return fwllm.ProviderSpec{
		Code: p.Code, Type: p.Type, BaseURL: p.BaseURL, Model: p.DefaultModel,
		APIKey: apiKey, AuthScheme: fwllm.AuthScheme(p.AuthScheme),
		OutputLimitParam: fwllm.OutputLimitParam(p.OutputLimitParam),
		MaxTokens:        p.MaxTokens, SupportsVision: p.SupportsVision,
		ReasoningEffort: fwllm.ReasoningEffort(p.ReasoningEffort), ContextWindow: p.ContextWindow,
		Concurrency: a.effectiveConcurrency(ctx, p, apiKey),
	}, nil
}

// effectiveConcurrency 是这次调用所在账号的在途上限：与该行同一个账号（服务地址与密钥都相同）
// 的全部 provider 行里声明的较小者（0 = 不限不参与比较，只在每一行都不限时才生效）。
//
// 名额按账号合并计数，一行声明的值就是它对上游的承诺：同一账号上两行填了不同的值，按任一行
// 放行都会把账号推过另一行的承诺，所以取较小者——它对上游负最多的责任。这不是「用哪一行的
// 配置」的取舍问题，两行说的是同一件事（这个账号同时能发几个请求），只是有人填得更保守。
//
// 认账号要明文密钥，所以只在这里（构造 Provider 时，每个 code 每 30 秒至多一次）解密各行的
// 密钥；选成员的热路径（池快照）不分发密钥，见 PoolMember.Concurrency。解不开或读不到列表时
// 按本行声明——一道上限不该因为别的行密钥坏了而失效，也不该因此把调用拦死。
func (a *RouterStoreAdapter) effectiveConcurrency(ctx context.Context, self llmconfig.Provider, apiKey string) int {
	limit := self.Concurrency
	for _, peer := range a.s.accountPeers(ctx, self.Code, accountID(self.BaseURL, apiKey), a.cipher) {
		if peer.Concurrency > 0 && (limit == 0 || peer.Concurrency < limit) {
			limit = peer.Concurrency
		}
	}
	return limit
}

// SameAccount 返回与 code 这一行同一个账号（服务地址与密钥都相同）的其它 provider。用户在
// 「模型」页保存一行时据此提示同一账号上声明的在途上限不一致（见 httpapi 的保存提示）：
// 上限按账号合并生效、取较小者，两行填得不一样时，实际生效的不是它们各自写的那个数。
//
// 只供提示：认不出账号（本行或别的行密钥解不开、读不到列表）就返回空，保存本身不受影响。
func (s *Store) SameAccount(ctx context.Context, code string, cipher llmconfig.KeyDecrypter) []llmconfig.Provider {
	if cipher == nil {
		return nil
	}
	self, err := s.ProviderByCode(ctx, code)
	if err != nil {
		return nil
	}
	apiKey, err := llmconfig.ResolveAPIKey(self, cipher)
	if err != nil {
		return nil
	}
	return s.accountPeers(ctx, code, accountID(self.BaseURL, apiKey), cipher)
}

// Accounts 把「按行认账号」的查询绑上解密器，交给装配层注入 httpapi：保存 provider 时的提示要
// 解密各行的密钥，而 httpapi 不该认识密文与 cipher（它只处理明文输入与脱敏输出）。
func (s *Store) Accounts(cipher llmconfig.KeyDecrypter) *AccountLookup {
	return &AccountLookup{s: s, cipher: cipher}
}

// AccountLookup 是绑好解密器的账号查询（由 Store.Accounts 构造）。
type AccountLookup struct {
	s      *Store
	cipher llmconfig.KeyDecrypter
}

// SameAccount 见 Store.SameAccount。
func (l *AccountLookup) SameAccount(ctx context.Context, code string) []llmconfig.Provider {
	return l.s.SameAccount(ctx, code, l.cipher)
}

// accountPeers 返回与 account 同账号且在用的（已启用）provider 行，跳过 self。只算在用的：
// 停用的行一个请求都不会发，它声明的上限约束不到任何人，参与取最小只会让启用中的行莫名变窄
// （用户停用一行、忘了它写过 1，在用的那行就只剩 1）。认不出账号的行（密钥解不开）同样跳过：
// 它们不参与比较，也不该因此让别人的一道上限失效。
func (s *Store) accountPeers(
	ctx context.Context, self, account string, cipher llmconfig.KeyDecrypter,
) []llmconfig.Provider {
	if cipher == nil {
		return nil
	}
	rows, err := s.ListProviders(ctx, false)
	if err != nil {
		return nil
	}
	var peers []llmconfig.Provider
	for _, row := range rows {
		if row.Code == self || !row.Enabled {
			continue
		}
		key, err := llmconfig.ResolveAPIKey(row, cipher)
		if err != nil {
			continue
		}
		if accountID(row.BaseURL, key) == account {
			peers = append(peers, row)
		}
	}
	return peers
}

// accountID 是框架的账号标识（服务地址 + 密钥的摘要）。这里转一道只为让「认账号」这个动作在
// 本包有一个名字——口径不在这里定义，两处各算一遍就会分家。
func accountID(baseURL, apiKey string) string { return fwllm.AccountID(baseURL, apiKey) }
