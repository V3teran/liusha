// Package cachestore 是资源无关的多级缓存内核：内存 L1（本进程）→ redis L2
// （跨进程共享 + 失效总线）→ 事实源（由调用方的 load 回调打 DB）。
//
// 为何抽这一层：api 与 runner 是**多进程**。任一进程改了配置，其它进程的本地 L1
// 必须被动失效，否则读到旧值。写路径写完事实源后经 redis PUBLISH 广播「要清哪些键」，
// 各进程的 Subscribe goroutine 收到即清本地 L1 + L2，下次读回填最新值。
//
// 失效消息只携带**缓存键列表**（写方本就要算 fillKeys），订阅方直接清这批键，无需按资源
// 类型分派。于是一个进程共享**一个 Cache + 一条订阅循环**，configstore / llmstore / settingstore 等所有资源复用同一实例（键各带全局前缀，不撞）。
//
// 缓存粒度由调用方决定：单条热读走 ReadThrough；列表读等低频、失效成本高的读直穿事实源不缓存。
//
// 回填带失效代际前置（见 ReadThrough）：读到旧值的慢读不会在失效之后把旧值写回缓存。
// L1 条目有界过期；每一次订阅生效（首次与重连之后）都清空 L1 并把清掉的键交给失效回调——
// 订阅生效之前漏掉的广播不会让旧配置一直沿用。
//
// L2 的键挂在数据库结构版本的命名空间下（cache:v<版本>:<键>）：缓存的都是数据库里的数据，
// 迁移可能改写它们（改字段名、改取值），升级后的进程换到新版本的命名空间，不会读到迁移前
// 的旧副本；旧副本由 TTL 清走。L1 随进程启动为空，不受影响。
package cachestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// l2TTL 是 redis L2 条目的保守兜底过期（防订阅漏消息导致的永久脏读）。
// 正常失效靠 PUBLISH 驱逐，TTL 只是安全网。
const l2TTL = 10 * time.Minute

// l1TTL 是进程内条目的有效期。正常失效靠广播驱逐；广播在订阅断线期间收不到，有效期给
// 漏掉的失效封一个上限。到期后先回 L2（写方已直接删掉 L2），代价是每键每分钟一次 Redis 读。
const l1TTL = time.Minute

// genTTL 是失效代际计数的存活期：每次失效都续期，只要比一次回源长得多即可（过期按缺省
// 代际处理，只会让回填落空，不会放行旧值——除非一次回源跨过整个存活期）。
const genTTL = 24 * time.Hour

// l1Entry 是一条进程内缓存：json 字节与到期时刻。
type l1Entry struct {
	val     []byte
	expires time.Time
}

// l1Cache 是进程内第一级缓存：RWMutex 保护的 key→json 字节表，条目有界过期（惰性判定，
// 过期条目留在表里直到被覆盖或驱逐——重订阅时据此知道本进程缓存过哪些键）。
// 值统一存 json 字节（与 L2 同形），读路径按需 Unmarshal。
type l1Cache struct {
	mu  sync.RWMutex
	m   map[string]l1Entry
	now func() time.Time
}

func newL1() *l1Cache { return &l1Cache{m: make(map[string]l1Entry), now: time.Now} }

// get 返回键对应的 json 字节与命中标志（过期不算命中）。
func (c *l1Cache) get(key string) ([]byte, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.m[key]
	if !ok || !c.now().Before(e.expires) {
		return nil, false
	}
	return e.val, true
}

// set 存入 val 的副本，避免调用方复用底层数组污染缓存。
func (c *l1Cache) set(key string, val []byte) {
	cp := make([]byte, len(val))
	copy(cp, val)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = l1Entry{val: cp, expires: c.now().Add(l1TTL)}
}

// del 删除一批键（失效驱逐）。
func (c *l1Cache) del(keys ...string) {
	if len(keys) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		delete(c.m, k)
	}
}

// drain 清空整张表并返回清掉的键（含已过期的）。
func (c *l1Cache) drain() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]string, 0, len(c.m))
	for k := range c.m {
		keys = append(keys, k)
	}
	c.m = make(map[string]l1Entry)
	return keys
}

// Cache 编排 L1（本进程内存）+ L2（redis，跨进程共享 + 失效总线）。
// 一个进程构造一个共享实例，供所有资源仓储复用。
type Cache struct {
	rdb       *redis.Client
	l1        *l1Cache
	namespace string // L2 键前缀：cache:v<数据库结构版本>:
	channel   string // 失效总线 redis pub/sub channel

	// gen 是本进程见过的失效次数（本进程写与收到的广播都算）。回源前记下，回填前核对：
	// 回源期间发生过失效，读到的可能是失效之前的旧值，不回填。
	gen atomic.Uint64

	hooksMu sync.RWMutex
	hooks   []func(ctx context.Context, keys []string) // 跨进程失效后置回调（见 OnInvalidate）
}

// OnInvalidate 注册跨进程失效的后置回调：Subscribe 收到失效消息、清完本进程 L1+L2 后，
// 按注册序同步触发每个回调，并把本次失效的键列表传入。
//
// 用于「清缓存不够、还要主动重建运行期状态」的场景——典型是 proxy 进程收到 proxy_filter
// 失效后，立即重读 settingstore 重建过滤链并原子换入（Server.SwapFilter）。回调应快速返回
// （重活自行起 goroutine），且自行按键前缀判断是否与己相关（无脑触发，回调侧过滤）。
func (c *Cache) OnInvalidate(fn func(ctx context.Context, keys []string)) {
	c.hooksMu.Lock()
	c.hooks = append(c.hooks, fn)
	c.hooksMu.Unlock()
}

