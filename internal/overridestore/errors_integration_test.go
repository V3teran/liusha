//go:build integration

package overridestore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/override"
)

// 存储访问失败如实上抛、不留半份读数：表名不存在（事实源的装配错误）、连接已关闭（进程收尾后
// 的迟到访问）都报得出是哪张表。
func TestTable_StorageErrorsSurface(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)

	t.Run("表名不存在", func(t *testing.T) {
		ghost := Table{Pool: pool, Name: "no_such_table", Key: "k"}
		_, err := ghost.All(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "读 no_such_table")

		_, err = ghost.Get(ctx, "executor")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no_such_table")

		_, err = ghost.Update(ctx, "executor", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
			return override.Overrides{}, nil
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no_such_table")
	})

	t.Run("连接池已关闭", func(t *testing.T) {
		closed := dbtest.NewPgPool(t)
		closed.Close()
		table := Table{Pool: closed, Name: "agent_override", Key: "agent_code"}
		_, err := table.All(ctx)
		require.Error(t, err)
		_, err = table.Get(ctx, "executor")
		require.Error(t, err)
		_, err = table.Update(ctx, "executor", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
			return override.Overrides{}, nil
		})
		require.Error(t, err, "开事务失败要报错")
	})
}

// 资源级锁的写入协议里，事务自身的失败各自有出口：锁打不上、提交失败都报错且不当作写成了。
func TestTable_TransactionFailuresSurface(t *testing.T) {
	ctx := t.Context()
	table := testTable(t)

	// 已提交的事务打不了锁：UpdateTx 的锁步骤报错。
	tx, err := table.Pool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	_, err = table.UpdateTx(ctx, tx, "executor", func(_ context.Context, _ pgx.Tx, _ override.Overrides) (override.Overrides, error) {
		return override.Overrides{}, nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "锁 agent_override")

	// fn 自己把事务提前结束，协议内的收尾写入做不成：报错，不交回「写入成功」的假象。
	// （Update 的 Commit 失败分支没有独立的到达路径：任何能打死提交的故障，先打死协议里
	// 排在它前面的 UPDATE——pgx 在每条语句上都检查上下文，实测取消与提前提交都到不了 Commit。）
	_, err = table.Update(ctx, "monitor", func(_ context.Context, tx pgx.Tx, _ override.Overrides) (override.Overrides, error) {
		return sampleOverrides(), tx.Commit(ctx)
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "写 agent_override")
}
