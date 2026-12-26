//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0232 uint = 232

// 迁移 0232：代理过滤的两个 body 上限字段改名（单位后缀统一 _bytes）。只改写确实带旧键的
// 代理过滤自定义；其它分组与不带旧键的不动。
func TestMigration0232_RenamesProxyBodyBytesFields(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0232)

	seed := func(group, fields string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO setting_override (group_key, fields)
			VALUES ($1, $2::jsonb)`, group, fields)
		require.NoError(t, err, "seed %s", group)
	}
	seed("proxy_filter", `{"max_request_body_size": 1048576, "max_response_body_size": 2097152, "allow_hosts": ["t.local"]}`)
	seed("runtime", `{"step_llm_timeout_seconds": 300}`) // 其它分组不参与改名

	MigrateTo(t, pool, migration0232)

	var fields string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT fields::text FROM setting_override WHERE group_key='proxy_filter'`).Scan(&fields))
	assert.Contains(t, fields, `"max_request_body_bytes": 1048576`)
	assert.Contains(t, fields, `"max_response_body_bytes": 2097152`)
	assert.Contains(t, fields, `"allow_hosts": ["t.local"]`, "其余字段保留")
	assert.NotContains(t, fields, "_size")

	require.NoError(t, pool.QueryRow(ctx,
		`SELECT fields::text FROM setting_override WHERE group_key='runtime'`).Scan(&fields))
	assert.Contains(t, fields, `"step_llm_timeout_seconds": 300`, "其它分组的自定义不动")
}
