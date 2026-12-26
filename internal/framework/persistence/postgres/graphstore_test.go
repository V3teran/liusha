//go:build integration

package postgres

import (
	"testing"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/persistence/graphsuite"
)

// PostgreSQL 实现与内存实现共守同一组 GraphStore 语义用例（语义漂移在两边同时变红）；
// 用例本体见 internal/framework/persistence/graphsuite。
func TestGraphStore_Conformance(t *testing.T) {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	graphsuite.Run(t, NewGraphStore(pool), graphsuite.Options{SeedTask: func(t *testing.T, taskID string) {
		t.Helper()
		dbtest.SeedTask(t, pool, taskID)
	}})
}
