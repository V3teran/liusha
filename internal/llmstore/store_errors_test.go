package llmstore

import (
	"context"
	"errors"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/cachestore"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
)

var errBoom = errors.New("库炸了")

// newErrTestStore 用 miniredis + 给定底层 store 构造 Store（errStore/listErrStore 不内嵌 *fakeLLM 之外
// 的类型，复用不了 newLLMTestStore 的具体参数）。
func newErrTestStore(t *testing.T, db llmStore) *Store {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return newWithStore(db, cachestore.New(rdb, 0))
}

// errStore 是底层只报错的 llmStore：缓存层的读与写都要把事实源的失败如实交回调用方。
type errStore struct {
	*fakeLLM
	err error
}

func (f *errStore) CreateProvider(context.Context, llmconfig.ProviderParams) (llmconfig.Provider, error) {
	return llmconfig.Provider{}, f.err
}
func (f *errStore) UpdateProvider(context.Context, llmconfig.ProviderParams) (llmconfig.Provider, error) {
	return llmconfig.Provider{}, f.err
}
func (f *errStore) DeleteProvider(context.Context, string) (llmconfig.Provider, error) {
	return llmconfig.Provider{}, f.err
}
func (f *errStore) GetProvider(context.Context, string) (llmconfig.Provider, error) {
	return llmconfig.Provider{}, f.err
}
func (f *errStore) ListProviders(context.Context, bool) ([]llmconfig.Provider, error) {
	return nil, f.err
}
func (f *errStore) ListPoolMembers(context.Context) ([]llmconfig.PoolMember, error) {
	return nil, f.err
}
func (f *errStore) SetPool(context.Context, string, []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error) {
	return nil, f.err
}
func (f *errStore) ClearPool(context.Context, string) ([]llmconfig.PoolMember, error) {
	return nil, f.err
}
func (f *errStore) UpsertRetrievalModel(context.Context, llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error) {
	return llmconfig.RetrievalModel{}, f.err
}
func (f *errStore) ClearRetrievalKey(context.Context) (bool, error) {
	return false, f.err
}

// 底层读失败时，池快照、两个列表与单条 provider 读都如实报错，不交回一份空的配置。
func TestReads_PropagateStoreErrors(t *testing.T) {
	ctx := t.Context()
	s := newErrTestStore(t, &errStore{fakeLLM: &fakeLLM{}, err: errBoom})

	_, err := s.Pools(ctx)
	require.ErrorIs(t, err, errBoom, "池快照要穿透成员列表读的失败")
	_, err = s.ListPoolMembers(ctx)
	require.ErrorIs(t, err, errBoom)
	_, err = s.ListProviders(ctx, false)
	require.ErrorIs(t, err, errBoom)
	_, err = s.ProviderByCode(ctx, "glm")
	require.ErrorIs(t, err, errBoom)
}

// 底层写失败时，各写方法如实报错：调用方（HTTP 层）据此回错，缓存保持原样不失效。
func TestWrites_PropagateStoreErrors(t *testing.T) {
	ctx := t.Context()
	s := newErrTestStore(t, &errStore{fakeLLM: &fakeLLM{}, err: errBoom})

	for name, run := range map[string]func() error{
		"新建 provider": func() error { _, err := s.CreateProvider(ctx, llmconfig.ProviderParams{Code: "p"}); return err },
		"更新 provider": func() error { _, err := s.UpdateProvider(ctx, llmconfig.ProviderParams{Code: "p"}); return err },
		"删除 provider": func() error { _, err := s.DeleteProvider(ctx, "p"); return err },
		"替换模型池":       func() error { _, err := s.SetPool(ctx, "planner", nil); return err },
		"清空模型池":       func() error { _, err := s.ClearPool(ctx, "planner"); return err },
		"保存检索模型":      func() error { _, err := s.SetRetrievalModel(ctx, llmconfig.RetrievalParams{}); return err },
		"清除检索密钥":      func() error { _, err := s.ClearRetrievalKey(ctx); return err },
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, run(), errBoom, "底层写失败要穿透到调用方")
		})
	}
}

// 路由解析：行已停用是「未配置」——路由据此降级，不当成故障重试；行读不到是读取故障，原样上抛。
func TestGetProviderSpec_MissingAndDisabledRows(t *testing.T) {
	ctx := t.Context()
	a := newErrTestStore(t, &errStore{fakeLLM: &fakeLLM{}, err: errBoom}).AsRouterStore(plainCipher{})
	_, err := a.GetProviderSpec(ctx, "gone")
	require.ErrorIs(t, err, errBoom, "读取故障是故障，不冒充未配置")

	f := &fakeLLM{providers: []llmconfig.Provider{{Code: "off", Enabled: false}}}
	_, err = newLLMTestStore(t, f).AsRouterStore(plainCipher{}).GetProviderSpec(ctx, "off")
	require.ErrorIs(t, err, fwllm.ErrNotConfigured, "停用与缺密钥同为未配置")
}

// SameAccount 认不出自己这一行（读不到、密钥缺失）就不提示：保存本身不受影响。
func TestSameAccount_UnrecognizableSelfMeansNoHint(t *testing.T) {
	ctx := t.Context()
	s := newErrTestStore(t, &errStore{fakeLLM: &fakeLLM{}, err: errBoom})
	assert.Nil(t, s.SameAccount(ctx, "gone", plainCipher{}))

	// 本行没有密钥（密文与 env 皆空）同样认不出账号。
	keyless := &fakeLLM{providers: []llmconfig.Provider{{Code: "bare", Enabled: true}}}
	assert.Nil(t, newLLMTestStore(t, keyless).SameAccount(ctx, "bare", plainCipher{}))
}

// listErrStore 只有「读 provider 列表」失败，单条读照常：两份缓存各有各的事实源。
type listErrStore struct {
	*fakeLLM
	err error
}

func (f *listErrStore) ListProviders(context.Context, bool) ([]llmconfig.Provider, error) {
	return nil, f.err
}

// effectiveConcurrency 读不到列表时按本行声明生效：一道上限不因邻居读不到而失效，也不拦死调用。
func TestEffectiveConcurrency_ListUnavailableFallsBackToOwnRow(t *testing.T) {
	ctx := t.Context()
	mine := llmconfig.Provider{Code: "mine", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("k"), Concurrency: 5}
	spec, err := newErrTestStore(t, &listErrStore{fakeLLM: &fakeLLM{providers: []llmconfig.Provider{mine}}, err: errBoom}).
		AsRouterStore(plainCipher{}).GetProviderSpec(ctx, "mine")
	require.NoError(t, err, "自己这行的读取走单条键，不受列表故障牵连")
	assert.Equal(t, 5, spec.Concurrency)
}
