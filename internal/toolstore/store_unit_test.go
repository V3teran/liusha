package toolstore

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// newClosedPool 构造一个立刻关闭的连接池：pgxpool.New 只解析连接串不建立连接，
// Close 之后所有读写都确定性地以「池已关闭」失败——用来走各持久化方法的错误分支，
// 不依赖环境里有没有真实数据库。
func newClosedPool(t *testing.T) *Store {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://liusha:liusha@127.0.0.1:1/liusha")
	require.NoError(t, err)
	pool.Close()
	return &Store{pool: pool}
}

func TestClosedStore_AllReadsAndWritesFail(t *testing.T) {
	ctx := t.Context()
	s := newClosedPool(t)

	_, err := s.List(ctx, ListParams{})
	require.Error(t, err, "关掉的池上 List 必然失败")

	_, err = s.Count(ctx, ListParams{Kind: KindCLI})
	require.Error(t, err, "关掉的池上 Count 必然失败")

	_, err = s.Get(ctx, "nmap")
	require.Error(t, err, "关掉的池上 Get 必然失败")

	err = s.Upsert(ctx, Definition{Name: "nmap", Kind: KindCLI, Description: "d"})
	require.Error(t, err, "关掉的池上 Upsert 必然失败")

	n, err := s.PruneExceptKind(ctx, KindCLI, []string{"nmap"})
	require.Error(t, err, "关掉的池上 PruneExceptKind 必然失败")
	assert.Zero(t, n)
}

// 过滤子句的拼装：无过滤为空串；体系、模糊搜索（先去首尾空白）、两者叠加各成一段 WHERE，
// 参数占位符按出现顺序编号。借关池的 List 走到它并核对最终行为。
func TestClosedStore_ListAppliesBuiltFilterBeforeFailing(t *testing.T) {
	ctx := t.Context()
	s := newClosedPool(t)

	// 直接核对拼出的子句与参数。
	where, args := buildFilter(ListParams{})
	assert.Empty(t, where)
	assert.Empty(t, args)

	where, args = buildFilter(ListParams{Kind: KindCLI, Search: "  "})
	assert.Equal(t, " WHERE kind=$1", where, "纯空白的搜索词去掉后不参与过滤")
	assert.Equal(t, []any{string(KindCLI)}, args)

	where, args = buildFilter(ListParams{Search: " 扫描 "})
	assert.Equal(t, " WHERE (name ILIKE $1 OR description ILIKE $1)", where, "同一搜索词同时比名称与描述，占一个占位符")
	require.Len(t, args, 1)
	assert.Contains(t, args[0], "扫描", "模式里带着原文")

	where, args = buildFilter(ListParams{Kind: KindFunction, Search: "abc"})
	assert.Equal(t, " WHERE kind=$1 AND (name ILIKE $2 OR description ILIKE $2)", where, "两段条件以 AND 连接，占位符顺序编号")
	assert.Len(t, args, 2)

	// 经 List 走同一条路：过滤先拼、查询后失败，两条错误分支互不影响。
	for _, p := range []ListParams{
		{},
		{Kind: KindCLI},
		{Search: "nmap"},
		{Kind: KindCLI, Search: "nmap", Limit: 10, Offset: 5},
	} {
		_, err := s.List(ctx, p)
		assert.Error(t, err, "参数 %+v 也应先拼过滤再在关池上失败", p)
	}
}

// keep 为空视为「本体系无有效目录」：直接返回零、不碰数据库（无需真实连接即可验证）。
func TestStore_PruneExceptKindWithEmptyKeepTouchesNothing(t *testing.T) {
	n, err := (&Store{}).PruneExceptKind(t.Context(), KindFunction, nil)
	require.NoError(t, err)
	assert.Zero(t, n)
}

// Reconcile 的 function 体系 upsert 失败：带着体系前缀整批返回，不继续后面的体系。
func TestReconcile_FunctionUpsertFailureStopsWithPrefix(t *testing.T) {
	s := newClosedPool(t)
	_, _, err := Reconcile(t.Context(), s, manifest.Default())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reconcile function tools", "失败点在 function 体系")
}

// Reconcile 的 cli 体系 upsert 失败：function 体系为空目录时干净跳过（prune 也不碰库），
// 失败点落在 cli 体系上。
func TestReconcile_CliUpsertFailureStopsWithPrefix(t *testing.T) {
	s := newClosedPool(t)
	orig := registry.FunctionToolCatalog
	registry.FunctionToolCatalog = nil
	t.Cleanup(func() { registry.FunctionToolCatalog = orig })

	_, _, err := Reconcile(t.Context(), s, &manifest.ToolManifest{
		Categories: []manifest.Category{{Code: "recon", Name: "侦察", Order: 1}},
		Tools:      []manifest.Tool{{Name: "nmap", Category: "recon", Description: "d"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reconcile cli tools", "失败点在 cli 体系")
}

// 错误信息保留底层原因（pgx 的池关闭错误），便于现场排查。
func TestClosedStore_ErrorsWrapUnderlyingCause(t *testing.T) {
	s := newClosedPool(t)
	_, err := s.List(t.Context(), ListParams{})
	require.Error(t, err)
	assert.Contains(t, strings.ToLower(err.Error()), "closed", "错误链上带着池已关闭的原因")
}
