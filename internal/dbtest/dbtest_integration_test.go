//go:build integration

package dbtest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/db"
)

// 同一个进程里的两个用例各拿各的库：同一个数据库服务，库互相看不见。
func TestPoolsAreIsolatedDatabasesOnOneServer(t *testing.T) {
	ctx := t.Context()
	a, b := NewPgPool(t), NewPgPool(t)
	var nameA, nameB string
	require.NoError(t, a.QueryRow(ctx, `SELECT current_database()`).Scan(&nameA))
	require.NoError(t, b.QueryRow(ctx, `SELECT current_database()`).Scan(&nameB))
	assert.NotEqual(t, nameA, nameB)
	assert.Contains(t, nameA, "TestPoolsAreIsolatedDatabasesOnOneServer", "库名带着用例名，看得出是谁的")
	assert.Equal(t, a.Config().ConnConfig.Port, b.Config().ConnConfig.Port, "同一个服务，不是两个容器")

	_, err := a.Exec(ctx, `CREATE TABLE fixture_only_here (id int)`)
	require.NoError(t, err)
	var seen bool
	require.NoError(t, b.QueryRow(ctx, `SELECT to_regclass('fixture_only_here') IS NOT NULL`).Scan(&seen))
	assert.False(t, seen, "一个用例建的表另一个用例看不到")

	version, err := db.SchemaVersion(ctx, a)
	require.NoError(t, err)
	assert.Equal(t, shared.latest(), version, "NewPgPool 交出的库迁到了最新版本")
}

// 迁移测试的夹具停在被测版本的前一个版本；同一个版本第二次要库时从同一份模板复制。
func TestPoolBeforeStopsOneMigrationShort(t *testing.T) {
	ctx := t.Context()
	latest := shared.latest()
	prev := shared.versionBefore(latest)
	require.NotZero(t, prev)

	for range 2 {
		pool := NewPgPoolBefore(t, latest)
		version, err := db.SchemaVersion(ctx, pool)
		require.NoError(t, err)
		assert.Equal(t, prev, version)
		MigrateTo(t, pool, latest)
		version, err = db.SchemaVersion(ctx, pool)
		require.NoError(t, err)
		assert.Equal(t, latest, version, "MigrateTo 只执行被测的那一个迁移")
	}
	// 同版本第二次要库走同一份模板（复制不重迁）——其余版本可能已被同包其它用例建过，不断言总数。
	require.Contains(t, shared.templates, prev, "被测版本之前的那个版本有模板")
	require.Contains(t, shared.templates, latest, "最新结构有模板")
}

func TestDatabaseSuffixKeepsOnlySafeCharacters(t *testing.T) {
	assert.Equal(t, "TestFoo_bar_baz", databaseSuffix("TestFoo/bar/baz"))
	assert.Equal(t, "x", databaseSuffix("_x_"), "两头的下划线去掉")
	assert.Empty(t, databaseSuffix("迁移"), "全是库名带不了的字符时是空串，前面还有序号")
	assert.Len(t, databaseSuffix(strings.Repeat("a", 80)), 48, "太长就截短")
}
