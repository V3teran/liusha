package db

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/config"
)

// miniredisRun 起一个随测试结束关闭的内存 Redis 客户端。
func miniredisRun(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// NewPgPool 的配置错误当场报、不碰数据库：连接串缺失与写错、连接数超出范围各有明确原因。
func TestNewPgPool_RejectsBadConfig(t *testing.T) {
	for name, cfg := range map[string]config.PostgresConfig{
		"缺连接串":    {},
		"连接串写错":   {URL: "postgres://user:pw@no-such-host.invalid:5432/db?sslmode=disable&port=not-a-number"},
		"连接数超范围":  {URL: "postgres://127.0.0.1:1/db", MaxConns: math.MaxInt32 + 1},
		"暖连接数超范围": {URL: "postgres://127.0.0.1:1/db", MinConns: math.MaxInt32 + 1},
	} {
		t.Run(name, func(t *testing.T) {
			pool, err := NewPgPool(t.Context(), cfg, zerolog.Nop())
			require.Error(t, err)
			assert.Nil(t, pool)
		})
	}
}

// 连不上时 Ping 失败并交回明确错误，池不留半开资源。
func TestNewRedis_PingFailure(t *testing.T) {
	c, err := NewRedis(t.Context(), config.RedisConfig{URL: "redis://127.0.0.1:1/0", DialTimeoutSeconds: 1, ReadTimeoutSeconds: 1, WriteTimeoutSeconds: 1})
	require.Error(t, err)
	assert.Nil(t, c)
	assert.Contains(t, err.Error(), "ping redis")
}

// 没配 redis.url 时报缺失；连不上是另一种错（带地址）。
func TestNewRedis_MissingURL(t *testing.T) {
	_, err := NewRedis(t.Context(), config.RedisConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redis.url 未配置")
}

// Migrate 的连接串缺失在打开库之前就报：不留下半初始化的迁移器。
func TestMigrate_MissingURL(t *testing.T) {
	err := Migrate(t.Context(), "", zerolog.Nop())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "postgres.url 未配置")
}

// ScrubJSONB 对空输入原样返回；对象键里的 NUL 连键带值剔除（jsonb 的拒收不区分键与值）。
func TestScrubJSONB_EmptyAndObjectKeys(t *testing.T) {
	if got := ScrubJSONB(nil); len(got) != 0 {
		t.Fatalf("空输入应原样返回，得 %q", got)
	}
	got := json.RawMessage(ScrubJSONB([]byte(`{"bad\u0000key":"v","ok":1}`)))
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(got, &m))
	assert.Len(t, m, 1, "带 NUL 的键连键带值剔除")
	assert.JSONEq(t, "1", string(m["ok"]))
}

// Redis 不可达时探测报错，不交回一份零值读数（miniredis 的 INFO 不认分节参数，
// 「读版本与内存」的成功路径由起真容器的 TestNewRedis_Ping 覆盖）。
func TestProbeRedis_ErrorsWhenUnreachable(t *testing.T) {
	mr := miniredisRun(t)
	_ = mr.Close()
	_, err := ProbeRedis(t.Context(), mr)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "探测 Redis") || strings.Contains(err.Error(), "读 Redis INFO"))
}
