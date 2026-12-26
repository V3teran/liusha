//go:build integration

package toolstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// upsertN 造若干条工具目录。
func upsertN(t *testing.T, s *Store, defs ...Definition) {
	t.Helper()
	for _, d := range defs {
		require.NoError(t, s.Upsert(t.Context(), d))
	}
}

// List 的过滤（体系、模糊搜索）与分页；Count 与 List 同一过滤口径。
func TestStore_ListFiltersAndPagination(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))
	upsertN(t, s,
		Definition{Name: "nmap", Kind: KindCLI, Category: "recon", CategoryName: "侦察", Description: "网络扫描器", SortOrder: 1},
		Definition{Name: "ffuf", Kind: KindCLI, Category: "fuzz", CategoryName: "模糊测试", Description: "web fuzzer", SortOrder: 2},
		Definition{Name: "corpus_search", Kind: KindFunction, Category: "knowledge", CategoryName: "知识", Description: "检索知识库", SortOrder: 1},
	)
	t.Cleanup(func() {})

	// 全量：按 (kind, sort_order, name) 排序。
	all, err := s.List(ctx, ListParams{})
	require.NoError(t, err)
	require.Len(t, all, 3)
	assert.Equal(t, "nmap", all[0].Name, "CLI 在函数工具之前（kind 排序）")

	// 按体系过滤。
	cli, err := s.List(ctx, ListParams{Kind: KindCLI})
	require.NoError(t, err)
	require.Len(t, cli, 2)
	assert.Equal(t, "nmap", cli[0].Name, "同体系内按 sort_order 排序")

	// 模糊搜索：名称或描述。
	got, err := s.List(ctx, ListParams{Search: "nmap"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	got, err = s.List(ctx, ListParams{Search: "fuzzer"})
	require.NoError(t, err)
	require.Len(t, got, 1, "描述也参与匹配")
	assert.Equal(t, "ffuf", got[0].Name)

	// 分页：Limit/Offset。
	page1, err := s.List(ctx, ListParams{Kind: KindCLI, Limit: 1})
	require.NoError(t, err)
	require.Len(t, page1, 1)
	page2, err := s.List(ctx, ListParams{Kind: KindCLI, Limit: 1, Offset: 1})
	require.NoError(t, err)
	require.Len(t, page2, 1)
	assert.NotEqual(t, page1[0].Name, page2[0].Name)

	// Count 与 List 同一过滤口径。
	n, err := s.Count(ctx, ListParams{Kind: KindCLI})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	n, err = s.Count(ctx, ListParams{Search: "nmap"})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

// Get 按 name 读取；不存在的返回错误。
func TestStore_Get(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))
	upsertN(t, s, Definition{Name: "nmap", Kind: KindCLI, Category: "recon", Description: "扫描器", SortOrder: 1})

	got, err := s.Get(ctx, "nmap")
	require.NoError(t, err)
	assert.Equal(t, "nmap", got.Name)
	assert.Equal(t, KindCLI, got.Kind)

	_, err = s.Get(ctx, "no-such-tool")
	assert.Error(t, err)
}

// Upsert 覆盖全部字段并刷新 synced_at（reconcile 幂等的前提）。
func TestStore_UpsertOverwrites(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))
	upsertN(t, s, Definition{Name: "nmap", Kind: KindCLI, Category: "recon", CategoryName: "侦察", Description: "旧描述", SortOrder: 5})
	require.NoError(t, s.Upsert(ctx, Definition{Name: "nmap", Kind: KindCLI, Category: "recon", CategoryName: "侦察", Description: "新描述", SortOrder: 9}))

	got, err := s.Get(ctx, "nmap")
	require.NoError(t, err)
	assert.Equal(t, "新描述", got.Description)
	assert.Equal(t, 9, got.SortOrder)
}

// PruneExceptKind：按体系删除 keep 之外的行，另一体系不受影响；keep 为空视为「本体系无有效
// 目录」，直接返回不删（防误删全部行）。
func TestStore_PruneExceptKind(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))
	upsertN(t, s,
		Definition{Name: "nmap", Kind: KindCLI, Category: "recon", Description: "d", SortOrder: 1},
		Definition{Name: "gone-tool", Kind: KindCLI, Category: "recon", Description: "d", SortOrder: 2},
		Definition{Name: "corpus_search", Kind: KindFunction, Category: "knowledge", Description: "d", SortOrder: 1},
	)

	n, err := s.PruneExceptKind(t.Context(), KindCLI, []string{"nmap"})
	require.NoError(t, err)
	assert.Equal(t, 1, n, "删掉 keep 之外的一条")
	got, err := s.List(ctx, ListParams{})
	require.NoError(t, err)
	require.Len(t, got, 2, "另一体系（function）不受影响，只剩它与保留的 cli")

	n, err = s.PruneExceptKind(t.Context(), KindFunction, nil)
	require.NoError(t, err)
	assert.Zero(t, n, "keep 为空直接返回，防误删")
	got, err = s.List(ctx, ListParams{})
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

// Reconcile 的清理分支：目录里下线的工具被清掉，另一体系不受影响。
func TestReconcile_PrunesRetiredTools(t *testing.T) {
	ctx := t.Context()
	s := New(dbtest.NewPgPool(t))
	upsertN(t, s, Definition{Name: "retired-cli", Kind: KindCLI, Category: "recon", Description: "d", SortOrder: 1})
	m := &manifest.ToolManifest{
		Categories: []manifest.Category{{Code: "oob", Name: "带外回调检测", Order: 1}},
		Tools:      []manifest.Tool{{Name: "interactsh-client", Category: "oob", Description: "d"}},
	}

	added, updated, err := Reconcile(ctx, s, m)
	require.NoError(t, err)
	assert.Positive(t, added+updated)

	got, err := s.List(ctx, ListParams{Kind: KindCLI})
	require.NoError(t, err)
	for _, d := range got {
		assert.NotEqual(t, "retired-cli", d.Name, "目录里下线的工具被清掉")
	}
}
