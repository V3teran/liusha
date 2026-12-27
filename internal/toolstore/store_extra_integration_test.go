//go:build integration

package toolstore

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// kind 不合法的目录写不进去（库的 CHECK 约束兜底，两套体系之外没有第三种）。
func TestStore_UpsertRejectsUnknownKind(t *testing.T) {
	s := New(dbtest.NewPgPool(t))
	err := s.Upsert(t.Context(), Definition{Name: "nmap", Kind: Kind("bogus"), Description: "d"})
	require.Error(t, err, "kind 的 CHECK 约束应拒绝未知体系")
}

// 扫不动的行让 List 与 Get 报错而不是带出残缺数据：把 synced_at 清成 NULL（列允许后），
// 统一扫描点 scan 读不回时间即失败。
func TestStore_ScanFailureSurfacesAsError(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := New(pool)
	upsertN(t, s, Definition{Name: "nmap", Kind: KindCLI, Description: "d", SortOrder: 1})

	_, err := pool.Exec(ctx, "ALTER TABLE tool ALTER COLUMN synced_at DROP NOT NULL")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "UPDATE tool SET synced_at = NULL")
	require.NoError(t, err)

	_, err = s.List(ctx, ListParams{})
	require.Error(t, err, "NULL 的 synced_at 扫不进时间字段，List 应报错")

	_, err = s.Get(ctx, "nmap")
	require.Error(t, err, "Get 走同一个扫描点，同样报错")
}

// Reconcile 幂等：目录表是代码同步出的副本，连跑两次行集与计数不变，synced_at 只随重跑刷新。
func TestReconcile_IsIdempotent(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))

	added1, _, err := Reconcile(ctx, s, manifest.Default())
	require.NoError(t, err)
	require.Positive(t, added1, "首次同步种下全部出厂工具")

	rows1, err := s.List(ctx, ListParams{})
	require.NoError(t, err)

	added2, pruned2, err := Reconcile(ctx, s, manifest.Default())
	require.NoError(t, err)
	assert.Equal(t, added1, added2, "第二次同步按同样的事实源重写，计数不变")
	assert.Zero(t, pruned2, "没有可清理的下线工具")

	rows2, err := s.List(ctx, ListParams{})
	require.NoError(t, err)
	require.Len(t, rows2, len(rows1))
	for i := range rows1 {
		assert.Equal(t, rows1[i].Name, rows2[i].Name, "行集按同一稳定序重复出现")
		assert.Equal(t, rows1[i].Kind, rows2[i].Kind)
		assert.Equal(t, rows1[i].SortOrder, rows2[i].SortOrder)
	}
}

// failKindDeleteTrigger 在隔离库里装一个触发器：删除指定体系的行就抛错——
// 用确定性的库级故障模拟「清理下线工具时删除失败」。
func failKindDeleteTrigger(t *testing.T, pool *pgxpool.Pool, kind string) {
	t.Helper()
	fn, trig := "raise_delete_"+kind, "fail_delete_"+kind
	_, err := pool.Exec(t.Context(), `
		CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.kind = '`+kind+`' THEN
				RAISE EXCEPTION '测试注入：删除 % 体系的行失败', OLD.kind;
			END IF;
			RETURN OLD;
		END $$`)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(),
		"CREATE TRIGGER "+trig+" BEFORE DELETE ON tool FOR EACH ROW EXECUTE FUNCTION "+fn+"()")
	require.NoError(t, err)
}

// 分类未在清单 categories 里声明时，显示名回退用分类代码本身（工具页不至于显示空串）。
func TestReconcile_UndeclaredCategoryFallsBackToCode(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))
	m := &manifest.ToolManifest{
		Tools: []manifest.Tool{{Name: "lone-tool", Category: "undeclared", Description: "d"}},
	}

	added, pruned, err := Reconcile(ctx, s, m)
	require.NoError(t, err)
	assert.Equal(t, len(registry.FunctionToolCatalog)+1, added, "function 体系照常全量同步，cli 只多这 1 条")
	assert.Zero(t, pruned)

	got, err := s.List(ctx, ListParams{Kind: KindCLI})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "undeclared", got[0].CategoryName, "回退显示名 = 分类代码")
	assert.Equal(t, "undeclared", got[0].Category)
}

// Reconcile 在 function 体系清理下线工具失败时带着体系前缀整批返回。
func TestReconcile_FunctionPruneFailureStopsWithPrefix(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := New(pool)
	upsertN(t, s, Definition{Name: "retired-fn", Kind: KindFunction, Description: "d", SortOrder: 1})
	failKindDeleteTrigger(t, pool, "function")

	_, _, err := Reconcile(ctx, s, manifest.Default())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reconcile prune function", "失败点在 function 体系的清理")
}

// Reconcile 在 cli 体系清理下线工具失败时带着体系前缀整批返回。
func TestReconcile_CliPruneFailureStopsWithPrefix(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := New(pool)
	upsertN(t, s, Definition{Name: "retired-cli", Kind: KindCLI, Description: "d", SortOrder: 1})
	failKindDeleteTrigger(t, pool, "cli")

	_, _, err := Reconcile(ctx, s, manifest.Default())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reconcile prune cli", "失败点在 cli 体系的清理")
}
