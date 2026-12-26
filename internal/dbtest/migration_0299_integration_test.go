//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0299 uint = 299

// 迁移 0299：存量知识按创建先后分配永久编号（K<seq>），编号唯一且连续。
func TestMigration0299_CorpusPermanentSeq(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0299)

	seed := func(title, createdAt string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO corpus (title, content, source, content_hash, created_at)
			VALUES ($1, '正文内容', 'expert', $2, $3)`, title, title, createdAt)
		require.NoError(t, err, "seed %s", title)
	}
	seed("第二条", "2026-01-02 10:00")
	seed("第一条", "2026-01-01 10:00")
	seed("第三条", "2026-01-03 10:00")

	MigrateTo(t, pool, migration0299)

	type row struct {
		Title string
		Seq   int64
	}
	rows, err := pool.Query(ctx, `SELECT title, seq FROM corpus ORDER BY seq`)
	require.NoError(t, err)
	defer rows.Close()
	var got []row
	for rows.Next() {
		var r row
		require.NoError(t, rows.Scan(&r.Title, &r.Seq))
		got = append(got, r)
	}
	require.NoError(t, rows.Err())
	require.Len(t, got, 3)
	assert.Equal(t, "第一条", got[0].Title, "按创建先后编号")
	assert.Equal(t, int64(1), got[0].Seq)
	assert.Equal(t, int64(2), got[1].Seq)
	assert.Equal(t, int64(3), got[2].Seq)
}
