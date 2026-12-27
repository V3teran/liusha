//go:build integration

package builtinsync

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
)

// 出厂下线的处置有两条路：否决钩子报错则整个同步失败（行原样保留）；钩子说留就转自建
// （内容保留、基线清除），不删用户的行。
func TestSync_RetireHooks(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	ctx := t.Context()
	tbl := Table{Name: "scenario"}
	seed := SeedRow{Code: "bsync-seed-one", Name: "一号", Description: "", Body: "正文一号"}

	done, err := Sync(ctx, pool, tbl, []SeedRow{seed}, nil)
	require.NoError(t, err)
	require.Len(t, done, 1)

	boom := errors.New("钩子拒绝")
	_, err = Sync(ctx, pool, tbl, nil, func(context.Context, pgx.Tx, string) (bool, error) { return false, boom })
	require.ErrorIs(t, err, boom)
	assertRowBuiltin(t, pool, "bsync-seed-one", true, "同步失败的批次不留下线")

	_, err = Sync(ctx, pool, tbl, nil, func(context.Context, pgx.Tx, string) (bool, error) { return true, nil })
	require.NoError(t, err)
	assertRowDetached(t, pool, "bsync-seed-one")
}

// 恢复只对「被用户删除的内置行」成立：还在的内置行恢复不了。
func TestRestore_Guards(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	ctx := t.Context()
	tbl := Table{Name: "scenario"}
	seed := SeedRow{Code: "bsync-seed-two", Name: "二号", Description: "", Body: "正文二号"}
	_, err := Sync(ctx, pool, tbl, []SeedRow{seed}, nil)
	require.NoError(t, err)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	err = tbl.Restore(ctx, tx, seed) // 还在的内置行不是「被删除的内置项」
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// assertRowBuiltin 断言一行仍是出厂内置（同步失败的批次原样保留）。
func assertRowBuiltin(t *testing.T, pool *pgxpool.Pool, code string, builtin bool, msg string) {
	t.Helper()
	var isBuiltin bool
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT is_builtin FROM scenario WHERE code = $1`, code).Scan(&isBuiltin))
	assert.Equal(t, builtin, isBuiltin, msg)
}

// assertRowDetached 断言一行已转自建：is_builtin=false、基线清除、删除标记清掉。
func assertRowDetached(t *testing.T, pool *pgxpool.Pool, code string) {
	t.Helper()
	var isBuiltin bool
	var seedHash *string
	var deleted bool
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT is_builtin, seed_hash, deleted_at IS NOT NULL FROM scenario WHERE code = $1`,
		code).Scan(&isBuiltin, &seedHash, &deleted))
	assert.False(t, isBuiltin)
	assert.Nil(t, seedHash)
	assert.False(t, deleted)
}
