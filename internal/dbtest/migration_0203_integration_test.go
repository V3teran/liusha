//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0203 uint = 203
const migration0204 uint = 204

// 迁移 0203：provider 的请求画像回填——auth_scheme 按协议标准方式（openai_compat → bearer、
// anthropic → x-api-key），output_limit_param 落缺省 max_tokens。
func TestMigration0203_AuthSchemeBackfill(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0203)

	seed := func(code, typ string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO llm_provider
			(code, type, base_url, default_model, supports_vision, context_window)
			VALUES ($1, $2, 'https://svc.example.com', 'm1', false, 131072)`, code, typ)
		require.NoError(t, err, "seed %s", code)
	}
	seed("p-openai", "openai_compat")
	seed("p-anthropic", "anthropic")

	MigrateTo(t, pool, migration0203)

	var bearer, xkey, limit string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT auth_scheme, output_limit_param FROM llm_provider WHERE code='p-openai'`).Scan(&bearer, &limit))
	assert.Equal(t, "bearer", bearer, "openai 兼容协议按标准方式带密钥")
	assert.Equal(t, "max_tokens", limit)

	require.NoError(t, pool.QueryRow(ctx,
		`SELECT auth_scheme FROM llm_provider WHERE code='p-anthropic'`).Scan(&xkey))
	assert.Equal(t, "x-api-key", xkey, "anthropic 协议按 x-api-key 头带密钥")
}

// 迁移 0204：显示名称必填且不区分大小写唯一——空的按 Base URL 主机名回填；回填后同名的
// 按创建顺序从第 2 个起追加 -2、-3…；用户起的名只做首尾空白清理，不改写。
func TestMigration0204_DisplayNameBackfillAndDedup(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0203) // 先落 0203（0204 的前置版本）
	MigrateTo(t, pool, migration0203)

	seed := func(code, baseURL, displayName, createdAt string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO llm_provider
			(code, type, base_url, default_model, supports_vision, context_window, display_name, created_at, auth_scheme)
			VALUES ($1, 'openai_compat', $2, 'm1', false, 131072, $3, $4, 'bearer')`,
			code, baseURL, displayName, createdAt)
		require.NoError(t, err, "seed %s", code)
	}
	// 空名称：按主机名回填；同主机两行 → 第二个追加 -2。
	seed("p1", "https://gw.example.com/v1", "", "2026-01-01 10:00")
	seed("p2", "https://gw.example.com/v1", "  ", "2026-01-01 11:00")
	// 用户起的名：只清首尾空白。
	seed("p3", "https://other.example.com", "  我的中转  ", "2026-01-01 12:00")
	// 大小写不同视为同名（路由下拉里无从区分）：后建者加后缀。
	seed("p4", "https://gw2.example.com", "Gateway", "2026-01-01 13:00")
	seed("p5", "https://gw3.example.com", "gateway", "2026-01-01 14:00")

	MigrateTo(t, pool, migration0204)

	read := func(code string) string {
		t.Helper()
		var name string
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT display_name FROM llm_provider WHERE code=$1`, code).Scan(&name))
		return name
	}
	assert.Equal(t, "gw.example.com", read("p1"), "空名称按主机名回填")
	assert.Equal(t, "gw.example.com-2", read("p2"), "回填后同名按创建顺序加后缀")
	assert.Equal(t, "我的中转", read("p3"), "用户起的名只清空白")
	assert.Equal(t, "Gateway", read("p4"))
	assert.Equal(t, "gateway-2", read("p5"), "大小写不同也算同名")
}
