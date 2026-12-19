package explorationgraph

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

// 认领之后既没落定也没交还的假设，按认领它的 run 列得出：评估者每轮轮询据此交还写图失败留下的那些。
// 别的 run 认领的、还在待验证的都不在本 run 的清单里；交还之后不再列出。
func TestClaimedHypotheses_ListsOnlyThoseStillHeldByTheRun(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	pending := VerificationPending
	seed := func(id string) {
		t.Helper()
		_, err := store.CreateNode(ctx, Node{
			ID: id, TaskID: "t1", Kind: core.KindObservation, SourceType: SourceExecutor,
			Content: []byte(`{"category":"hypothesis","statement":"s"}`), VerificationStatus: &pending,
		})
		require.NoError(t, err)
	}
	seed("hyp-held")
	seed("hyp-released")
	seed("hyp-other-run")
	seed("hyp-pending")
	for _, c := range []struct{ id, run string }{{"hyp-held", "run-1"}, {"hyp-released", "run-1"}, {"hyp-other-run", "run-2"}} {
		ok, err := store.ClaimHypothesis(ctx, "t1", c.id, c.run)
		require.NoError(t, err)
		require.True(t, ok)
	}
	ok, err := store.ReleaseHypothesis(ctx, "t1", "hyp-released", "run-1")
	require.NoError(t, err)
	require.True(t, ok)

	ids := func(run string) []string {
		t.Helper()
		claimed, err := store.ClaimedHypotheses(ctx, "t1", run, 10)
		require.NoError(t, err)
		out := make([]string, 0, len(claimed))
		for _, h := range claimed {
			out = append(out, h.ID)
		}
		return out
	}
	assert.Equal(t, []string{"hyp-held"}, ids("run-1"))
	assert.Equal(t, []string{"hyp-other-run"}, ids("run-2"))
	assert.Empty(t, ids("run-3"), "没认领过的 run 没有清单")

	_, err = store.ClaimedHypotheses(ctx, "t1", "", 10)
	assert.Error(t, err, "没写 run 是编程错误：空串会列出谁的都不是的东西")
}
