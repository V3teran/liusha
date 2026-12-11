package agent

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/overridestore"
)

// Store 持久化 agent 的用户层（agent_override）。
type Store struct {
	pool      *pgxpool.Pool
	overrides overridestore.Table
}

// NewStore 用 pgxpool 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool:      pool,
		overrides: overridestore.Table{Pool: pool, Name: "agent_override", Key: "agent_code"},
	}
}

// Overrides 读出全部 agent 的用户层（code → 用户层；未自定义的 agent 不出现）。
func (s *Store) Overrides(ctx context.Context) (map[string]override.Overrides, error) {
	return s.overrides.All(ctx)
}

// UpdateOverrides 在锁行事务内用 fn 计算并写回某 agent 的用户层。
func (s *Store) UpdateOverrides(ctx context.Context, code string, fn func(override.Overrides) (override.Overrides, error)) (override.Overrides, error) {
	return s.overrides.Update(ctx, code, func(_ context.Context, _ pgx.Tx, cur override.Overrides) (override.Overrides, error) {
		return fn(cur)
	})
}

// UpdateOverridesTx 在调用方事务内修改某 agent 的用户层（与其它写入原子落定）。
func (s *Store) UpdateOverridesTx(ctx context.Context, tx pgx.Tx, code string, fn func(override.Overrides) (override.Overrides, error)) (override.Overrides, error) {
	return s.overrides.UpdateTx(ctx, tx, code, func(_ context.Context, _ pgx.Tx, cur override.Overrides) (override.Overrides, error) {
		return fn(cur)
	})
}

// Begin 开启事务（跨 agent 用户层与其它表的原子修改用）。
func (s *Store) Begin(ctx context.Context) (pgx.Tx, error) { return s.pool.Begin(ctx) }