// fireHooks 按注册序同步调用所有失效回调。
func (c *Cache) fireHooks(ctx context.Context, keys []string) {
	c.hooksMu.RLock()
	hooks := c.hooks
	c.hooksMu.RUnlock()
	for _, fn := range hooks {
		fn(ctx, keys)
	}
}

// New 构造共享多级缓存。schemaVersion 是数据库结构版本（db.SchemaVersion），决定 L2 的命名空间。
func New(rdb *redis.Client, schemaVersion uint) *Cache {
	return &Cache{rdb: rdb, l1: newL1(), namespace: fmt.Sprintf("cache:v%d:", schemaVersion), channel: invalidateChannel}
}

// l2Key 把逻辑键映射到 L2 的实际键（加数据库结构版本命名空间）。L1 与失效消息用逻辑键。
func (c *Cache) l2Key(key string) string { return c.namespace + key }

// genKey 是 L2 的失效代际计数：任一进程每次失效都把它加一。回填 L2 以它仍等于回源前读到的
// 值为前置——别的进程在本进程回源期间写库并失效，本进程的回填可能早于收到它的广播。
// 一个命名空间一个计数：失效只发生在配置写入时，粒度粗一点只是偶尔少回填一次。
func (c *Cache) genKey() string { return c.namespace + "gen" }

// fillIfUnchanged 在代际计数仍等于 ARGV[1] 时写入全部键（ARGV[2] 为值、ARGV[3] 为毫秒 TTL），
// 返回是否写入。读计数与写值在一个脚本里，中间插不进失效。
var fillIfUnchanged = redis.NewScript(`
local cur = redis.call('GET', KEYS[1]) or ''
if cur ~= ARGV[1] then return 0 end
for i = 2, #KEYS do redis.call('SET', KEYS[i], ARGV[2], 'PX', ARGV[3]) end
return 1`)

// ReadThrough 是多级读的统一泛型骨架：L1 命中即返 → L2（同键）命中回填 L1 → 事实源
// 经 load 加载后回填 L1+L2。fillKeys 返回该值应写入的全部缓存键（如一条场景的 code/id 双键）。
// 回填以读之前记下的失效代际未变为前置（本进程见过的失效与 L2 的代际计数各核一道）：
// 读的过程中发生了失效，这次读到的值照常返回，但不进缓存。
func ReadThrough[T any](
	ctx context.Context, c *Cache, primaryKey string,
	fillKeys func(T) []string, load func(context.Context) (T, error),
) (T, error) {
	var zero T
	// L1
	if b, ok := c.l1.get(primaryKey); ok {
		return decode[T](b, zero)
	}
	localGen := c.gen.Load()
	// L2 的代际要在读 L2 之前取：取在之后，读到旧 L2 与写方删 L2、加代际之间的失效会被漏掉
	remoteGen, genErr := c.rdb.Get(ctx, c.genKey()).Result()
	if errors.Is(genErr, redis.Nil) {
		remoteGen, genErr = "", nil
	}
	// L2
	if b, err := c.rdb.Get(ctx, c.l2Key(primaryKey)).Bytes(); err == nil {
		c.fillL1(localGen, b, []string{primaryKey})
		return decode[T](b, zero)
	}
	// 事实源
	v, err := load(ctx)
	if err != nil {
		return zero, err
	}
	c.fillGuarded(ctx, localGen, remoteGen, genErr, v, fillKeys(v))
	return v, nil
}

// fillGuarded 把回源读到的值回填 L1+L2，以读之前记下的失效代际未变为前置；回填失败不致命
// （值照常返回给调用方，下次读再回填）。genErr 非空表示读 L2 代际时 Redis 不可用：L2 写不进去、
// 跨进程的失效也收不到，只按本进程的代际回填 L1。
func (c *Cache) fillGuarded(ctx context.Context, localGen uint64, remoteGen string, genErr error, v any, keys []string) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if genErr != nil {
		c.fillL1(localGen, b, keys)
		return
	}
	l2Keys := make([]string, 0, len(keys)+1)
	l2Keys = append(l2Keys, c.genKey())
	for _, k := range keys {
		l2Keys = append(l2Keys, c.l2Key(k))
	}
	if ok, err := fillIfUnchanged.Run(ctx, c.rdb, l2Keys, remoteGen, b, l2TTL.Milliseconds()).Bool(); err == nil && ok {
		c.fillL1(localGen, b, keys)
	}
}

// fillL1 在本进程的失效代际仍为 gen 时把值写入 L1。
func (c *Cache) fillL1(gen uint64, b []byte, keys []string) {
	if c.gen.Load() != gen {
		return
	}
	for _, k := range keys {
		c.l1.set(k, b)
	}
}

// decode 把缓存字节反序列化为 T；失败返回 zero + err。
func decode[T any](b []byte, zero T) (T, error) {
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return zero, err
	}
	return v, nil
}

// Fill 把值 json 编码后无条件写入给定的全部 L1+L2 键（L2 带兜底 TTL）——测试预热用；
// 读路径的回填经 ReadThrough（带失效代际前置）。缓存失败不致命（下次读重试）。
func (c *Cache) Fill(ctx context.Context, v any, keys []string) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	for _, k := range keys {
		c.l1.set(k, b)
		_ = c.rdb.Set(ctx, c.l2Key(k), b, l2TTL).Err()
	}
}

// DropL1 只清本地 L1 层（保留共享 L2）——供诊断 / 测试模拟「本进程冷启但 L2 仍热」。
func (c *Cache) DropL1(keys ...string) { c.l1.del(keys...) }

// L1Has 报告键是否命中本地 L1 层。诊断 / 测试用（断言失效是否生效）。
func (c *Cache) L1Has(key string) bool {
	_, ok := c.l1.get(key)
	return ok
}
