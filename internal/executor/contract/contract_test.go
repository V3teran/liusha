package contract

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/repro"
)

// Render：nil 注册表按默认（内置 steps）渲染；带形状注册表时正文之后拼上形状自描述契约；
// 核心正文本身不变。
func TestRender(t *testing.T) {
	core := Render(nil)
	assert.Contains(t, core, "observations", "核心契约正文")
	assert.Contains(t, core, `kind = "steps"`, "默认注册表含内置 steps 的形状契约")

	withShape := Render(repro.NewRegistry())
	assert.Equal(t, core, withShape, "默认注册表与 nil 渲染一致")
}

// 正文末尾没有多余空行（TrimRight 再拼形状段）。
func TestRenderTrimmed(t *testing.T) {
	require.NotContains(t, Render(nil), "\n\n\n")
}

// 零值注册表（未注册任何形状）：形状段为空，只回核心正文。
func TestRenderEmptyRegistry(t *testing.T) {
	assert.Equal(t, Text, Render(&repro.Registry{}))
}
