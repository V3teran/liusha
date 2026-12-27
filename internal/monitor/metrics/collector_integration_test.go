//go:build integration

package metrics

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
)

// 存储读不出来时快照带着来路报错（统计动作 / 统计结果），不拿半份数据当正常态势。
// 内存实现读不出错，用真实库删表触发。
func TestSnapshot_ReportsStorageFailures(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	c := NewCollector(explorationgraph.NewStore(pool), "11111111-1111-4111-8111-111111111111")

	_, err := pool.Exec(t.Context(), "DROP TABLE exploration_node CASCADE")
	require.NoError(t, err)

	_, err = c.Snapshot(t.Context())
	require.ErrorContains(t, err, "统计动作速率")
}
