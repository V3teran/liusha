package memory

import (
	"testing"

	"github.com/V3teran/liusha/internal/framework/persistence/graphsuite"
)

// 内存实现与 PostgreSQL 实现共守同一组 GraphStore 语义用例（语义漂移在两边同时变红）；
// 用例本体见 internal/framework/persistence/graphsuite。
func TestGraphStore_Conformance(t *testing.T) {
	graphsuite.Run(t, NewGraphStore())
}
