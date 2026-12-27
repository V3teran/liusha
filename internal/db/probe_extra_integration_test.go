//go:build integration

package db

import (
	"context"
	"testing"
	"time"

	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/containertest"
)

// startRedis 起一次性 Redis 容器，返回 Ping 通过的客户端。
func startRedis(t *testing.T) *redis.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	c, err := containertest.Start(ctx, func(ctx context.Context) (*tcredis.RedisContainer, error) {
		return tcredis.Run(ctx, "redis:8")
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Terminate(context.Background()) }) //nolint:usetesting // Cleanup 跑在 t.Context() 取消之后
	addr, err := c.ConnectionString(ctx)
	require.NoError(t, err)
	opt, err := redis.ParseURL(addr)
	require.NoError(t, err)
	r := redis.NewClient(opt)
	require.NoError(t, r.Ping(ctx).Err())
	return r
}

// 连不上的库：建池在 Ping 处报错并关掉连接，不留半开的池。
func TestNewPgPool_PingFailureClosesPool(t *testing.T) {
	pool, err := NewPgPool(t.Context(), config.PostgresConfig{
		URL:      "postgres://liusha:liusha@127.0.0.1:1/liusha?sslmode=disable",
		MaxConns: 2, MinConns: 1, ConnectTimeoutSeconds: 1,
	}, zerolog.Nop())
	require.Error(t, err)
	assert.Nil(t, pool)
	assert.Contains(t, err.Error(), "ping pg")
}

// 空库的迁移器：当前版本是 0（golang-migrate 的 NilVersion 按空库交出）；迁移器关闭不报错。
func TestMigrator_FreshDatabaseVersionIsZero(t *testing.T) {
	mg, err := NewMigrator(startPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = mg.Close() })
	v, err := mg.Version()
	require.NoError(t, err)
	assert.Zero(t, v)
}

// 迁到不存在的版本是确定性失败：错误说明原因，不悄悄当作「无事发生」。
func TestMigrator_ToUnknownVersionFails(t *testing.T) {
	mg, err := NewMigrator(startPostgres(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = mg.Close() })
	err = mg.To(999999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "执行迁移")
}

// dirty 库连版本迁移都被拒：半成品结构不能按某个版本使用，错误给出人工修复的指引。
func TestMigrator_ToRefusesDirtyDatabase(t *testing.T) {
	dsn := startPostgres(t)
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	_, err = conn.Exec(t.Context(), `CREATE TABLE schema_migrations (version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL);
		INSERT INTO schema_migrations VALUES (196, true)`)
	require.NoError(t, err)
	require.NoError(t, conn.Close(t.Context()))

	mg, err := NewMigrator(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mg.Close() })

	// Version 与 To 同一口径：dirty 即拒绝。
	_, verr := mg.Version()
	require.Error(t, verr)
	assert.Contains(t, verr.Error(), "dirty")
	require.Error(t, mg.To(300))
}

// SchemaVersion 的版本号越界（version < 0）不合法：读数直接报错，不交回一个错的版本。
func TestSchemaVersion_NegativeVersionIsRejected(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, Migrate(ctx, dsn, zerolog.Nop()))
	_, err = pool.Exec(ctx, `UPDATE schema_migrations SET version = -1`)
	require.NoError(t, err)
	_, err = SchemaVersion(ctx, pool)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "不合法")
}

// 探测入口照实交回读数：PostgreSQL（版本、连接占用）与 Redis（版本、内存），
// DataStores 的两个包装走同一条路。miniredis 的 INFO 不认分节参数，Redis 用真容器。
func TestDataStores_ProbeBoth(t *testing.T) {
	ctx := t.Context()
	dsn := startPostgres(t)
	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	r := startRedis(t)
	d := DataStores{Pool: pool, Redis: r}

	pg, err := d.Postgres(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, pg.Version)
	assert.NotContains(t, pg.Version, " ", "版本只留版本号")
	assert.Positive(t, pg.MaxConnections)

	rs, err := d.RedisStatus(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, rs.Version)
	assert.Positive(t, rs.UsedMemory)
}
