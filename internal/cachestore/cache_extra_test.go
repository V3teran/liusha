package cachestore

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 回填与诊断的边界：不可序列化的值不回填（值照常返回）、本地代际推进后在途回填落空、
// DropL1 只清本层（模拟本进程冷启但共享层仍热）、Redis 不可用时广播失败如实上抛。

type fixed[T any] struct{ v T }

func (f fixed[T]) load(context.Context) (T, error) { return f.v, nil }

func TestFillGuarded_UnserializableValueStillReturned(t *testing.T) {
	c := newTestCache(t)
	ctx := t.Context()

	// 值带 channel（json 编不开）：回填放弃，但读照常把它交给调用方
	got, err := ReadThrough[any](ctx, c, "k",
		func(any) []string { return []string{"k"} },
		func(context.Context) (any, error) { return make(chan int), nil })
	require.NoError(t, err)
	_, ok := got.(chan int)
	assert.True(t, ok, "不可序列化的值原样返回")
}

func TestFillL1_GenerationAdvancedDropsLateFill(t *testing.T) {
	c := newTestCache(t)
	gen := c.gen.Load()
	c.fillL1(gen+1, []byte(`"迟到"`), []string{"k"})
	assert.False(t, c.L1Has("k"), "代际已推进：迟到的回填落空")
	c.fillL1(gen, []byte(`"当下"`), []string{"k"})
	assert.True(t, c.L1Has("k"), "代际一致照常回填")
}

func TestDropL1_ClearsLocalOnly(t *testing.T) {
	c := newTestCache(t)
	ctx := t.Context()
	v, err := ReadThrough(ctx, c, "k",
		func(string) []string { return []string{"k"} },
		func(context.Context) (string, error) { return "v", nil })
	require.NoError(t, err)
	assert.Equal(t, "v", v)
	assert.True(t, c.L1Has("k"), "首次读回填了 L1")

	// 本进程冷启（L1 清空）但共享层仍热：再读直接从 L2 命中，不回源
	c.DropL1("k")
	assert.False(t, c.L1Has("k"))
	hit, err := ReadThrough(ctx, c, "k",
		func(string) []string { return []string{"k"} },
		func(context.Context) (string, error) { return "", errors.New("L2 仍热时不应回源") })
	require.NoError(t, err)
	assert.Equal(t, "v", hit)
	assert.True(t, c.L1Has("k"), "L2 命中后回填 L1")
}

func TestPublish_EmptyKeysNoop(t *testing.T) {
	c := newTestCache(t)
	assert.NoError(t, c.publish(t.Context(), nil), "空批次不发起广播")
}

func TestInvalidate_RedisDownReportsError(t *testing.T) {
	c := newTestCache(t)
	_ = c.rdb.Close() // 直接关闭连接：广播失败如实上抛（调用方写路径据此记日志）
	err := c.Invalidate(context.Background(), "k")
	require.Error(t, err)
}
