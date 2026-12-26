//go:build integration

package overridestore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/override"
)

func testTable(t *testing.T) Table {
	t.Helper()
	return Table{Pool: dbtest.NewPgPool(t), Name: "agent_override", Key: "agent_code"}
}

func sampleOverrides() override.Overrides {
	return override.Overrides{
		"max_iterations": override.Entry{Value: []byte("50"), Baseline: []byte("200")},
		"tools":          override.Entry{Added: []json.RawMessage{[]byte(`"nmap"`)}},
	}
}

// 用户自定义表的读写协议（agent 与系统设置共用）：未自定义返回空用户层；写入经资源级锁
// 「读 → 计算 → 写」，序列化往返不失真；用户层清空即删行——库里不留下空行；fn 报错
// 事务回滚、原值不变。
func TestTable_CRUDProtocol(t *testing.T) {
	ctx := t.Context()
	table := testTable(t)

	// 未自定义：空用户层（不报错）。
	got, err := table.Get(ctx, "executor")
	require.NoError(t, err)
	assert.Empty(t, got)

	// 写入：fn 读到当前层（首写为空），返回写入后的用户层。
	written, err := table.Update(ctx, "executor", func(_ context.Context, _ pgx.Tx, current override.Overrides) (override.Overrides, error) {
		assert.Empty(t, current, "首写时用户层为空")
		return sampleOverrides(), nil
	})
	require.NoError(t, err)
	assert.Len(t, written, 2)

	// 读回：字段往返不失真（Value / Baseline / 集合操作原样）。
	got, err = table.Get(ctx, "executor")
	require.NoError(t, err)
	assert.JSONEq(t, "50", string(got["max_iterations"].Value))
	assert.JSONEq(t, "200", string(got["max_iterations"].Baseline))
	assert.Len(t, got["tools"].Added, 1)

	// All：资源键 → 用户层。
	all, err := table.All(ctx)
	require.NoError(t, err)
	assert.Len(t, all["executor"], 2)

	// fn 报错：事务回滚，原值不变。
	_, err = table.Update(ctx, "executor", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
		return nil, errors.New("计算失败")
	})
	require.Error(t, err)
	got, err = table.Get(ctx, "executor")
	require.NoError(t, err)
	assert.Len(t, got, 2, "回滚后仍是原值")

	// 用户层清空即删行：库里不留下空行，再读是空用户层、All 里也没有这个键。
	_, err = table.Update(ctx, "executor", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
		return override.Overrides{}, nil
	})
	require.NoError(t, err)
	got, err = table.Get(ctx, "executor")
	require.NoError(t, err)
	assert.Empty(t, got)
	all, err = table.All(ctx)
	require.NoError(t, err)
	assert.NotContains(t, all, "executor")
}

// UpdateTx 在调用方事务内走同一协议，提交归调用方：同一事务里额外的写入随一起提交，
// fn 报错则调用方回滚、什么都没发生。
func TestTable_UpdateTxCallerCommits(t *testing.T) {
	ctx := t.Context()
	table := testTable(t)

	tx, err := table.Pool.Begin(ctx)
	require.NoError(t, err)
	_, err = table.UpdateTx(ctx, tx, "monitor", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
		return sampleOverrides(), nil
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	got, err := table.Get(ctx, "monitor")
	require.NoError(t, err)
	assert.Len(t, got, 2)

	// 回滚路径：fn 成功但调用方回滚——什么都不留。
	tx, err = table.Pool.Begin(ctx)
	require.NoError(t, err)
	_, err = table.UpdateTx(ctx, tx, "planner", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
		return sampleOverrides(), nil
	})
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))
	got, err = table.Get(ctx, "planner")
	require.NoError(t, err)
	assert.Empty(t, got)
}
