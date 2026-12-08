package explorationgraph

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 产出一个节点的动作沿推导关系往上找：动作是它自己，观察是执行它的动作，结果往上经过假设到产出
// 假设的动作；目标不是动作产出的；不存在的、别的任务的节点读不到。
func TestProducingAction(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	seedNode(t, store, rootObjective("root"))
	seedNode(t, store, plannedAction("act", StateCompleted))
	fact := observation("fact", "access", "探到一个入口")
	require.NoError(t, store.CreateNodeWithEdges(ctx, fact, generatedBy("act", fact)))
	hyp := observation("hyp", "hypothesis", "这里可以绕过校验")
	require.NoError(t, store.CreateNodeWithEdges(ctx, hyp, generatedBy("act", hyp)))
	res := resultNode("res")
	res.TaskID = revTask
	require.NoError(t, store.CreateNodeWithEdges(ctx, res, []Edge{{TaskID: revTask, SrcID: "hyp", Rel: RelGenerates, DstID: "res"}}))
	other := plannedAction("other-task-act", StateCompleted)
	other.TaskID = "task-other"
	seedNode(t, store, other)

	for _, id := range []string{"act", "fact", "hyp", "res"} {
		got, err := store.ProducingAction(ctx, revTask, id)
		require.NoError(t, err, id)
		require.NotNil(t, got, "%s 应追到动作", id)
		assert.Equal(t, "act", got.ID, id)
	}

	got, err := store.ProducingAction(ctx, revTask, "root")
	require.NoError(t, err)
	assert.Nil(t, got, "目标不是动作产出的")

	for _, id := range []string{"no-such-node", "other-task-act"} {
		_, err := store.ProducingAction(ctx, revTask, id)
		assert.ErrorIs(t, err, ErrNodeNotInTask, id)
	}
}
